// Package httpapi is the chi router, middleware and JSON handlers.
package httpapi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/ratelimit"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/realtime"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/service"
)

const maxBody = 1 << 20

type Options struct {
	TrustProxy bool
	Ping       func(context.Context) error // /healthz
	Hub        *realtime.Hub               // nil disables the event streams (503)
	SSEPing    time.Duration               // SSE keep-alive interval, default 25s
	UploadDir  string                      // product photos; empty disables uploads (503)
	PublicURL  string                      // base URL put in upload links; empty: derived from the request
}

type API struct {
	svc         *service.Service
	trustProxy  bool
	authIP      *ratelimit.Keyed
	appErrIP    *ratelimit.Keyed
	quoteIP     *ratelimit.Keyed
	logins      *ratelimit.Failures
	orders      *ratelimit.Keyed
	locations   *ratelimit.Keyed
	hub         *realtime.Hub
	ssePing     time.Duration
	uploadDir   string
	publicURL   string
	anonStreams atomic.Int64
}

type ctxKey struct{}

func New(svc *service.Service, o Options) http.Handler {
	a := &API{
		svc:        svc,
		trustProxy: o.TrustProxy,
		authIP:     ratelimit.NewKeyed(3*time.Second, 20), // ~20/min per IP
		appErrIP:   ratelimit.NewKeyed(3*time.Second, 20),
		quoteIP:    ratelimit.NewKeyed(time.Second, 30),
		logins:     ratelimit.NewFailures(5, 15*time.Minute),
		orders:     ratelimit.NewKeyed(6*time.Minute, 10), // 10/hour per user
		locations:  ratelimit.NewKeyed(5*time.Second, 1),  // 1 per 5 s per rider
		hub:        o.Hub,
		ssePing:    cmp.Or(o.SSEPing, 25*time.Second),
		uploadDir:  o.UploadDir,
		publicURL:  strings.TrimRight(o.PublicURL, "/"),
	}
	r := chi.NewRouter()
	r.Use(middleware.Recoverer)
	r.Get("/healthz", func(w http.ResponseWriter, req *http.Request) {
		pctx, cancel := context.WithTimeout(req.Context(), 2*time.Second)
		defer cancel()
		if o.Ping != nil && o.Ping(pctx) != nil {
			writeErr(w, &service.Error{Status: http.StatusServiceUnavailable, Code: "db_unavailable", Message: "Database unavailable."})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	r.Get("/uploads/{name}", a.serveUpload)
	r.Route("/v1", func(r chi.Router) {
		r.Use(tagApp)
		r.Get("/catalog", a.catalog)
		r.Get("/categories", a.categories)
		r.Get("/events", a.customerEvents)
		r.With(a.ipLimit(a.appErrIP)).Post("/app-errors", a.appError)
		r.With(a.ipLimit(a.quoteIP)).Post("/delivery-quote", a.deliveryQuote) // open: the cart is
		r.Group(func(r chi.Router) {
			r.Use(a.ipLimit(a.authIP), roleIs("system")) // the user is unknown until the service finds them
			r.Post("/auth/google", a.googleSignIn)
			r.Post("/auth/login", a.login)
			r.Post("/auth/refresh", a.refresh)
			r.Post("/auth/logout", a.logout)
		})
		r.Group(func(r chi.Router) {
			r.Use(a.requireUser) // actor role 'customer'; the merchant, rider (and later admin) groups below override it
			r.Get("/me", a.me)
			r.Post("/orders", a.placeOrder)
			r.Get("/orders", a.listOrders)
			r.Get("/orders/{id}", a.getOrder)
			r.Get("/orders/{id}/tracking", a.tracking)
			r.Post("/orders/{id}/cancel", a.cancelOrder)
			r.Get("/addresses", a.listAddresses)
			r.Post("/addresses", a.createAddress)

			r.Route("/merchant", func(r chi.Router) {
				r.Get("/shops", a.shops)
				r.Route("/{mid}", func(r chi.Router) {
					r.Use(a.requireMember)
					r.Patch("/shop", a.patchShop)
					r.Get("/orders", a.merchantOrders)
					r.Get("/orders/{id}", a.merchantOrder)
					r.Post("/orders/{id}/items", a.addOrderLine)
					r.Patch("/orders/{id}/items/{line}", a.updateOrderLine)
					r.Delete("/orders/{id}/items/{line}", a.removeOrderLine)
					r.Post("/orders/{id}/accept", orderRoute(a.svc.AcceptOrder, true))
					r.Post("/orders/{id}/reject", orderRoute(a.svc.RejectOrder, false))
					r.Post("/orders/{id}/status", orderRoute(a.svc.SetOrderStatus, false))
					r.Post("/orders/{id}/assign", orderRoute(a.svc.AssignOrder, false))
					r.Post("/orders/{id}/override-delivery", orderRoute(a.svc.OverrideDelivery, false))
					r.Get("/riders", a.merchantRiders)
					r.Get("/products", a.merchantProducts)
					r.Get("/products/page", a.merchantProductsPage)
					r.Get("/products/summary", a.merchantProductsSummary)
					r.Get("/products/{pid}", a.merchantProduct)
					r.Post("/products", a.createProduct)
					r.Patch("/products/{pid}", a.patchProduct)
					r.Post("/products/{pid}/stock", a.productStock)
					r.Post("/uploads/product-image", a.uploadProductImage)
					r.Get("/customers", a.merchantCustomers)
					r.Post("/customers/{user_id}/trust", a.setTrust)
					r.Get("/events", a.merchantEvents)
				})
			})

			r.Route("/rider", func(r chi.Router) {
				r.Use(a.requireRider)
				r.Get("/me", a.riderMe)
				r.Post("/status", a.riderStatus)
				r.Post("/location", a.riderLocation)
				r.Get("/deliveries", a.riderDeliveries)
				r.Get("/deliveries/{id}", deliveryRoute(a.svc.RiderDelivery))
				r.Post("/deliveries/{id}/accept", deliveryRoute(a.svc.AcceptDelivery))
				r.Post("/deliveries/{id}/decline", a.declineDelivery)
				r.Post("/deliveries/{id}/picked-up", deliveryRoute(a.svc.PickUpDelivery))
				r.Post("/deliveries/{id}/arrived", deliveryRoute(a.svc.ArriveDelivery))
				r.Post("/deliveries/{id}/delivered", deliveryBodyRoute(a.svc.CompleteDelivery))
				r.Post("/deliveries/{id}/failed", deliveryBodyRoute(a.svc.FailDelivery))
				r.Get("/events", a.riderEvents)
			})

			// Admin: one registerAdmin* per area, each in its own admin_<area>.go (see docs/ADMIN_API_PARALLEL.md).
			r.Route("/admin", func(r chi.Router) {
				r.Use(a.requireAdmin)
				r.Get("/me", a.adminMe)
				a.registerAdminAccounts(r)
				a.registerAdminShops(r)
				a.registerAdminAdmins(r)
				a.registerAdminOrders(r)
				a.registerAdminAnalytics(r)
				a.registerAdminActivity(r)
				a.registerAdminLive(r)
				a.registerAdminCategories(r)
			})
		})
	})
	return r
}

// --- helpers ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	var se *service.Error
	if !errors.As(err, &se) {
		log.Printf("internal error: %v", err)
		se = &service.Error{Status: http.StatusInternalServerError, Code: "internal_error", Message: "Something went wrong."}
	}
	writeJSON(w, se.Status, map[string]any{"error": map[string]string{"code": se.Code, "message": se.Message}})
}

func bad(code, msg string) error {
	return &service.Error{Status: http.StatusBadRequest, Code: code, Message: msg}
}

// decode reads a size-limited JSON object, rejecting unknown fields and trailing data.
func decode(w http.ResponseWriter, r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return &service.Error{Status: http.StatusRequestEntityTooLarge, Code: "body_too_large", Message: "Request body is too large."}
		}
		return bad("invalid_json", "Request body is not valid JSON for this endpoint.")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return bad("invalid_json", "Request body must be a single JSON object.")
	}
	return nil
}

func (a *API) clientIP(r *http.Request) string {
	if a.trustProxy {
		// The rightmost entry is the one our own proxy appended; earlier ones are client-controlled.
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if ip := strings.TrimSpace(parts[len(parts)-1]); ip != "" {
				return ip
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (a *API) ipLimit(l *ratelimit.Keyed) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !l.Allow(a.clientIP(r)) {
				writeErr(w, &service.Error{Status: http.StatusTooManyRequests, Code: "rate_limited", Message: "Too many requests. Slow down."})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// tagApp records the X-Tazafy-App header for the activity log; a missing or unknown value never fails the request.
func tagApp(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(service.WithApp(r.Context(), r.Header.Get("X-Tazafy-App"))))
	})
}

// roleIs sets the actor role for a route group. Roles come from the route group, never from the user record.
func roleIs(role string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(service.WithRole(r.Context(), role)))
		})
	}
}

// requireUser authenticates the bearer token and loads the user; blocked users get 403.
func (a *API) requireUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		unauth := &service.Error{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "Sign in required."}
		h := r.Header.Get("Authorization")
		tok, ok := strings.CutPrefix(h, "Bearer ")
		if !ok || tok == "" {
			writeErr(w, unauth)
			return
		}
		id, err := a.svc.Tokens.Parse(tok)
		if err != nil {
			writeErr(w, unauth)
			return
		}
		blocked, found, err := a.svc.UserState(r.Context(), id)
		if err != nil {
			writeErr(w, err)
			return
		}
		if !found {
			writeErr(w, unauth)
			return
		}
		if blocked {
			writeErr(w, service.ErrAccountBlocked)
			return
		}
		ctx := service.WithRole(service.WithActorID(r.Context(), id), "customer")
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, ctxKey{}, id)))
	})
}

func userID(r *http.Request) string { return r.Context().Value(ctxKey{}).(string) }

func parseUUID(s string) (string, bool) {
	u, err := uuid.Parse(s)
	return u.String(), err == nil
}

// --- handlers ---

func (a *API) googleSignIn(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IDToken string `json:"id_token"`
		Phone   string `json:"phone"`
		Name    string `json:"name"`
	}
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	s, err := a.svc.GoogleSignIn(r.Context(), in.IDToken, in.Phone, in.Name)
	respond(w, http.StatusOK, s, err)
}

func (a *API) login(w http.ResponseWriter, r *http.Request) {
	var in struct{ Phone, Password string }
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	s, err := a.svc.PasswordLogin(r.Context(), strings.TrimSpace(in.Phone), in.Password, a.logins)
	respond(w, http.StatusOK, s, err)
}

func (a *API) refresh(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	s, err := a.svc.Refresh(r.Context(), in.RefreshToken)
	respond(w, http.StatusOK, s, err)
}

func (a *API) logout(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if err := a.svc.Logout(r.Context(), in.RefreshToken); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) me(w http.ResponseWriter, r *http.Request) {
	m, err := a.svc.Me(r.Context(), userID(r))
	respond(w, http.StatusOK, m, err)
}

func (a *API) catalog(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("merchant_id")
	if id != "" {
		var ok bool
		if id, ok = parseUUID(id); !ok {
			writeErr(w, bad("invalid_merchant_id", "merchant_id must be a UUID."))
			return
		}
	}
	c, err := a.svc.Catalog(r.Context(), id)
	respond(w, http.StatusOK, c, err)
}

func (a *API) deliveryQuote(w http.ResponseWriter, r *http.Request) {
	var in struct {
		MerchantID string   `json:"merchant_id"`
		Lat        *float64 `json:"lat"`
		Lng        *float64 `json:"lng"`
	}
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.MerchantID != "" {
		var ok bool
		if in.MerchantID, ok = parseUUID(in.MerchantID); !ok {
			writeErr(w, bad("invalid_merchant_id", "merchant_id must be a UUID."))
			return
		}
	}
	q, err := a.svc.DeliveryQuote(r.Context(), in.MerchantID, in.Lat, in.Lng)
	respond(w, http.StatusOK, q, err)
}

func (a *API) placeOrder(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IdempotencyKey uuid.UUID `json:"idempotency_key"`
		MerchantID     string    `json:"merchant_id"`
		CustomerName   string    `json:"customer_name"`
		Address        string    `json:"address"`
		Lat            *float64  `json:"lat"`
		Lng            *float64  `json:"lng"`
		Note           string    `json:"note"`
		ExpectedFee    *float64  `json:"expected_delivery_fee"`
		Items          []struct {
			ProductID uuid.UUID `json:"product_id"`
			Quantity  int       `json:"quantity"`
		} `json:"items"`
	}
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.IdempotencyKey == uuid.Nil {
		writeErr(w, bad("invalid_idempotency_key", "idempotency_key must be a UUID."))
		return
	}
	if in.MerchantID != "" {
		var ok bool
		if in.MerchantID, ok = parseUUID(in.MerchantID); !ok {
			writeErr(w, bad("invalid_merchant_id", "merchant_id must be a UUID."))
			return
		}
	}
	uid := userID(r)
	if !a.orders.Allow(uid) {
		writeErr(w, &service.Error{Status: http.StatusTooManyRequests, Code: "rate_limited", Message: "Too many orders. Try again later."})
		return
	}
	pi := service.PlaceInput{UserID: uid, IdempotencyKey: in.IdempotencyKey, MerchantID: in.MerchantID,
		CustomerName: in.CustomerName, Address: in.Address, Lat: in.Lat, Lng: in.Lng, Note: in.Note, ExpectedFee: in.ExpectedFee}
	for _, it := range in.Items {
		pi.Items = append(pi.Items, service.PlaceItem{ProductID: it.ProductID, Quantity: it.Quantity})
	}
	res, err := a.svc.PlaceOrder(r.Context(), pi)
	respond(w, http.StatusCreated, res, err) // replays also answer 201, per the API contract
}

func (a *API) listOrders(w http.ResponseWriter, r *http.Request) {
	o, err := a.svc.ListOrders(r.Context(), userID(r))
	respond(w, http.StatusOK, o, err)
}

func (a *API) getOrder(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUID(chi.URLParam(r, "id"))
	if !ok {
		writeErr(w, &service.Error{Status: http.StatusNotFound, Code: "order_not_found", Message: "Order not found."})
		return
	}
	o, err := a.svc.GetOrder(r.Context(), userID(r), id)
	respond(w, http.StatusOK, o, err)
}

func (a *API) tracking(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUID(chi.URLParam(r, "id"))
	if !ok {
		writeErr(w, &service.Error{Status: http.StatusNotFound, Code: "order_not_found", Message: "Order not found."})
		return
	}
	t, err := a.svc.Tracking(r.Context(), userID(r), id)
	respond(w, http.StatusOK, t, err)
}

func (a *API) cancelOrder(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUID(chi.URLParam(r, "id"))
	if !ok {
		writeErr(w, &service.Error{Status: http.StatusNotFound, Code: "order_not_found", Message: "Order not found."})
		return
	}
	if err := a.svc.CancelByCustomer(r.Context(), userID(r), id); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) listAddresses(w http.ResponseWriter, r *http.Request) {
	l, err := a.svc.ListAddresses(r.Context(), userID(r))
	respond(w, http.StatusOK, l, err)
}

func (a *API) createAddress(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Label  string   `json:"label"`
		Lat    *float64 `json:"lat"`
		Lng    *float64 `json:"lng"`
		Detail string   `json:"detail"`
	}
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.Lat == nil || in.Lng == nil {
		writeErr(w, &service.Error{Status: http.StatusUnprocessableEntity, Code: "invalid_address", Message: "lat and lng are required."})
		return
	}
	ad, err := a.svc.CreateAddress(r.Context(), userID(r), in.Label, *in.Lat, *in.Lng, in.Detail)
	respond(w, http.StatusCreated, ad, err)
}

// appError records a client diagnostic. It always answers 204 so a failing logger never breaks the app.
func (a *API) appError(w http.ResponseWriter, r *http.Request) {
	defer w.WriteHeader(http.StatusNoContent)
	var in struct {
		IdempotencyKey string `json:"idempotency_key"`
		ErrorType      string `json:"error_type"`
		Phone          string `json:"phone"`
		Context        string `json:"context"`
	}
	if decode(w, r, &in) != nil {
		return
	}
	var key *string
	if k, ok := parseUUID(in.IdempotencyKey); ok {
		key = &k
	}
	et := capRunes(in.ErrorType, 64)
	if et == "" {
		et = "unknown"
	}
	phone, text := capRunes(in.Phone, 20), capRunes(in.Context, 2000)
	if err := a.svc.LogAppError(r.Context(), key, et, nullIfEmpty(phone), nullIfEmpty(text)); err != nil {
		log.Printf("app-error insert: %v", err)
	}
}

func capRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// respond writes v (or the error). A nil v pointer with nil err cannot happen.
func respond(w http.ResponseWriter, status int, v any, err error) {
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, status, v)
}

// Admin orders routes. Owned by one task; register handlers inside registerAdminOrders only.
package httpapi

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/service"
)

func (a *API) registerAdminOrders(r chi.Router) {
	r.Get("/orders", a.adminOrders)
	r.Get("/orders/{id}", a.adminOrder)
	r.Post("/orders/{id}/assign", a.adminAssign)
	r.Post("/orders/{id}/fail-delivery", a.adminFailDelivery)
	r.Post("/orders/{id}/override-delivery", a.adminOverride)
	r.Post("/orders/{id}/cancel", a.adminCancel)
	r.Get("/riders", a.adminRiders)
	r.Get("/products", a.adminProducts)
}

func (a *API) adminOrders(w http.ResponseWriter, r *http.Request) {
	cursor, limit, err := pageParams(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	q := r.URL.Query()
	l, err := a.svc.AdminListOrders(r.Context(), service.AdminOrderFilter{Status: q.Get("status"), Stuck: q.Get("stuck") == "true",
		MerchantID: q.Get("merchant_id"), Q: q.Get("q"), From: q.Get("from"), To: q.Get("to"), Cursor: cursor, Limit: limit})
	respond(w, http.StatusOK, l, err)
}

func (a *API) adminOrder(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeErr(w, err)
		return
	}
	o, err := a.svc.AdminGetOrder(r.Context(), id)
	respond(w, http.StatusOK, o, err)
}

// adminFix decodes the body into T, then runs fn on the order id.
func adminFix[T any](a *API, fn func(*service.Service, *http.Request, string, T) (*service.AdminOrder, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "id")
		if err != nil {
			writeErr(w, err)
			return
		}
		var in T
		if err := decode(w, r, &in); err != nil {
			writeErr(w, err)
			return
		}
		o, err := fn(a.svc, r, id, in)
		respond(w, http.StatusOK, o, err)
	}
}

func (a *API) adminAssign(w http.ResponseWriter, r *http.Request) {
	adminFix(a, func(s *service.Service, r *http.Request, id string, in service.AdminAssignInput) (*service.AdminOrder, error) {
		return s.AdminAssignOrder(r.Context(), id, in)
	})(w, r)
}

func (a *API) adminFailDelivery(w http.ResponseWriter, r *http.Request) {
	adminFix(a, func(s *service.Service, r *http.Request, id string, in service.AdminFailInput) (*service.AdminOrder, error) {
		return s.AdminFailDelivery(r.Context(), id, in)
	})(w, r)
}

func (a *API) adminOverride(w http.ResponseWriter, r *http.Request) {
	adminFix(a, func(s *service.Service, r *http.Request, id string, in service.AdminOverrideInput) (*service.AdminOrder, error) {
		return s.AdminOverrideDelivery(r.Context(), id, in)
	})(w, r)
}

func (a *API) adminCancel(w http.ResponseWriter, r *http.Request) {
	adminFix(a, func(s *service.Service, r *http.Request, id string, in service.ReasonInput) (*service.AdminOrder, error) {
		return s.AdminCancelOrder(r.Context(), id, in)
	})(w, r)
}

func (a *API) adminRiders(w http.ResponseWriter, r *http.Request) {
	l, err := a.svc.AdminRiders(r.Context(), r.URL.Query().Get("online") == "true")
	respond(w, http.StatusOK, l, err)
}

func (a *API) adminProducts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	n, _ := strconv.Atoi(q.Get("limit"))
	l, err := a.svc.AdminProducts(r.Context(), q.Get("filter"), q.Get("merchant_id"), q.Get("window"), n)
	respond(w, http.StatusOK, l, err)
}

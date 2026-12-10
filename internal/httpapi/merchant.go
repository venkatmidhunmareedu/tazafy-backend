package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/service"
)

var errNotFound = &service.Error{Status: http.StatusNotFound, Code: "not_found", Message: "Not found."}

// requireMember rejects callers who are not members of the {mid} shop.
func (a *API) requireMember(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mid, ok := parseUUID(chi.URLParam(r, "mid"))
		if !ok {
			writeErr(w, &service.Error{Status: http.StatusForbidden, Code: "forbidden", Message: "You do not have access to this."})
			return
		}
		role, err := a.svc.RequireMember(r.Context(), userID(r), mid)
		if err != nil {
			writeErr(w, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(service.WithRole(r.Context(), "shop_"+role))) // shop_owner | shop_staff
	})
}

func mid(r *http.Request) string { return chi.URLParam(r, "mid") }

// pathID returns the {name} URL parameter as a UUID, or writes 404.
func pathID(w http.ResponseWriter, r *http.Request, name string) (string, bool) {
	id, ok := parseUUID(chi.URLParam(r, name))
	if !ok {
		writeErr(w, errNotFound)
	}
	return id, ok
}

// decodeOptional is decode that accepts an empty body (leaving v zero).
func decodeOptional(w http.ResponseWriter, r *http.Request, v any) error {
	if r.ContentLength == 0 {
		return nil
	}
	return decode(w, r, v)
}

type orderAction[B any] func(ctx context.Context, actor, merchant, orderID string, in B) (*service.MerchantOrder, error)

// orderRoute decodes the body (optional or required) and runs a merchant order action.
func orderRoute[B any](fn orderAction[B], optional bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in B
		var err error
		if optional {
			err = decodeOptional(w, r, &in)
		} else {
			err = decode(w, r, &in)
		}
		if err != nil {
			writeErr(w, err)
			return
		}
		oid, ok := pathID(w, r, "id")
		if !ok {
			return
		}
		o, err := fn(r.Context(), userID(r), mid(r), oid, in)
		respond(w, http.StatusOK, o, err)
	}
}

func (a *API) addOrderLine(w http.ResponseWriter, r *http.Request) {
	var in service.AddedLineInput
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	oid, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	o, err := a.svc.AddOrderLine(r.Context(), mid(r), oid, in)
	respond(w, http.StatusOK, o, err)
}

func (a *API) updateOrderLine(w http.ResponseWriter, r *http.Request) {
	var in service.AddedLineInput
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	oid, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	line, ok := pathID(w, r, "line")
	if !ok {
		return
	}
	o, err := a.svc.UpdateOrderLine(r.Context(), mid(r), oid, line, in)
	respond(w, http.StatusOK, o, err)
}

func (a *API) removeOrderLine(w http.ResponseWriter, r *http.Request) {
	oid, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	line, ok := pathID(w, r, "line")
	if !ok {
		return
	}
	o, err := a.svc.RemoveOrderLine(r.Context(), mid(r), oid, line)
	respond(w, http.StatusOK, o, err)
}

func (a *API) shops(w http.ResponseWriter, r *http.Request) {
	s, err := a.svc.Shops(r.Context(), userID(r))
	respond(w, http.StatusOK, s, err)
}

func (a *API) patchShop(w http.ResponseWriter, r *http.Request) {
	var in service.ShopPatch
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	s, err := a.svc.PatchShop(r.Context(), userID(r), mid(r), in)
	respond(w, http.StatusOK, s, err)
}

func (a *API) merchantOrders(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 50
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeErr(w, &service.Error{Status: http.StatusUnprocessableEntity, Code: "validation_failed", Message: "limit must be a positive integer."})
			return
		}
		limit = min(n, 100)
	}
	var before *time.Time
	if v := q.Get("before"); v != "" {
		t, err := time.Parse(time.RFC3339Nano, v)
		if err != nil {
			writeErr(w, &service.Error{Status: http.StatusUnprocessableEntity, Code: "validation_failed", Message: "before must be an RFC 3339 timestamp."})
			return
		}
		before = &t
	}
	o, err := a.svc.ListMerchantOrders(r.Context(), mid(r), q.Get("bucket"), limit, before)
	respond(w, http.StatusOK, o, err)
}

func (a *API) merchantOrder(w http.ResponseWriter, r *http.Request) {
	oid, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	o, err := a.svc.GetMerchantOrder(r.Context(), mid(r), oid)
	respond(w, http.StatusOK, o, err)
}

func (a *API) merchantRiders(w http.ResponseWriter, r *http.Request) {
	l, err := a.svc.MerchantRiders(r.Context())
	respond(w, http.StatusOK, l, err)
}

func (a *API) merchantProducts(w http.ResponseWriter, r *http.Request) {
	l, err := a.svc.MerchantProducts(r.Context(), mid(r), r.URL.Query().Get("include_inactive") == "true")
	respond(w, http.StatusOK, l, err)
}

func (a *API) merchantProductsPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit")) // absent or junk: the default page size
	p, err := a.svc.ProductsPage(r.Context(), mid(r), service.PageQuery{
		Limit: limit, Cursor: q.Get("cursor"), Search: q.Get("q"), Category: q.Get("category"),
	})
	respond(w, http.StatusOK, p, err)
}

func (a *API) merchantProductsSummary(w http.ResponseWriter, r *http.Request) {
	s, err := a.svc.ProductsSummary(r.Context(), mid(r))
	respond(w, http.StatusOK, s, err)
}

func (a *API) merchantProduct(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUID(chi.URLParam(r, "pid"))
	if !ok {
		writeErr(w, &service.Error{Status: http.StatusNotFound, Code: "not_found", Message: "Not found."})
		return
	}
	p, err := a.svc.MerchantProduct(r.Context(), mid(r), id)
	respond(w, http.StatusOK, p, err)
}

func (a *API) createProduct(w http.ResponseWriter, r *http.Request) {
	var in service.ProductInput
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	p, err := a.svc.CreateProduct(r.Context(), mid(r), in)
	respond(w, http.StatusCreated, p, err)
}

func (a *API) patchProduct(w http.ResponseWriter, r *http.Request) {
	var in map[string]json.RawMessage
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	pid, ok := pathID(w, r, "pid")
	if !ok {
		return
	}
	p, err := a.svc.PatchProduct(r.Context(), mid(r), pid, in)
	respond(w, http.StatusOK, p, err)
}

func (a *API) productStock(w http.ResponseWriter, r *http.Request) {
	var in service.StockInput
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	pid, ok := pathID(w, r, "pid")
	if !ok {
		return
	}
	p, err := a.svc.AdjustStock(r.Context(), mid(r), pid, in)
	respond(w, http.StatusOK, p, err)
}

func (a *API) merchantCustomers(w http.ResponseWriter, r *http.Request) {
	l, err := a.svc.MerchantCustomers(r.Context(), mid(r), r.URL.Query().Get("trust"))
	respond(w, http.StatusOK, l, err)
}

func (a *API) setTrust(w http.ResponseWriter, r *http.Request) {
	var in service.TrustInput
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	uid, ok := pathID(w, r, "user_id")
	if !ok {
		return
	}
	c, err := a.svc.SetTrust(r.Context(), mid(r), uid, in)
	respond(w, http.StatusOK, c, err)
}

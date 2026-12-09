// Admin shops, customers and blocked-customer routes (T5).
package httpapi

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/service"
)

func (a *API) registerAdminShops(r chi.Router) {
	r.Get("/shops", a.adminShops)
	r.Post("/shops", a.adminCreateShop)
	r.Get("/shops/{id}", a.adminShop)
	r.Patch("/shops/{id}", a.adminPatchShop)
	r.Get("/customers/{id}", a.adminCustomer)
	r.Post("/customers/{id}/shop-trust", a.adminShopTrust)
	r.Get("/blocked", a.adminBlocked)
}

func (a *API) adminShops(w http.ResponseWriter, r *http.Request) {
	cursor, limit, err := pageParams(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	pg, err := a.svc.AdminShops(r.Context(), cursor, limit)
	respond(w, http.StatusOK, pg, err)
}

func (a *API) adminShop(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeErr(w, err)
		return
	}
	d, err := a.svc.AdminShop(r.Context(), id)
	respond(w, http.StatusOK, d, err)
}

func (a *API) adminCreateShop(w http.ResponseWriter, r *http.Request) {
	var in service.CreateShopIn
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	d, err := a.svc.AdminCreateShop(r.Context(), accountOps, in)
	respond(w, http.StatusCreated, d, err)
}

func (a *API) adminPatchShop(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeErr(w, err)
		return
	}
	var in service.PatchShopIn
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	d, err := a.svc.AdminPatchShop(r.Context(), id, in)
	respond(w, http.StatusOK, d, err)
}

func (a *API) adminCustomer(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeErr(w, err)
		return
	}
	c, err := a.svc.AdminCustomer(r.Context(), id)
	respond(w, http.StatusOK, c, err)
}

func (a *API) adminShopTrust(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeErr(w, err)
		return
	}
	var in service.ShopTrustIn
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	t, err := a.svc.AdminSetShopTrust(r.Context(), id, in)
	respond(w, http.StatusOK, t, err)
}

func (a *API) adminBlocked(w http.ResponseWriter, r *http.Request) {
	cursor, limit, err := pageParams(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	pg, err := a.svc.AdminBlocked(r.Context(), r.URL.Query().Get("scope"), cursor, limit)
	respond(w, http.StatusOK, pg, err)
}

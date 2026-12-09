// Admin accounts routes: people, their roles, passwords, disable/enable (T5).
package httpapi

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/admin"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/service"
)

// accountOps are the internal/admin creation functions, shared with the CLI.
var accountOps = service.AccountOps{CreateStaff: admin.CreateStaff, CreateRider: admin.CreateRider, CreateMerchant: admin.CreateMerchant}

func (a *API) registerAdminAccounts(r chi.Router) {
	r.Post("/me/password", a.adminOwnPassword)
	r.Get("/accounts", a.adminAccounts)
	r.Post("/accounts", a.adminCreateAccount)
	r.Get("/accounts/{id}", a.adminAccount)
	r.Post("/accounts/{id}/password", a.adminResetPassword)
	r.Post("/accounts/{id}/disable", a.adminDisable(true))
	r.Post("/accounts/{id}/enable", a.adminDisable(false))
	r.Patch("/accounts/{id}/membership", a.adminSetMembership)
	r.Delete("/accounts/{id}/membership/{merchant_id}", a.adminRemoveMembership)
	r.Post("/accounts/{id}/rider-access", a.adminRiderAccess)
}

func (a *API) adminOwnPassword(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	err := a.svc.AdminChangeOwnPassword(r.Context(), in.Current, in.New)
	respond(w, http.StatusOK, map[string]bool{"ok": true}, err)
}

func (a *API) adminAccounts(w http.ResponseWriter, r *http.Request) {
	cursor, limit, err := pageParams(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	q := r.URL.Query()
	pg, err := a.svc.AdminAccounts(r.Context(), q.Get("type"), q.Get("q"), cursor, limit)
	respond(w, http.StatusOK, pg, err)
}

func (a *API) adminAccount(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeErr(w, err)
		return
	}
	d, err := a.svc.AdminAccount(r.Context(), id)
	respond(w, http.StatusOK, d, err)
}

func (a *API) adminCreateAccount(w http.ResponseWriter, r *http.Request) {
	var in service.CreateAccountIn
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	out, err := a.svc.AdminCreateAccount(r.Context(), accountOps, in)
	respond(w, http.StatusCreated, out, err)
}

func (a *API) adminResetPassword(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Password string `json:"password"`
		Reason   string `json:"reason"`
	}
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	respond(w, http.StatusOK, map[string]bool{"ok": true}, a.svc.AdminResetPassword(r.Context(), id, in.Password, in.Reason))
}

func (a *API) adminDisable(disable bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "id")
		if err != nil {
			writeErr(w, err)
			return
		}
		var in reasonIn
		if err := decodeOptional(w, r, &in); err != nil {
			writeErr(w, err)
			return
		}
		respond(w, http.StatusOK, map[string]bool{"ok": true}, a.svc.AdminSetDisabled(r.Context(), id, disable, in.Reason))
	}
}

func (a *API) adminSetMembership(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		MerchantID string `json:"merchant_id"`
		Role       string `json:"role"`
		Reason     string `json:"reason"`
	}
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	respond(w, http.StatusOK, map[string]bool{"ok": true}, a.svc.AdminSetMembership(r.Context(), id, in.MerchantID, in.Role, in.Reason))
}

func (a *API) adminRemoveMembership(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	mid, err2 := idParam(r, "merchant_id")
	if err != nil || err2 != nil {
		writeErr(w, &service.Error{Status: http.StatusNotFound, Code: "not_found", Message: "Not found."})
		return
	}
	var in reasonIn
	if err := decodeOptional(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	respond(w, http.StatusOK, map[string]bool{"ok": true}, a.svc.AdminRemoveMembership(r.Context(), id, mid, in.Reason))
}

func (a *API) adminRiderAccess(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Enabled *bool  `json:"enabled"`
		Reason  string `json:"reason"`
	}
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.Enabled == nil {
		writeErr(w, bad("invalid_json", "enabled is required."))
		return
	}
	respond(w, http.StatusOK, map[string]bool{"ok": true}, a.svc.AdminSetRiderAccess(r.Context(), id, *in.Enabled, in.Reason))
}

// Admin admins routes (owner only; T5).
package httpapi

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/service"
)

func (a *API) registerAdminAdmins(r chi.Router) {
	r.Group(func(r chi.Router) {
		r.Use(a.requireOwner)
		r.Get("/admins", a.adminList)
		r.Post("/admins", a.adminAdd)
		r.Patch("/admins/{id}", a.adminPatch)
		r.Delete("/admins/{id}", a.adminRemove)
	})
}

func (a *API) adminList(w http.ResponseWriter, r *http.Request) {
	out, err := a.svc.AdminAdmins(r.Context())
	respond(w, http.StatusOK, map[string]any{"items": out}, err)
}

func (a *API) adminAdd(w http.ResponseWriter, r *http.Request) {
	var in service.AddAdminIn
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	out, err := a.svc.AdminAddAdmin(r.Context(), in)
	respond(w, http.StatusCreated, out, err)
}

func (a *API) adminPatch(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Role   string `json:"role"`
		Reason string `json:"reason"`
	}
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	respond(w, http.StatusOK, map[string]bool{"ok": true}, a.svc.AdminSetAdminRole(r.Context(), id, in.Role, in.Reason))
}

func (a *API) adminRemove(w http.ResponseWriter, r *http.Request) {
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
	respond(w, http.StatusOK, map[string]bool{"ok": true}, a.svc.AdminRemoveAdmin(r.Context(), id, in.Reason))
}

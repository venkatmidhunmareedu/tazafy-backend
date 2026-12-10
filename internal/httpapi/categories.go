// Category routes: a public list, and admin management.
package httpapi

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/service"
)

func (a *API) categories(w http.ResponseWriter, r *http.Request) {
	out, err := a.svc.Categories(r.Context())
	respond(w, http.StatusOK, map[string]any{"items": out}, err)
}

func (a *API) registerAdminCategories(r chi.Router) {
	r.Get("/categories", func(w http.ResponseWriter, r *http.Request) {
		out, err := a.svc.AdminCategories(r.Context())
		respond(w, http.StatusOK, map[string]any{"items": out}, err)
	})
	r.Post("/categories", func(w http.ResponseWriter, r *http.Request) {
		var in service.CategoryIn
		if err := decode(w, r, &in); err != nil {
			writeErr(w, err)
			return
		}
		out, err := a.svc.AdminCreateCategory(r.Context(), in)
		respond(w, http.StatusCreated, out, err)
	})
	r.Put("/categories/order", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			IDs []string `json:"ids"`
		}
		if err := decode(w, r, &in); err != nil {
			writeErr(w, err)
			return
		}
		respond(w, http.StatusOK, map[string]bool{"ok": true}, a.svc.AdminReorderCategories(r.Context(), in.IDs))
	})
	r.Patch("/categories/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "id")
		if err != nil {
			writeErr(w, err)
			return
		}
		var in service.CategoryIn
		if err := decode(w, r, &in); err != nil {
			writeErr(w, err)
			return
		}
		out, err := a.svc.AdminUpdateCategory(r.Context(), id, in)
		respond(w, http.StatusOK, out, err)
	})
	r.Delete("/categories/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "id")
		if err != nil {
			writeErr(w, err)
			return
		}
		var in struct {
			MoveTo string `json:"move_to"`
		}
		if err := decodeOptional(w, r, &in); err != nil {
			writeErr(w, err)
			return
		}
		respond(w, http.StatusOK, map[string]bool{"ok": true}, a.svc.AdminDeleteCategory(r.Context(), id, in.MoveTo))
	})
}

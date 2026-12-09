// Shared admin-API plumbing: middleware, paging and reason helpers. Parallel admin tasks reuse these.
package httpapi

import (
	"context"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/service"
)

type adminRoleKey struct{}

// requireAdmin looks up platform_admins on every request (so removal takes effect at once) and sets the actor
// role to admin or platform_owner. Non-admins get 403 not_admin.
func (a *API) requireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		role, ok, err := a.svc.AdminRole(r.Context(), userID(r))
		if err != nil {
			writeErr(w, err)
			return
		}
		if !ok {
			writeErr(w, service.ErrNotAdmin)
			return
		}
		ctx := service.WithRole(r.Context(), service.ActorRole(role))
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, adminRoleKey{}, role)))
	})
}

// requireOwner (after requireAdmin) rejects plain admins with 403 owner_only.
func (a *API) requireOwner(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if adminRole(r) != "owner" {
			writeErr(w, service.ErrOwnerOnly)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// adminRole is "owner" or "admin" inside the admin group.
func adminRole(r *http.Request) string {
	s, _ := r.Context().Value(adminRoleKey{}).(string)
	return s
}

const (
	defaultPageLimit = 50
	maxPageLimit     = 200
)

// pageParams reads ?cursor=&limit= (limit default 50, max 200). The cursor stays opaque; use service.EncodeCursor/DecodeCursor.
func pageParams(r *http.Request) (cursor string, limit int, err error) {
	q := r.URL.Query()
	limit = defaultPageLimit
	if v := q.Get("limit"); v != "" {
		n, e := strconv.Atoi(v)
		if e != nil || n < 1 {
			return "", 0, bad("invalid_limit", "limit must be a positive number.")
		}
		limit = min(n, maxPageLimit)
	}
	return q.Get("cursor"), limit, nil
}

// idParam reads a UUID URL parameter; a malformed one is a 404 not_found.
func idParam(r *http.Request, name string) (string, error) {
	id, ok := parseUUID(chi.URLParam(r, name))
	if !ok {
		return "", &service.Error{Status: http.StatusNotFound, Code: "not_found", Message: "Not found."}
	}
	return id, nil
}

// reasonIn is the body of destructive actions: {"reason": "..."}; validate with service.RequireReason in the service.
type reasonIn struct {
	Reason string `json:"reason"`
}

func (a *API) adminMe(w http.ResponseWriter, r *http.Request) {
	m, err := a.svc.AdminMe(r.Context(), userID(r))
	respond(w, http.StatusOK, m, err)
}

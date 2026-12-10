// Admin activity routes: the feed, one entry, and an entity timeline (T5).
package httpapi

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/service"
)

func (a *API) registerAdminActivity(r chi.Router) {
	r.Get("/activity", a.adminActivity)
	r.Get("/activity/entity/{type}/{id}", a.adminEntityTimeline)
	r.Get("/activity/{id}", a.adminActivityEntry)
}

func activityFilter(r *http.Request) service.ActivityFilter {
	q := r.URL.Query()
	return service.ActivityFilter{Kind: q.Get("kind"), ActorRole: q.Get("actor_role"), ActorID: q.Get("actor_id"),
		EntityType: q.Get("entity_type"), EntityID: q.Get("entity_id"), MerchantID: q.Get("merchant_id"),
		ActionPrefix: q.Get("action_prefix"), App: q.Get("app"), Q: q.Get("q"), SubjectID: q.Get("subject_id"), From: q.Get("from"), To: q.Get("to")}
}

func (a *API) adminActivity(w http.ResponseWriter, r *http.Request) {
	a.activityPage(w, r, activityFilter(r))
}

func (a *API) adminEntityTimeline(w http.ResponseWriter, r *http.Request) {
	f := activityFilter(r)
	f.EntityType, f.EntityID = chi.URLParam(r, "type"), chi.URLParam(r, "id")
	a.activityPage(w, r, f)
}

func (a *API) activityPage(w http.ResponseWriter, r *http.Request, f service.ActivityFilter) {
	cursor, limit, err := pageParams(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	pg, err := a.svc.AdminActivity(r.Context(), f, cursor, limit)
	respond(w, http.StatusOK, pg, err)
}

func (a *API) adminActivityEntry(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		writeErr(w, &service.Error{Status: http.StatusNotFound, Code: "not_found", Message: "Not found."})
		return
	}
	e, err := a.svc.AdminActivityEntry(r.Context(), id)
	respond(w, http.StatusOK, e, err)
}

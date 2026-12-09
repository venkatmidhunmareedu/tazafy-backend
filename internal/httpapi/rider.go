package httpapi

import (
	"context"
	"net/http"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/service"
)

type riderKey struct{}

// requireRider loads the caller's rider profile (403 forbidden when there is none).
func (a *API) requireRider(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rd, err := a.svc.RiderFor(r.Context(), userID(r))
		if err != nil {
			writeErr(w, err)
			return
		}
		ctx := service.WithRole(r.Context(), "rider")
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, riderKey{}, rd)))
	})
}

func rider(r *http.Request) *service.RiderState {
	return r.Context().Value(riderKey{}).(*service.RiderState)
}

func (a *API) riderMe(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, rider(r)) }

func (a *API) riderStatus(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IsOnline *bool `json:"is_online"`
	}
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.IsOnline == nil {
		writeErr(w, &service.Error{Status: http.StatusUnprocessableEntity, Code: "validation_failed", Message: "is_online is required."})
		return
	}
	s, err := a.svc.SetOnline(r.Context(), rider(r), *in.IsOnline)
	respond(w, http.StatusOK, s, err)
}

func (a *API) riderLocation(w http.ResponseWriter, r *http.Request) {
	var in struct{ Lat, Lng *float64 }
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.Lat == nil || in.Lng == nil {
		writeErr(w, &service.Error{Status: http.StatusUnprocessableEntity, Code: "validation_failed", Message: "lat and lng are required."})
		return
	}
	rd := rider(r)
	if !a.locations.Allow(rd.RiderID) { // over the 1 per 5 s limit: accept and ignore
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := a.svc.RecordLocation(r.Context(), rd, *in.Lat, *in.Lng); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) riderDeliveries(w http.ResponseWriter, r *http.Request) {
	l, err := a.svc.RiderDeliveries(r.Context(), rider(r), r.URL.Query().Get("scope"))
	respond(w, http.StatusOK, l, err)
}

// deliveryRoute runs a body-less rider action on {id}.
func deliveryRoute(fn func(ctx context.Context, rd *service.RiderState, id string) (*service.RiderDelivery, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := pathID(w, r, "id")
		if !ok {
			return
		}
		d, err := fn(r.Context(), rider(r), id)
		respond(w, http.StatusOK, d, err)
	}
}

// deliveryBodyRoute is deliveryRoute for actions with a JSON body.
func deliveryBodyRoute[B any](fn func(ctx context.Context, rd *service.RiderState, id string, in B) (*service.RiderDelivery, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in B
		if err := decode(w, r, &in); err != nil {
			writeErr(w, err)
			return
		}
		id, ok := pathID(w, r, "id")
		if !ok {
			return
		}
		d, err := fn(r.Context(), rider(r), id, in)
		respond(w, http.StatusOK, d, err)
	}
}

func (a *API) declineDelivery(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	if err := a.svc.DeclineDelivery(r.Context(), rider(r), id); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

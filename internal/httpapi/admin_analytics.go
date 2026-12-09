// Admin analytics routes (read-only). Owned by T7.
package httpapi

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

func (a *API) registerAdminAnalytics(r chi.Router) {
	r.Get("/analytics/summary", func(w http.ResponseWriter, r *http.Request) {
		m, err := analyticsMerchant(r)
		if err != nil {
			writeErr(w, err)
			return
		}
		v, err := a.svc.AnalyticsSummary(r.Context(), r.URL.Query().Get("period"), m)
		respond(w, http.StatusOK, v, err)
	})
	r.Get("/analytics/hourly", func(w http.ResponseWriter, r *http.Request) {
		m, err := analyticsMerchant(r)
		if err != nil {
			writeErr(w, err)
			return
		}
		v, err := a.svc.AnalyticsHourly(r.Context(), r.URL.Query().Get("period"), m)
		respond(w, http.StatusOK, v, err)
	})
	r.Get("/analytics/series", func(w http.ResponseWriter, r *http.Request) {
		m, err := analyticsMerchant(r)
		if err != nil {
			writeErr(w, err)
			return
		}
		v, err := a.svc.AnalyticsSeries(r.Context(), r.URL.Query().Get("period"), m)
		respond(w, http.StatusOK, v, err)
	})
	r.Get("/analytics/shops", func(w http.ResponseWriter, r *http.Request) {
		v, err := a.svc.AnalyticsShops(r.Context(), r.URL.Query().Get("period"))
		respond(w, http.StatusOK, v, err)
	})
	r.Get("/analytics/riders", func(w http.ResponseWriter, r *http.Request) {
		v, err := a.svc.AnalyticsRiderStats(r.Context(), r.URL.Query().Get("period"))
		respond(w, http.StatusOK, v, err)
	})
	r.Get("/analytics/attention", func(w http.ResponseWriter, r *http.Request) {
		v, err := a.svc.AnalyticsAttention(r.Context())
		respond(w, http.StatusOK, v, err)
	})
	r.Get("/analytics/flagged", func(w http.ResponseWriter, r *http.Request) {
		v, err := a.svc.FlaggedCustomers(r.Context())
		respond(w, http.StatusOK, v, err)
	})
}

// analyticsMerchant validates the optional ?merchant_id= ("" = all shops).
func analyticsMerchant(r *http.Request) (string, error) {
	v := r.URL.Query().Get("merchant_id")
	if v == "" {
		return "", nil
	}
	id, ok := parseUUID(v)
	if !ok {
		return "", bad("invalid_merchant", "merchant_id is not valid.")
	}
	return id, nil
}

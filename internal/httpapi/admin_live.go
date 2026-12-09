// Admin live routes: the activity SSE stream and push-token registration (T8).
package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/realtime"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/service"
)

func (a *API) registerAdminLive(r chi.Router) {
	r.Get("/live", a.adminLive)
	r.Post("/push-tokens", a.adminAddPushToken)
	r.Delete("/push-tokens", a.adminRemovePushToken)
}

const replayLimit = 500

// adminLive streams activity notices (ids only) as SSE events named "activity" with `id: <activity id>`. A client
// that reconnects sends Last-Event-ID (or ?since=) and first receives the event rows it missed.
func (a *API) adminLive(w http.ResponseWriter, r *http.Request) {
	_, exp, err := a.svc.Tokens.ParseExp(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if err != nil {
		writeErr(w, errUnauthorized)
		return
	}
	since, hasSince := int64(0), false
	for _, v := range []string{r.URL.Query().Get("since"), r.Header.Get("Last-Event-ID")} {
		if v == "" {
			continue
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			writeErr(w, bad("invalid_since", "since must be an activity id."))
			return
		}
		since, hasSince = n, true
		break
	}
	// Listen before replaying so nothing falls between the replay and the live feed.
	l, err := realtime.ListenAdmin(r.Context(), a.svc.Pool.Config().ConnConfig.Copy(), a.svc.AdminChannel())
	if err != nil {
		writeErr(w, &service.Error{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "Realtime is unavailable."})
		return
	}
	defer l.Close()
	var missed []service.AdminNotice
	if hasSince {
		if missed, err = a.svc.AdminActivitySince(r.Context(), since, replayLimit); err != nil {
			writeErr(w, err)
			return
		}
	}

	rc := http.NewResponseController(w)
	write := func(s string) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := fmt.Fprint(w, s); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if !write(": connected\n\n") {
		return
	}
	last := since
	send := func(n service.AdminNotice) bool {
		if n.ID <= last {
			return true // already sent (replay and live overlap)
		}
		b, _ := json.Marshal(n)
		last = n.ID
		return write("id: " + strconv.FormatInt(n.ID, 10) + "\nevent: activity\ndata: " + string(b) + "\n\n")
	}
	for _, n := range missed {
		if !send(n) {
			return
		}
	}
	if len(missed) == replayLimit { // more than one page missed: tell the app to refetch instead of replaying forever
		if !write("event: resync\ndata: {}\n\n") {
			return
		}
	}

	ping := time.NewTicker(a.ssePing)
	defer ping.Stop()
	expiry := time.NewTimer(time.Until(exp))
	defer expiry.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-expiry.C: // the app reconnects with a fresh token
			return
		case <-ping.C:
			if !write(": ping\n\n") {
				return
			}
		case n, ok := <-l.C:
			if !ok {
				return
			}
			if !send(service.AdminNotice(n)) {
				return
			}
		}
	}
}

type pushTokenIn struct {
	Token string `json:"token"`
}

func (a *API) adminAddPushToken(w http.ResponseWriter, r *http.Request) {
	var in pushTokenIn
	if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if err := a.svc.AddAdminPushToken(r.Context(), userID(r), in.Token); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// adminRemovePushToken takes {"token"} in the body or ?token= (sign-out).
func (a *API) adminRemovePushToken(w http.ResponseWriter, r *http.Request) {
	var in pushTokenIn
	if t := r.URL.Query().Get("token"); t != "" {
		in.Token = t
	} else if err := decode(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if err := a.svc.RemoveAdminPushToken(r.Context(), userID(r), in.Token); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/realtime"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/service"
)

// translate maps a hub event to the SSE event name and data for one stream; ok is false when it is not for this stream.
type translate func(realtime.Event) (name string, data any, ok bool)

func merchantStream(merchant string) translate {
	return func(e realtime.Event) (string, any, bool) {
		if e.MerchantID != merchant {
			return "", nil, false
		}
		switch e.Event {
		case "order_placed":
			return e.Event, map[string]any{"order_id": e.OrderID, "order_number": e.OrderNumber}, true
		case "order_updated":
			return e.Event, map[string]string{"order_id": e.OrderID}, true
		case "delivery_updated":
			return e.Event, map[string]string{"order_id": e.OrderID, "delivery_id": e.DeliveryID}, true
		}
		return "", nil, false
	}
}

func riderStream(user string) translate {
	return func(e realtime.Event) (string, any, bool) {
		if e.RiderUserID != user || (e.Event != "delivery_assigned" && e.Event != "delivery_updated") {
			return "", nil, false
		}
		return e.Event, map[string]string{"delivery_id": e.DeliveryID}, true
	}
}

func (a *API) merchantEvents(w http.ResponseWriter, r *http.Request) {
	a.stream(w, r, merchantStream(mid(r)))
}

func (a *API) riderEvents(w http.ResponseWriter, r *http.Request) {
	a.stream(w, r, riderStream(userID(r)))
}

// stream serves one SSE connection until the client leaves, the hub drops it, the access token expires or the server stops.
func (a *API) stream(w http.ResponseWriter, r *http.Request, tr translate) {
	if a.hub == nil {
		writeErr(w, &service.Error{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "Realtime is unavailable."})
		return
	}
	_, exp, err := a.svc.Tokens.ParseExp(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if err != nil {
		writeErr(w, &service.Error{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "Sign in required."})
		return
	}
	// Subscribe before telling the client the stream is open, so nothing slips in between.
	sub := a.hub.Subscribe(func(e realtime.Event) bool { _, _, ok := tr(e); return ok })
	defer sub.Close()

	rc := http.NewResponseController(w)
	write := func(s string) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second)) // replaces the server-wide write timeout, per write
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
		case e, ok := <-sub.C:
			if !ok {
				return
			}
			name, data, _ := tr(e)
			b, _ := json.Marshal(data)
			if !write("event: " + name + "\ndata: " + string(b) + "\n\n") {
				return
			}
		}
	}
}

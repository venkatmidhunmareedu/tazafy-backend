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
		case "catalog_updated":
			return e.Event, struct{}{}, true
		}
		return "", nil, false
	}
}

// customerStream carries the shop's catalog changes to everyone, plus changes to the signed-in user's own orders.
func customerStream(merchant, user string) translate {
	return func(e realtime.Event) (string, any, bool) {
		switch e.Event {
		case "catalog_updated":
			if e.MerchantID == merchant {
				return e.Event, struct{}{}, true
			}
		case "order_placed", "order_updated", "delivery_updated":
			// AssignOrder also sends delivery_updated to the rider who lost the delivery; the customer needs only one copy.
			if user != "" && e.CustomerID == user && (e.Event != "delivery_updated" || e.RiderUserID == "") {
				return "order_updated", map[string]string{"order_id": e.OrderID}, true
			}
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
	a.authedStream(w, r, merchantStream(mid(r)))
}

func (a *API) riderEvents(w http.ResponseWriter, r *http.Request) {
	a.authedStream(w, r, riderStream(userID(r)))
}

var errUnauthorized = &service.Error{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "Sign in required."}

const maxAnonStreams = 2000

// customerEvents is public: signed-out shoppers get catalog changes only. A bearer token, when sent, must be valid.
func (a *API) customerEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("merchant_id")
	if q != "" {
		var ok bool
		if q, ok = parseUUID(q); !ok {
			writeErr(w, bad("invalid_merchant_id", "merchant_id must be a UUID."))
			return
		}
	}
	merchant, err := a.svc.MerchantID(r.Context(), q)
	if err != nil {
		writeErr(w, err)
		return
	}
	if r.Header.Get("Authorization") != "" {
		user, exp, err := a.svc.Tokens.ParseExp(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if err != nil {
			writeErr(w, errUnauthorized)
			return
		}
		a.stream(w, r, customerStream(merchant, user), exp)
		return
	}
	if a.anonStreams.Add(1) > maxAnonStreams {
		a.anonStreams.Add(-1)
		writeErr(w, &service.Error{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "Realtime is busy. Try again shortly."})
		return
	}
	defer a.anonStreams.Add(-1)
	a.stream(w, r, customerStream(merchant, ""), time.Time{})
}

func (a *API) authedStream(w http.ResponseWriter, r *http.Request, tr translate) {
	_, exp, err := a.svc.Tokens.ParseExp(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if err != nil {
		writeErr(w, errUnauthorized)
		return
	}
	a.stream(w, r, tr, exp)
}

// stream serves one SSE connection until the client leaves, the hub drops it, the access token expires (exp, when set)
// or the server stops.
func (a *API) stream(w http.ResponseWriter, r *http.Request, tr translate, exp time.Time) {
	if a.hub == nil {
		writeErr(w, &service.Error{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "Realtime is unavailable."})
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
	var expired <-chan time.Time // nil (never fires) for anonymous streams
	if !exp.IsZero() {
		expiry := time.NewTimer(time.Until(exp))
		defer expiry.Stop()
		expired = expiry.C
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case <-expired: // the app reconnects with a fresh token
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

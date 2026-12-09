// Package realtime fans Postgres NOTIFY payloads out to in-process subscribers.
package realtime

import (
	"context"
	"encoding/json"
	"log"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// Event is the NOTIFY payload. Event is one of order_placed, order_updated, delivery_assigned, delivery_updated,
// catalog_updated (shop settings, products or stock of MerchantID changed).
type Event struct {
	Event       string `json:"event"`
	MerchantID  string `json:"merchant_id"`
	OrderID     string `json:"order_id,omitempty"`
	OrderNumber int    `json:"order_number,omitempty"`
	DeliveryID  string `json:"delivery_id,omitempty"`
	RiderUserID string `json:"rider_user_id,omitempty"`
	CustomerID  string `json:"customer_id,omitempty"`
}

// Sub receives matching events on C. C is closed when the subscriber is dropped (too slow, hub reconnecting, hub stopped).
type Sub struct {
	C     chan Event
	match func(Event) bool
	h     *Hub
}

// Close unsubscribes; safe to call more than once.
func (s *Sub) Close() { s.h.drop(s) }

type Hub struct {
	dsn, channel string
	ready        chan struct{} // closed after the first successful LISTEN
	readyOnce    sync.Once
	mu           sync.Mutex
	subs         map[*Sub]struct{}
	stopped      bool
}

func NewHub(dsn, channel string) *Hub {
	return &Hub{dsn: dsn, channel: channel, ready: make(chan struct{}), subs: map[*Sub]struct{}{}}
}

// Ready is closed once the hub is listening.
func (h *Hub) Ready() <-chan struct{} { return h.ready }

// AppName is the application_name of the LISTEN connection (lets tests find and kill it).
func (h *Hub) AppName() string { return "tazafy-hub-" + h.channel }

// Subscribe returns a subscription for events accepted by match. After the hub stopped, C is already closed.
func (h *Hub) Subscribe(match func(Event) bool) *Sub {
	s := &Sub{C: make(chan Event, 32), match: match, h: h}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopped {
		close(s.C)
		return s
	}
	h.subs[s] = struct{}{}
	return s
}

func (h *Hub) drop(s *Sub) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.subs[s]; ok {
		delete(h.subs, s)
		close(s.C)
	}
}

func (h *Hub) dropAll(stop bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs {
		delete(h.subs, s)
		close(s.C)
	}
	h.stopped = h.stopped || stop
}

func (h *Hub) dispatch(e Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs {
		if !s.match(e) {
			continue
		}
		select {
		case s.C <- e:
		default: // slow subscriber: drop it rather than block everyone
			delete(h.subs, s)
			close(s.C)
		}
	}
}

// Run listens until ctx ends, reconnecting with backoff. Events may be missed while disconnected, so every
// subscriber is dropped on a lost connection; clients reconnect and refetch.
func (h *Hub) Run(ctx context.Context) {
	defer h.dropAll(true)
	backoff := 100 * time.Millisecond
	for ctx.Err() == nil {
		listening, err := h.listen(ctx)
		if ctx.Err() != nil {
			return
		}
		log.Printf("realtime: listen connection lost: %v", err)
		h.dropAll(false)
		if listening {
			backoff = 100 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 5*time.Second)
	}
}

func (h *Hub) listen(ctx context.Context) (listening bool, err error) {
	cfg, err := pgx.ParseConfig(h.dsn)
	if err != nil {
		return false, err
	}
	cfg.RuntimeParams["application_name"] = h.AppName()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return false, err
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = conn.Close(cctx)
	}()
	if _, err := conn.Exec(ctx, "listen "+pgx.Identifier{h.channel}.Sanitize()); err != nil {
		return false, err
	}
	h.readyOnce.Do(func() { close(h.ready) })
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return true, err
		}
		var e Event
		if json.Unmarshal([]byte(n.Payload), &e) == nil {
			h.dispatch(e)
		}
	}
}

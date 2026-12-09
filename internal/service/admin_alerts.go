// Admin alerts: push tokens, the activity replay for the admin stream, and the alert engine (T8).
package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

var errBadPushToken = fail(http.StatusBadRequest, "invalid_push_token", "Not a valid Expo push token.")

func validPushToken(t string) bool {
	return len(t) <= 200 && (strings.HasPrefix(t, "ExponentPushToken[") || strings.HasPrefix(t, "ExpoPushToken[")) && strings.HasSuffix(t, "]")
}

// AddAdminPushToken registers an Expo push token for the signed-in admin. A token belongs to one device, so it moves
// to this user if another user had it.
func (s *Service) AddAdminPushToken(ctx context.Context, userID, token string) error {
	token = strings.TrimSpace(token)
	if !validPushToken(token) {
		return errBadPushToken
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from admin_push_tokens where token = $1 and user_id <> $2`, token, userID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into admin_push_tokens (user_id, token) values ($1, $2) on conflict do nothing`, userID, token)
		return err
	})
}

// RemoveAdminPushToken unregisters one device (sign-out). Unknown tokens are fine.
func (s *Service) RemoveAdminPushToken(ctx context.Context, userID, token string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from admin_push_tokens where user_id = $1 and token = $2`, userID, strings.TrimSpace(token))
		return err
	})
}

// RemoveAllAdminPushTokens drops every token of a user. Call it, inside the same flow, when admin access is removed
// (T5: DELETE /admins/{id}, disabling an admin account).
func (s *Service) RemoveAllAdminPushTokens(ctx context.Context, tx pgx.Tx, userID string) error {
	_, err := tx.Exec(ctx, `delete from admin_push_tokens where user_id = $1`, userID)
	return err
}

// AdminActivitySince returns up to limit event rows with id > since, oldest first (replay after an SSE reconnect).
func (s *Service) AdminActivitySince(ctx context.Context, since int64, limit int) ([]AdminNotice, error) {
	rows, err := s.Pool.Query(ctx, `select id, kind, action, coalesce(entity_type, ''), coalesce(entity_id, ''), coalesce(merchant_id::text, '')
		from activity_log where kind = 'event' and id > $1 order by id limit $2`, since, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AdminNotice
	for rows.Next() {
		var n AdminNotice
		if err := rows.Scan(&n.ID, &n.Kind, &n.Action, &n.EntityType, &n.EntityID, &n.MerchantID); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// AlertConfig tunes the alert engine. Zero values take the defaults.
type AlertConfig struct {
	ExpoURL      string       // default https://exp.host/--/api/v2/push
	ExpoToken    string       // optional EXPO_ACCESS_TOKEN
	HTTP         *http.Client // injectable for tests
	Now          func() time.Time
	Interval     time.Duration // how often detection and retries run, default 1m
	RetryEvery   time.Duration // default 1m
	RetryWindow  time.Duration // give up (alert.failed) after this, default 1h
	ReceiptDelay time.Duration // wait before asking Expo for receipts, default 15m
	StuckPlaced  time.Duration // default 15m
	StuckReady   time.Duration // default 20m
	StuckArrived time.Duration // default 20m
}

func (c *AlertConfig) defaults() {
	d := func(v *time.Duration, def time.Duration) {
		if *v <= 0 {
			*v = def
		}
	}
	if c.ExpoURL == "" {
		c.ExpoURL = "https://exp.host/--/api/v2/push"
	}
	c.ExpoURL = strings.TrimRight(c.ExpoURL, "/")
	if c.HTTP == nil {
		c.HTTP = &http.Client{Timeout: 15 * time.Second}
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	d(&c.Interval, time.Minute)
	d(&c.RetryEvery, time.Minute)
	d(&c.RetryWindow, time.Hour)
	d(&c.ReceiptDelay, 15*time.Minute)
	d(&c.StuckPlaced, 15*time.Minute)
	d(&c.StuckReady, 20*time.Minute)
	d(&c.StuckArrived, 20*time.Minute)
}

// alert is one condition instance. Key identifies it for dedupe; Body must never hold names, phones or addresses.
type alert struct {
	Key, Kind, Title, Body string
	Cooldown               time.Duration // the same key does not fire again within this long after alert.sent/alert.failed
	EntityType, EntityID   string
	Data                   map[string]any // goes to the app so a tap opens the right screen (ids only)
}

type pendingAlert struct {
	alert
	first, next time.Time
}

type receiptRef struct {
	id, token string
	at        time.Time
}

// AlertEngine detects the three alert conditions, pushes them to admin devices and logs the outcome.
// State (pending retries, receipts to check) is in memory: after a restart an unsent alert is simply re-detected.
type AlertEngine struct {
	s        *Service
	cfg      AlertConfig
	mu       sync.Mutex
	pending  map[string]*pendingAlert
	receipts []receiptRef
}

func (s *Service) NewAlertEngine(cfg AlertConfig) *AlertEngine {
	cfg.defaults()
	return &AlertEngine{s: s, cfg: cfg, pending: map[string]*pendingAlert{}}
}

// RunAdminAlerts runs the engine until ctx ends, as a background job tagged system/system.
func (s *Service) RunAdminAlerts(ctx context.Context, cfg AlertConfig, logf func(string, ...any)) {
	e := s.NewAlertEngine(cfg)
	ctx = WithSystem(ctx)
	t := time.NewTicker(e.cfg.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := e.Tick(ctx); err != nil {
				logf("admin alerts job: %v", err)
			}
		}
	}
}

// Tick runs one round: detect new alerts, send or retry pending ones, check receipts.
func (e *AlertEngine) Tick(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.cfg.Now()
	found, derr := e.detect(ctx, now)
	for _, a := range found {
		if _, ok := e.pending[a.Key]; ok {
			continue
		}
		done, err := e.s.alertLogged(ctx, a.Key, now.Add(-a.Cooldown))
		if err != nil {
			return err
		}
		if !done {
			e.pending[a.Key] = &pendingAlert{alert: a, first: now, next: now}
		}
	}
	for key, p := range e.pending {
		if now.Before(p.next) {
			continue
		}
		n, err := e.send(ctx, p.alert, now)
		if err == nil && n > 0 {
			if lerr := e.log(ctx, "alert.sent", p.alert, map[string]any{"recipients": n}); lerr != nil {
				return lerr
			}
			delete(e.pending, key)
			continue
		}
		if !now.Before(p.first.Add(e.cfg.RetryWindow)) {
			reason := "no push token accepted the alert"
			if err != nil {
				reason = err.Error()
			}
			if lerr := e.log(ctx, "alert.failed", p.alert, map[string]any{"error": reason}); lerr != nil {
				return lerr
			}
			delete(e.pending, key)
			continue
		}
		p.next = now.Add(e.cfg.RetryEvery)
	}
	if err := e.checkReceipts(ctx, now); err != nil {
		return err
	}
	return derr
}

func (e *AlertEngine) log(ctx context.Context, action string, a alert, meta map[string]any) error {
	meta["key"], meta["kind"] = a.Key, a.Kind
	return e.s.tx(ctx, func(tx pgx.Tx) error {
		_, err := e.s.event(ctx, tx, Event{Action: action, EntityType: a.EntityType, EntityID: a.EntityID, Summary: a.Body, Meta: meta})
		return err
	})
}

// alertLogged reports whether the key already has an alert.sent or alert.failed row since `since`.
func (s *Service) alertLogged(ctx context.Context, key string, since time.Time) (bool, error) {
	var ok bool
	err := s.Pool.QueryRow(ctx, `select exists (select 1 from activity_log where kind = 'event' and action in ('alert.sent', 'alert.failed')
		and meta ->> 'key' = $1 and at > $2)`, key, since).Scan(&ok)
	return ok, err
}

const foreverCooldown = 100 * 365 * 24 * time.Hour

// detect finds the current alert conditions. Failures of one query do not hide the others.
func (e *AlertEngine) detect(ctx context.Context, now time.Time) ([]alert, error) {
	var out []alert
	var errs []error
	for _, f := range []func(context.Context, time.Time) ([]alert, error){e.loginBursts, e.flaggedCustomers, e.stuckOrders} {
		a, err := f(ctx, now)
		out = append(out, a...)
		errs = append(errs, err)
	}
	return out, errors.Join(errs...)
}

// Burst of failed logins: >= 5 auth.login_failed for one phone in 10 minutes. Fires again only after 10 quiet minutes
// have passed since the last alert for that phone.
func (e *AlertEngine) loginBursts(ctx context.Context, now time.Time) ([]alert, error) {
	rows, err := e.s.Pool.Query(ctx, `select meta ->> 'phone', count(*) from activity_log
		where action = 'auth.login_failed' and at > $1 and meta ->> 'phone' is not null
		group by 1 having count(*) >= 5`, now.Add(-10*time.Minute))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []alert
	for rows.Next() {
		var phone string
		var n int
		if err := rows.Scan(&phone, &n); err != nil {
			return nil, err
		}
		out = append(out, alert{Key: "login_burst:" + phone, Kind: "login_burst", Title: "Failed sign-ins",
			Body: fmt.Sprintf("%d failed sign-in attempts on one account in 10 min", n), Cooldown: 10 * time.Minute,
			Data: map[string]any{"screen": "signins"}})
	}
	return out, rows.Err()
}

// Newly flagged customer: >= 2 distinct orders failed as refused/not_found in 30 days. Once per customer per 30 days.
func (e *AlertEngine) flaggedCustomers(ctx context.Context, now time.Time) ([]alert, error) {
	rows, err := e.s.Pool.Query(ctx, `select o.customer_id::text, count(distinct o.id), (array_agg(o.id::text order by d.failed_at desc))[1],
			(array_agg(o.order_number order by d.failed_at desc))[1]
		from deliveries d join orders o on o.id = d.order_id
		where d.status = 'failed' and d.failure_reason in ('refused', 'not_found') and d.failed_at > $1
		group by o.customer_id having count(distinct o.id) >= 2`, now.Add(-30*24*time.Hour))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []alert
	for rows.Next() {
		var cust, order string
		var n, num int
		if err := rows.Scan(&cust, &n, &order, &num); err != nil {
			return nil, err
		}
		out = append(out, alert{Key: "flagged:" + cust, Kind: "customer_flagged", Title: "Customer flagged",
			Body: fmt.Sprintf("Customer flagged: %d failed deliveries in 30 days (latest order #%d)", n, num), Cooldown: 30 * 24 * time.Hour,
			EntityType: "user", EntityID: cust, Data: map[string]any{"screen": "customer", "customer_id": cust, "order_id": order}})
	}
	return out, rows.Err()
}

// Stuck orders: placed too long, ready with no accepted delivery, or arrived without delivering. Once per order and
// state. Only the last 12 hours are looked at, so old data does not flood the first run.
func (e *AlertEngine) stuckOrders(ctx context.Context, now time.Time) ([]alert, error) {
	rows, err := e.s.Pool.Query(ctx, `
		select o.id::text, o.order_number, 'placed', o.created_at from orders o
		  where o.status = 'placed' and o.created_at <= $1::timestamptz - make_interval(secs => $2) and o.created_at > $1::timestamptz - interval '12 hours'
		union all
		select o.id::text, o.order_number, 'ready', o.ready_at from orders o left join deliveries d on d.order_id = o.id
		  where o.status = 'ready' and o.ready_at <= $1::timestamptz - make_interval(secs => $3) and o.ready_at > $1::timestamptz - interval '12 hours'
		    and (d.id is null or d.status in ('assigned', 'declined'))
		union all
		select o.id::text, o.order_number, 'arrived', d.arrived_at from deliveries d join orders o on o.id = d.order_id
		  where d.status = 'arrived' and d.arrived_at <= $1::timestamptz - make_interval(secs => $4) and d.arrived_at > $1::timestamptz - interval '12 hours'`,
		now, e.cfg.StuckPlaced.Seconds(), e.cfg.StuckReady.Seconds(), e.cfg.StuckArrived.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []alert
	for rows.Next() {
		var id, state string
		var num int
		var since time.Time
		if err := rows.Scan(&id, &num, &state, &since); err != nil {
			return nil, err
		}
		out = append(out, alert{Key: "stuck:" + id + ":" + state, Kind: "order_stuck", Title: "Order stuck",
			Body: fmt.Sprintf("Order #%d stuck in %s %d min", num, state, int(math.Round(now.Sub(since).Minutes()))), Cooldown: foreverCooldown,
			EntityType: "order", EntityID: id, Data: map[string]any{"screen": "order", "order_id": id}})
	}
	return out, rows.Err()
}

// --- Expo push API ---

type expoMessage struct {
	To       string         `json:"to"`
	Title    string         `json:"title"`
	Body     string         `json:"body"`
	Data     map[string]any `json:"data,omitempty"`
	Sound    string         `json:"sound,omitempty"`
	Priority string         `json:"priority,omitempty"`
}

type expoTicket struct {
	Status  string `json:"status"`
	ID      string `json:"id"`
	Message string `json:"message"`
	Details struct {
		Error string `json:"error"`
	} `json:"details"`
}

func (e *AlertEngine) post(ctx context.Context, path string, in, out any) error {
	b, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.cfg.ExpoURL+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if e.cfg.ExpoToken != "" {
		req.Header.Set("Authorization", "Bearer "+e.cfg.ExpoToken)
	}
	resp, err := e.cfg.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("expo push: HTTP %d", resp.StatusCode)
	}
	return json.Unmarshal(body, out)
}

func (e *AlertEngine) tokens(ctx context.Context) ([]string, error) {
	rows, err := e.s.Pool.Query(ctx, `select distinct t.token from admin_push_tokens t
		join platform_admins pa on pa.user_id = t.user_id join users u on u.id = t.user_id where u.blocked_at is null`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// send pushes a to every admin device and returns how many tickets were accepted. Devices Expo says are gone are pruned.
// Admins are few, so one request (Expo allows 100 messages) is enough.
func (e *AlertEngine) send(ctx context.Context, a alert, now time.Time) (int, error) {
	tokens, err := e.tokens(ctx)
	if err != nil {
		return 0, err
	}
	if len(tokens) == 0 {
		return 0, errors.New("no admin push tokens registered")
	}
	if len(tokens) > 100 {
		tokens = tokens[:100]
	}
	msgs := make([]expoMessage, len(tokens))
	for i, t := range tokens {
		data := map[string]any{"type": a.Kind}
		for k, v := range a.Data {
			data[k] = v
		}
		msgs[i] = expoMessage{To: t, Title: a.Title, Body: a.Body, Data: data, Sound: "default", Priority: "high"}
	}
	var res struct {
		Data []expoTicket `json:"data"`
	}
	if err := e.post(ctx, "/send", msgs, &res); err != nil {
		return 0, err
	}
	ok := 0
	for i, t := range res.Data {
		if i >= len(tokens) {
			break
		}
		switch {
		case t.Status == "ok":
			ok++
			if t.ID != "" {
				e.receipts = append(e.receipts, receiptRef{id: t.ID, token: tokens[i], at: now})
			}
		case t.Details.Error == "DeviceNotRegistered":
			if err := e.prune(ctx, tokens[i]); err != nil {
				return ok, err
			}
		}
	}
	if ok == 0 {
		return 0, errors.New("expo push: no ticket accepted")
	}
	return ok, nil
}

func (e *AlertEngine) prune(ctx context.Context, token string) error {
	return e.s.tx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from admin_push_tokens where token = $1`, token)
		return err
	})
}

// checkReceipts asks Expo how delivery went for tickets older than ReceiptDelay and prunes DeviceNotRegistered tokens.
// Receipts Expo has not produced yet stay queued for 24 hours.
func (e *AlertEngine) checkReceipts(ctx context.Context, now time.Time) error {
	var due, keep []receiptRef
	for _, r := range e.receipts {
		switch {
		case now.Sub(r.at) >= 24*time.Hour:
		case now.Sub(r.at) >= e.cfg.ReceiptDelay:
			due = append(due, r)
		default:
			keep = append(keep, r)
		}
	}
	e.receipts = keep
	if len(due) == 0 {
		return nil
	}
	if len(due) > 1000 {
		keep, due = due[1000:], due[:1000]
		e.receipts = append(e.receipts, keep...)
	}
	ids := make([]string, len(due))
	for i, r := range due {
		ids[i] = r.id
	}
	var res struct {
		Data map[string]expoTicket `json:"data"`
	}
	if err := e.post(ctx, "/getReceipts", map[string]any{"ids": ids}, &res); err != nil {
		e.receipts = append(e.receipts, due...) // try again next tick
		return nil
	}
	for _, r := range due {
		rc, found := res.Data[r.id]
		if !found {
			e.receipts = append(e.receipts, r)
			continue
		}
		if rc.Details.Error == "DeviceNotRegistered" {
			if err := e.prune(ctx, r.token); err != nil {
				return err
			}
		}
	}
	return nil
}

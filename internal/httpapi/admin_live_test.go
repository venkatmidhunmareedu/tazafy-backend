package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/service"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/testkit"
)

const tokA = "ExponentPushToken[aaaaaaaaaaaaaaaaaaaaaa]"

// liveEvent writes an event row and notifies the admin channel like Service.event does.
func liveEvent(e *testkit.Env, action string) int64 {
	var id int64
	e.Scan(&id, `insert into activity_log (kind, action, entity_type, entity_id) values ('event', $1, 'order', 'x') returning id`, action)
	p, _ := json.Marshal(map[string]any{"id": id, "kind": "event", "action": action, "entity_type": "order", "entity_id": "x"})
	e.Exec(`select pg_notify($1, $2)`, e.Svc.AdminChannel(), string(p))
	return id
}

func TestAdminLive_NonAdminForbidden(t *testing.T) {
	e := testkit.New(t)
	_, cust := e.User("9876500001")
	if st, _ := e.Do("GET", "/v1/admin/live", cust, nil); st != 403 {
		t.Fatalf("customer: %d", st)
	}
	if st, _ := e.Do("POST", "/v1/admin/push-tokens", cust, map[string]string{"token": tokA}); st != 403 {
		t.Fatalf("push token: %d", st)
	}
}

func TestAdminLive_DeliversNewEvent(t *testing.T) {
	e := testkit.New(t)
	_, adm := e.Admin("9876544521", "admin")
	srv := httptest.NewServer(e.Handler)
	t.Cleanup(srv.Close) // runs after the stream contexts are cancelled
	s := openSSE(t, srv, "/v1/admin/live", adm)
	id := liveEvent(e, "order.accepted")
	l := s.next("event: activity", 5*time.Second)
	if l == "" {
		t.Fatal("no activity event")
	}
	d := s.next("data:", 2*time.Second)
	if !strings.Contains(d, fmt.Sprintf(`"id":%d`, id)) || !strings.Contains(d, "order.accepted") {
		t.Fatalf("data %q", d)
	}
}

func TestAdminLive_ReplaysMissedRowsOnReconnect(t *testing.T) {
	e := testkit.New(t)
	_, adm := e.Admin("9876544521", "admin")
	srv := httptest.NewServer(e.Handler)
	t.Cleanup(srv.Close) // runs after the stream contexts are cancelled
	first := liveEvent(e, "a.one")
	second := liveEvent(e, "a.two")
	e.Exec(`insert into activity_log (kind, action) values ('change', 'orders.update')`) // change rows are not replayed
	third := liveEvent(e, "a.three")
	s := openSSE(t, srv, fmt.Sprintf("/v1/admin/live?since=%d", first), adm)
	for _, want := range []int64{second, third} {
		if l := s.next(fmt.Sprintf("id: %d", want), 5*time.Second); l == "" {
			t.Fatalf("missing replay of %d", want)
		}
	}
	if l := s.next("a.one", 300*time.Millisecond); l != "" {
		t.Fatalf("replayed already-seen row: %q", l)
	}
	if l := s.next("orders.update", 100*time.Millisecond); l != "" {
		t.Fatalf("replayed a change row: %q", l)
	}
	fourth := liveEvent(e, "a.four") // live after replay
	if l := s.next(fmt.Sprintf("id: %d", fourth), 5*time.Second); l == "" {
		t.Fatal("no live event after replay")
	}
	if st, _ := e.Do("GET", "/v1/admin/live?since=abc", adm, nil); st != 400 {
		t.Fatalf("bad since: %d", st)
	}
}

func TestAdminPushTokens_RegisterAndRemove(t *testing.T) {
	e := testkit.New(t)
	a1, adm1 := e.Admin("9876544521", "admin")
	_, adm2 := e.Admin("9876544522", "admin")
	if st, _ := e.Do("POST", "/v1/admin/push-tokens", adm1, map[string]string{"token": "nope"}); st != 400 {
		t.Fatalf("invalid token: %d", st)
	}
	for i := 0; i < 2; i++ { // idempotent
		if st, b := e.Do("POST", "/v1/admin/push-tokens", adm1, map[string]string{"token": tokA}); st != 200 {
			t.Fatalf("register: %d %v", st, b)
		}
	}
	if n := e.Count(`select count(*) from admin_push_tokens where user_id = $1`, a1); n != 1 {
		t.Fatalf("rows %d", n)
	}
	e.Do("POST", "/v1/admin/push-tokens", adm2, map[string]string{"token": tokA}) // the device now belongs to admin 2
	if n := e.Count(`select count(*) from admin_push_tokens where user_id = $1`, a1); n != 0 {
		t.Fatalf("token stayed with first admin")
	}
	if st, _ := e.Do("DELETE", "/v1/admin/push-tokens", adm1, map[string]string{"token": tokA}); st != 200 || e.Count(`select count(*) from admin_push_tokens`) != 1 {
		t.Fatal("another admin removed a token it does not own")
	}
	if st, _ := e.Do("DELETE", "/v1/admin/push-tokens", adm2, map[string]string{"token": tokA}); st != 200 || e.Count(`select count(*) from admin_push_tokens`) != 0 {
		t.Fatal("not removed")
	}
}

// --- alert engine ---

type fakeExpo struct {
	mu       sync.Mutex
	sends    []string // raw /send bodies
	receipts []string // raw /getReceipts bodies
	status   int      // /send HTTP status; 0 = 200
	ticket   func(i int, to string) map[string]any
	receipt  func(id string) map[string]any
	srv      *httptest.Server
}

func newFakeExpo(t *testing.T) *fakeExpo {
	f := &fakeExpo{ticket: func(i int, _ string) map[string]any {
		return map[string]any{"status": "ok", "id": fmt.Sprintf("tk-%d", i)}
	}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/send"):
			f.sends = append(f.sends, string(b))
			if f.status != 0 {
				w.WriteHeader(f.status)
				return
			}
			var msgs []map[string]any
			_ = json.Unmarshal(b, &msgs)
			out := []map[string]any{}
			for i, m := range msgs {
				out = append(out, f.ticket(i, m["to"].(string)))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": out})
		case strings.HasSuffix(r.URL.Path, "/getReceipts"):
			f.receipts = append(f.receipts, string(b))
			var in struct{ IDs []string }
			_ = json.Unmarshal(b, &in)
			out := map[string]any{}
			for _, id := range in.IDs {
				if f.receipt != nil {
					out[id] = f.receipt(id)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": out})
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeExpo) sendCount() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.sends) }

type engineEnv struct {
	e     *testkit.Env
	f     *fakeExpo
	clock time.Time
	eng   *service.AlertEngine
	m, c  string
}

func newEngineEnv(t *testing.T, mod func(*service.AlertConfig)) *engineEnv {
	e := testkit.New(t)
	x := &engineEnv{e: e, f: newFakeExpo(t), clock: time.Now()}
	_, adm := e.Admin("9876544521", "admin")
	if st, _ := e.Do("POST", "/v1/admin/push-tokens", adm, map[string]string{"token": tokA}); st != 200 {
		t.Fatal("register token")
	}
	x.m = e.Merchant("Shop")
	x.c, _ = e.User("9876500001")
	cfg := service.AlertConfig{ExpoURL: x.f.srv.URL, HTTP: x.f.srv.Client(), Now: func() time.Time { return x.clock }, ReceiptDelay: time.Nanosecond}
	if mod != nil {
		mod(&cfg)
	}
	x.eng = e.Svc.NewAlertEngine(cfg)
	return x
}

func (x *engineEnv) tick(t *testing.T) {
	t.Helper()
	if err := x.eng.Tick(service.WithSystem(context.Background())); err != nil {
		t.Fatal(err)
	}
}

// order inserts an order for the customer; createdAgo makes it old enough to be stuck.
func (x *engineEnv) order(num int, status string, createdAgo time.Duration) string {
	var id string
	x.e.Scan(&id, `insert into orders (merchant_id, order_number, customer_id, idempotency_key, customer_name, customer_phone, address, total_amount, status, created_at, ready_at)
		values ($1, $2, $3, gen_random_uuid(), 'Asha Verma', '9876543210', '12 Rose Street', 100, $4, now() - make_interval(secs => $5), now() - make_interval(secs => $5)) returning id`,
		x.m, num, x.c, status, createdAgo.Seconds())
	return id
}

func (x *engineEnv) logged(action string) int {
	return x.e.Count(`select count(*) from activity_log where action = $1`, action)
}

func noPII(t *testing.T, bodies ...string) {
	t.Helper()
	for _, b := range bodies {
		for _, bad := range []string{"Asha", "Verma", "9876543210", "Rose Street", "98••••"} {
			if strings.Contains(b, bad) {
				t.Errorf("PII %q in %s", bad, b)
			}
		}
	}
}

func TestAlerts_StuckOrderFiresOnce(t *testing.T) {
	x := newEngineEnv(t, nil)
	x.order(7, "placed", 30*time.Minute)
	x.order(8, "placed", 2*time.Minute) // not stuck yet
	x.tick(t)
	x.tick(t)
	x.clock = x.clock.Add(time.Minute)
	x.tick(t)
	if x.f.sendCount() != 1 || x.logged("alert.sent") != 1 {
		t.Fatalf("sends %d, alert.sent %d", x.f.sendCount(), x.logged("alert.sent"))
	}
	if !strings.Contains(x.f.sends[0], "Order #7 stuck in placed 30 min") || strings.Contains(x.f.sends[0], "#8") {
		t.Fatalf("body %s", x.f.sends[0])
	}
	noPII(t, x.f.sends[0])
	var by string
	x.e.Scan(&by, `select coalesce(actor_role, '') || '/' || app from activity_log where action = 'alert.sent'`)
	if by != "system/system" {
		t.Fatalf("actor %q", by)
	}
}

func TestAlerts_LoginBurstFiresOnce(t *testing.T) {
	x := newEngineEnv(t, nil)
	for i := 0; i < 4; i++ {
		x.e.Exec(`insert into activity_log (kind, action, meta) values ('event', 'auth.login_failed', '{"phone":"9876543210"}')`)
	}
	x.tick(t)
	if x.f.sendCount() != 0 {
		t.Fatal("4 failures must not alert")
	}
	x.e.Exec(`insert into activity_log (kind, action, meta) values ('event', 'auth.login_failed', '{"phone":"9876543210"}')`)
	x.tick(t)
	x.tick(t)
	if x.f.sendCount() != 1 || x.logged("alert.sent") != 1 {
		t.Fatalf("sends %d", x.f.sendCount())
	}
	noPII(t, x.f.sends[0])
}

func TestAlerts_FlaggedCustomerFiresOnce(t *testing.T) {
	x := newEngineEnv(t, nil)
	fail := func(num int, reason string) {
		id := x.order(num, "cancelled", time.Hour)
		x.e.Exec(`insert into deliveries (order_id, status, failure_reason, failed_at) values ($1, 'failed', $2, now())`, id, reason)
	}
	fail(1, "refused")
	fail(2, "other") // not a strike reason
	x.tick(t)
	if x.f.sendCount() != 0 {
		t.Fatal("one strike must not alert")
	}
	fail(3, "not_found")
	x.tick(t)
	x.tick(t)
	fail(4, "refused") // already flagged: no second alert
	x.tick(t)
	if x.f.sendCount() != 1 || x.logged("alert.sent") != 1 {
		t.Fatalf("sends %d", x.f.sendCount())
	}
	noPII(t, x.f.sends[0])
}

func TestAlerts_DeviceNotRegisteredPrunesToken(t *testing.T) {
	x := newEngineEnv(t, nil)
	_, adm2 := x.e.Admin("9876544522", "admin")
	tokB := "ExponentPushToken[bbbbbbbbbbbbbbbbbbbbbb]"
	x.e.Do("POST", "/v1/admin/push-tokens", adm2, map[string]string{"token": tokB})
	x.f.ticket = func(_ int, to string) map[string]any {
		if to == tokB {
			return map[string]any{"status": "error", "message": "gone", "details": map[string]any{"error": "DeviceNotRegistered"}}
		}
		return map[string]any{"status": "ok", "id": "rcpt-a"}
	}
	x.order(7, "placed", 30*time.Minute)
	x.tick(t)
	if n := x.e.Count(`select count(*) from admin_push_tokens where token = $1`, tokB); n != 0 {
		t.Fatal("ticket-level DeviceNotRegistered token not pruned")
	}
	if x.logged("alert.sent") != 1 {
		t.Fatal("alert.sent missing")
	}
	// Receipt-level: the remaining token turns out to be dead.
	x.f.receipt = func(string) map[string]any {
		return map[string]any{"status": "error", "details": map[string]any{"error": "DeviceNotRegistered"}}
	}
	x.clock = x.clock.Add(time.Minute)
	x.tick(t)
	if len(x.f.receipts) != 1 || !strings.Contains(x.f.receipts[0], "rcpt-a") {
		t.Fatalf("receipts checked: %v", x.f.receipts)
	}
	if n := x.e.Count(`select count(*) from admin_push_tokens`); n != 0 {
		t.Fatalf("receipt-level token not pruned, %d left", n)
	}
}

func TestAlerts_RetriesThenLogsFailed(t *testing.T) {
	x := newEngineEnv(t, nil)
	x.f.status = 500
	x.order(7, "placed", 30*time.Minute)
	x.tick(t)
	x.tick(t) // same instant: not due yet
	if x.f.sendCount() != 1 {
		t.Fatalf("sends %d", x.f.sendCount())
	}
	for i := 0; i < 3; i++ {
		x.clock = x.clock.Add(time.Minute)
		x.tick(t)
	}
	if x.f.sendCount() != 4 {
		t.Fatalf("retries every minute: %d sends", x.f.sendCount())
	}
	if x.logged("alert.failed") != 0 || x.logged("alert.sent") != 0 {
		t.Fatal("nothing should be logged inside the window")
	}
	x.clock = x.clock.Add(time.Hour)
	x.tick(t)
	if x.logged("alert.failed") != 1 {
		t.Fatalf("alert.failed %d", x.logged("alert.failed"))
	}
	n := x.f.sendCount()
	x.clock = x.clock.Add(time.Minute)
	x.tick(t)
	if x.f.sendCount() != n || x.logged("alert.failed") != 1 {
		t.Fatal("alert kept firing after alert.failed")
	}
}

func TestAlerts_RecoversWithinWindow(t *testing.T) {
	x := newEngineEnv(t, nil)
	x.f.status = 503
	x.order(7, "placed", 30*time.Minute)
	x.tick(t)
	x.f.mu.Lock()
	x.f.status = 0
	x.f.mu.Unlock()
	x.clock = x.clock.Add(time.Minute)
	x.tick(t)
	if x.logged("alert.sent") != 1 || x.logged("alert.failed") != 0 {
		t.Fatal("expected one alert.sent after recovery")
	}
}

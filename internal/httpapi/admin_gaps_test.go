package httpapi_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/service"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/testkit"
)

const tokB = "ExponentPushToken[bbbbbbbbbbbbbbbbbbbbbb]"

func badLogin(e *testkit.Env, phone string) int {
	st, _ := e.DoApp("POST", "/v1/auth/login", "", "admin", map[string]any{"phone": phone, "password": "wrong-password"})
	return st
}

func TestAuthEvents_FailedLoginRowCommitsWithFullPhone(t *testing.T) {
	e := testkit.New(t)
	staff(e, "9111111111", "correct horse battery")
	if st := badLogin(e, "9111111111"); st != 401 {
		t.Fatalf("status %d", st)
	}
	if n := e.Count(`select count(*) from activity_log where action = 'auth.login_failed' and meta ->> 'phone' = '9111111111'
		and actor_role = 'system' and app = 'admin' and actor_user_id is null`); n != 1 {
		t.Fatalf("login_failed rows: %d", n)
	}
	var meta string
	e.Scan(&meta, `select meta::text from activity_log where action = 'auth.login_failed'`)
	if strings.Contains(meta, "wrong-password") || strings.Contains(meta, "password\"") {
		t.Fatalf("password in meta: %s", meta)
	}
	// unknown phone is logged too (indistinguishable from a wrong password)
	badLogin(e, "9222222222")
	if n := e.Count(`select count(*) from activity_log where action = 'auth.login_failed'`); n != 2 {
		t.Fatalf("rows %d", n)
	}
	// the activity list masks the phone, the detail returns it in full
	_, tok := e.Admin("9876500001", "admin")
	_, l := acctDoRaw(e, tok, "/activity?action_prefix=auth.login_failed")
	item := l["items"].([]any)[0].(map[string]any)
	if p := item["meta"].(map[string]any)["phone"]; !strings.Contains(p.(string), "••") {
		t.Fatalf("list not masked: %v", p)
	}
	if strings.Contains(item["summary"].(string), "9222222222") || strings.Contains(item["summary"].(string), "9111111111") {
		t.Fatalf("summary leaks phone: %v", item["summary"])
	}
	id := int64(item["id"].(float64))
	_, d := acctDoRaw(e, tok, "/activity/"+itoa(id))
	if d["meta"].(map[string]any)["phone"] == nil || strings.Contains(d["meta"].(map[string]any)["phone"].(string), "•") {
		t.Fatalf("detail not full: %v", d["meta"])
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func acctDoRaw(e *testkit.Env, tok, path string) (int, map[string]any) {
	return acctDo(e, tok, "GET", path, nil)
}

func TestAuthEvents_SuccessfulLoginWritesEvent(t *testing.T) {
	e := testkit.New(t)
	id := staff(e, "9111111111", "correct horse battery")
	st, _ := e.DoApp("POST", "/v1/auth/login", "", "merchant", map[string]any{"phone": "9111111111", "password": "correct horse battery"})
	if st != 200 {
		t.Fatalf("login %d", st)
	}
	if n := e.Count(`select count(*) from activity_log where action = 'auth.login_succeeded' and actor_user_id = $1 and app = 'merchant'
		and meta ->> 'phone' = '9111111111'`, id); n != 1 {
		t.Fatalf("login_succeeded rows: %d", n)
	}
}

func TestAuthEvents_FiveFailuresTriggerAnalyticsBurstAndAlert(t *testing.T) {
	x := newEngineEnv(t, nil)
	staff(x.e, "9111111111", "correct horse battery")
	for i := 0; i < 5; i++ {
		if st := badLogin(x.e, "9111111111"); st != 401 {
			t.Fatalf("attempt %d: %d", i, st)
		}
	}
	_, tok := x.e.Admin("9876500009", "admin")
	st, b := acctDo(x.e, tok, "GET", "/analytics/attention", nil)
	bursts, _ := b["login_bursts"].([]any)
	if st != 200 || len(bursts) != 1 || bursts[0].(map[string]any)["phone"] != "91••••1111" || bursts[0].(map[string]any)["failures"] != 5.0 {
		t.Fatalf("attention %d %v", st, b)
	}
	x.tick(t)
	if x.f.sendCount() != 1 || x.logged("alert.sent") != 1 {
		t.Fatalf("alert sends %d", x.f.sendCount())
	}
}

func TestRider_DisabledRiderRejectedAndNotAssignable(t *testing.T) {
	e := testkit.New(t)
	rid, uid, rtok := e.Rider("9876500002")
	_, admTok := e.Admin("9876500001", "admin")
	m := e.Merchant("Shop")
	_, mtok := e.Member(m, "9876500003", "owner")
	if st, _ := e.DoApp("GET", "/v1/rider/me", rtok, "rider", nil); st != 200 {
		t.Fatalf("rider before: %d", st)
	}
	if st, _ := e.DoApp("GET", "/v1/merchant/"+m+"/riders", mtok, "merchant", nil); st != 200 {
		t.Fatal(st)
	}
	st, b := acctDo(e, admTok, "POST", "/accounts/"+uid+"/rider-access", map[string]any{"enabled": false, "reason": "bike stolen"})
	acctWantOK(t, st, b)
	st, b = e.DoApp("GET", "/v1/rider/me", rtok, "rider", nil)
	acctWantErr(t, st, b, 403, "rider_disabled")
	// merchant picker no longer lists the rider
	_, raw := e.DoRaw("GET", "/v1/merchant/"+m+"/riders", mtok, nil)
	if strings.Contains(raw, rid) {
		t.Fatalf("disabled rider in picker: %s", raw)
	}
	// admin riders list marks them disabled; account detail carries who and when
	_, d := acctDo(e, admTok, "GET", "/accounts/"+uid, nil)
	r := d["rider"].(map[string]any)
	by, _ := r["disabled_by"].(map[string]any)
	if r["disabled_at"] == nil || by["name"] != "Test User" || by["id"] == "" {
		t.Fatalf("rider detail %v", r)
	}
	acctDo(e, admTok, "POST", "/accounts/"+uid+"/rider-access", map[string]any{"enabled": true, "reason": "found"})
	_, d = acctDo(e, admTok, "GET", "/accounts/"+uid, nil)
	r = d["rider"].(map[string]any)
	if v, ok := r["disabled_at"]; !ok || v != nil || r["disabled_by"] != nil {
		t.Fatalf("rider detail after enable %v", r)
	}
	if st, _ := e.DoApp("GET", "/v1/rider/me", rtok, "rider", nil); st != 200 {
		t.Fatalf("rider after enable: %d", st)
	}
	// non-riders have no rider block
	cid, _ := e.User("9876500044")
	_, d = acctDo(e, admTok, "GET", "/accounts/"+cid, nil)
	if _, ok := d["rider"]; ok {
		t.Fatalf("customer has rider block: %v", d)
	}
}

func TestPushTokens_RemovedWhenAdminRemovedOrDisabled(t *testing.T) {
	e := testkit.New(t)
	_, own := e.Admin("9876500001", "owner")
	a1, t1 := e.Admin("9876500002", "admin")
	a2, t2 := e.Admin("9876500003", "admin")
	for _, c := range []struct{ tok, push string }{{t1, tokA}, {t2, tokB}} {
		if st, _ := e.Do("POST", "/v1/admin/push-tokens", c.tok, map[string]string{"token": c.push}); st != 200 {
			t.Fatal("register")
		}
	}
	st, b := acctDo(e, own, "DELETE", "/admins/"+a1, map[string]any{"reason": "left"})
	acctWantOK(t, st, b)
	if n := e.Count(`select count(*) from admin_push_tokens where user_id = $1`, a1); n != 0 {
		t.Fatalf("tokens after removal: %d", n)
	}
	st, b = acctDo(e, own, "POST", "/accounts/"+a2+"/disable", map[string]any{"reason": "suspended"})
	acctWantOK(t, st, b)
	if n := e.Count(`select count(*) from admin_push_tokens where user_id = $1`, a2); n != 0 {
		t.Fatalf("tokens after disable: %d", n)
	}
}

func TestStuckThresholds_OneSourceFromService(t *testing.T) {
	x := newEngineEnv(t, nil)
	_, tok := x.e.Admin("9876500009", "admin")
	x.order(7, "placed", 3*time.Minute)
	// defaults (15m): not stuck anywhere
	_, b := acctDo(x.e, tok, "GET", "/orders?stuck=true", nil)
	if n := len(b["items"].([]any)); n != 0 {
		t.Fatalf("stuck at defaults: %v", b)
	}
	x.e.Svc.Stuck = service.StuckThresholds{Placed: time.Minute, Ready: time.Minute, Arrived: time.Minute}
	_, b = acctDo(x.e, tok, "GET", "/orders?stuck=true", nil)
	if n := len(b["items"].([]any)); n != 1 {
		t.Fatalf("orders list: %v", b)
	}
	_, b = acctDo(x.e, tok, "GET", "/analytics/attention", nil)
	st := b["stuck_orders"].([]any)
	if len(st) != 1 || st[0].(map[string]any)["status"] != "placed" || st[0].(map[string]any)["kind"] != "placed" {
		t.Fatalf("attention: %v", b)
	}
	x.tick(t)
	if x.f.sendCount() != 1 {
		t.Fatalf("alert sends %d", x.f.sendCount())
	}
}

func TestAttention_StuckOrderIncludesCurrentStatus(t *testing.T) {
	a := newAn(t)
	c, _ := a.e.User("9876500010")
	o := a.order(c, "packing", "1.00", "now() - interval '40 minutes'", "")
	a.delivery(o, "arrived", "arrived_at = now() - interval '30 minutes'")
	var at struct {
		Stuck []struct{ Kind, Status string } `json:"stuck_orders"`
	}
	a.raw("attention", &at)
	if len(at.Stuck) != 1 || at.Stuck[0].Kind != "arrived" || at.Stuck[0].Status != "packing" {
		t.Fatalf("%+v", at.Stuck)
	}
}

func TestActivity_TxidAndAppFilter(t *testing.T) {
	e := testkit.New(t)
	_, tok := e.Admin("9876500001", "admin")
	uid, _ := e.User("9876500020")
	acctDo(e, tok, "POST", "/accounts/"+uid+"/disable", map[string]any{"reason": "x"}) // app admin
	staff(e, "9111111111", "correct horse battery")
	e.DoApp("POST", "/v1/auth/login", "", "merchant", map[string]any{"phone": "9111111111", "password": "correct horse battery"})

	_, l := acctDo(e, tok, "GET", "/activity?app=merchant,cli&actor_role=system,customer", nil)
	items := l["items"].([]any)
	if len(items) == 0 {
		t.Fatal("no items")
	}
	for _, it := range items {
		m := it.(map[string]any)
		if m["app"] != "merchant" {
			t.Fatalf("app filter leaked: %v", m)
		}
		if s, ok := m["txid"].(string); !ok || s == "" || s == "0" {
			t.Fatalf("txid %v", m["txid"])
		}
	}
	_, l = acctDo(e, tok, "GET", "/activity?app=admin&actor_role=admin,platform_owner", nil)
	if len(l["items"].([]any)) == 0 {
		t.Fatal("admin filter empty")
	}
	id := int64(l["items"].([]any)[0].(map[string]any)["id"].(float64))
	_, d := acctDoRaw(e, tok, "/activity/"+itoa(id))
	if s, ok := d["txid"].(string); !ok || s == "" {
		t.Fatalf("detail txid %v", d["txid"])
	}
}

func TestAnalyticsRiders_OverallAlongsideList(t *testing.T) {
	a := newAn(t)
	c, _ := a.e.User("9876500010")
	o1 := a.order(c, "ready", "1.00", "now()", "")
	a.delivery(o1, "delivered", "picked_up_at = now() - interval '10 minutes', delivered_at = now() - interval '5 minutes'")
	r2, _, _ := a.e.Rider("9876500030")
	o2 := a.order(c, "ready", "1.00", "now()", "")
	a.e.Exec(`insert into deliveries (order_id, rider_id, status, failed_at, failure_reason) values ($1, $2, 'failed', now(), 'refused')`, o2, r2)
	var out struct {
		Items   []map[string]any `json:"items"`
		Overall struct {
			Delivered     int      `json:"delivered"`
			Failed        int      `json:"failed"`
			FailureRate   float64  `json:"failure_rate"`
			AvgDeliverSec *float64 `json:"avg_deliver_sec"`
		} `json:"overall"`
	}
	a.raw("riders?period=today", &out)
	o := out.Overall
	if len(out.Items) != 2 || o.Delivered != 1 || o.Failed != 1 || o.FailureRate != 0.5 || o.AvgDeliverSec == nil || *o.AvgDeliverSec < 299 || *o.AvgDeliverSec > 301 {
		t.Fatalf("%+v", out)
	}
}

func TestAdminDeletes_AcceptOptionalReasonBody(t *testing.T) {
	e := testkit.New(t)
	_, own := e.Admin("9000000003", "owner")
	m := e.Merchant("Shop")
	uid, _ := e.Member(m, "9876500001", "staff")
	st, b := acctDo(e, own, "DELETE", "/accounts/"+uid+"/membership/"+m, map[string]any{"reason": "moved shops"})
	acctWantOK(t, st, b)
	if _, r, _, _ := acctEvent(t, e, "membership.removed"); r != "moved shops" {
		t.Fatalf("membership reason %q", r)
	}
	a1, _ := e.Admin("9000000004", "admin")
	st, b = acctDo(e, own, "DELETE", "/admins/"+a1, nil) // body is optional
	acctWantOK(t, st, b)
	if _, r, _, _ := acctEvent(t, e, "admin.removed"); r != "" {
		t.Fatalf("reason %q", r)
	}
	a2, _ := e.Admin("9000000005", "admin")
	st, b = acctDo(e, own, "DELETE", "/admins/"+a2, map[string]any{"reason": "left"})
	acctWantOK(t, st, b)
	if _, r, _, _ := acctEvent(t, e, "admin.removed"); r != "left" {
		t.Fatalf("admin reason %q", r)
	}
}

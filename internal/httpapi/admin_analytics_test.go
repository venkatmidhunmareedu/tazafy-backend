package httpapi_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/service"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/testkit"
)

type anEnv struct {
	t        *testing.T
	e        *testkit.Env
	tok      string
	m, rider string
	n        int
}

func newAn(t *testing.T) *anEnv {
	e := testkit.New(t)
	_, tok := e.Admin("9876500001", "admin")
	a := &anEnv{t: t, e: e, tok: tok, m: e.Merchant("Shop")}
	a.rider, _, _ = e.Rider("9876500002")
	return a
}

// order inserts an order for customer cust with extra column assignments (SQL fragment of "col = expr").
func (a *anEnv) order(cust, status, total string, createdAt string, set string) string {
	a.n++
	var id string
	a.e.Scan(&id, fmt.Sprintf(`insert into orders (merchant_id, order_number, customer_id, customer_name, customer_phone, address, status, total_amount, created_at, idempotency_key)
		values ($1, $2, $3, 'C', '9000000000', 'addr', $4, $5::text::numeric, %s, gen_random_uuid()) returning id`, createdAt), a.m, a.n, cust, status, total)
	if set != "" {
		a.e.Exec(`update orders set `+set+` where id = $1`, id)
	}
	return id
}

func (a *anEnv) delivery(order, status string, set string) {
	a.e.Exec(`insert into deliveries (order_id, rider_id, status) values ($1, $2, $3)`, order, a.rider, status)
	if set != "" {
		a.e.Exec(`update deliveries set `+set+` where order_id = $1`, order)
	}
}

func (a *anEnv) get(path string) map[string]any {
	a.t.Helper()
	st, b := a.e.Do("GET", "/v1/admin/analytics/"+path, a.tok, nil)
	if st != 200 {
		a.t.Fatalf("%s: %d %v", path, st, b)
	}
	return b
}

func (a *anEnv) raw(path string, v any) {
	a.t.Helper()
	st, s := a.e.DoRaw("GET", "/v1/admin/analytics/"+path, a.tok, nil)
	if st != 200 || json.Unmarshal([]byte(s), v) != nil {
		a.t.Fatalf("%s: %d %s", path, st, s)
	}
}

func cur(b map[string]any, k string) any  { return b[k].(map[string]any)["current"] }
func prev(b map[string]any, k string) any { return b[k].(map[string]any)["previous"] }

// istAt is a SQL timestamp literal for hh:mm IST on the IST day offset by dayOff from today.
func istAt(dayOff int, h, m int) string {
	n := time.Now().In(service.IST)
	d := time.Date(n.Year(), n.Month(), n.Day()+dayOff, h, m, 0, 0, service.IST)
	return fmt.Sprintf("'%s'::timestamptz", d.UTC().Format(time.RFC3339))
}

func TestAnalytics_NonAdmin403(t *testing.T) {
	f := newShop(t)
	for _, p := range []string{"summary", "hourly", "series", "shops", "riders", "attention", "flagged"} {
		for name, tok := range map[string]string{"customer": f.cust, "merchant": f.owner, "rider": f.rtok} {
			if st, _ := f.e.Do("GET", "/v1/admin/analytics/"+p, tok, nil); st != 403 {
				t.Errorf("%s %s: %d", p, name, st)
			}
		}
	}
}

func TestAnalytics_ISTBoundariesAndDeliveredAtSales(t *testing.T) {
	a := newAn(t)
	c, _ := a.e.User("9876500010")
	// 23:50 IST today counts today; 00:10 IST tomorrow does not; 23:50 yesterday is previous.
	o1 := a.order(c, "ready", "100.00", istAt(0, 23, 50), "")
	a.delivery(o1, "delivered", "delivered_at = "+istAt(0, 23, 50))
	o2 := a.order(c, "ready", "40.00", istAt(1, 0, 10), "")
	a.delivery(o2, "delivered", "delivered_at = "+istAt(1, 0, 10))
	o3 := a.order(c, "ready", "7.00", istAt(-1, 23, 50), "")
	a.delivery(o3, "delivered", "delivered_at = "+istAt(-1, 23, 50))
	// Created yesterday but delivered today: the sale belongs to today; the order belongs to yesterday.
	o4 := a.order(c, "ready", "60.00", istAt(-1, 23, 55), "")
	a.delivery(o4, "delivered", "delivered_at = "+istAt(0, 0, 5))

	b := a.get("summary?period=today")
	if cur(b, "sales") != "160.00" || cur(b, "delivered") != 2.0 || cur(b, "avg_order") != "80.00" {
		t.Errorf("today: %v", b)
	}
	if prev(b, "sales") != "7.00" || prev(b, "delivered") != 1.0 {
		t.Errorf("yesterday: %v", b)
	}
	if cur(b, "orders") != 1.0 || prev(b, "orders") != 2.0 {
		t.Errorf("orders today/yesterday: %v %v", cur(b, "orders"), prev(b, "orders"))
	}
	var hours []struct {
		Hour   int
		Orders int
		Sales  string
	}
	a.raw("hourly?period=today", &hours)
	if len(hours) != 24 || hours[23].Orders != 1 || hours[23].Sales != "100.00" || hours[0].Sales != "60.00" || hours[0].Orders != 0 {
		t.Errorf("hourly: %+v", hours)
	}
	if st, _ := a.e.Do("GET", "/v1/admin/analytics/summary?period=year", a.tok, nil); st != 400 {
		t.Errorf("bad period: %d", st)
	}
	if st, _ := a.e.Do("GET", "/v1/admin/analytics/summary?merchant_id=zzz", a.tok, nil); st != 400 {
		t.Errorf("bad merchant: %d", st)
	}
}

func TestAnalytics_FailedCODExcludesCancelled(t *testing.T) {
	a := newAn(t)
	c, _ := a.e.User("9876500010")
	now := istAt(0, 12, 0)
	f1 := a.order(c, "ready", "50.00", now, "")
	a.delivery(f1, "failed", "failure_reason = 'refused', failed_at = "+now)
	f2 := a.order(c, "cancelled", "30.00", now, "")
	a.delivery(f2, "cancelled", "failed_at = "+now)
	ok := a.order(c, "ready", "10.00", now, "")
	a.delivery(ok, "delivered", "delivered_at = "+now)
	b := a.get("summary?period=today")
	if cur(b, "failed_cod") != 1.0 || cur(b, "failed_cod_amount") != "50.00" {
		t.Errorf("failed cod: %v", b)
	}
	var rr struct {
		Items []struct {
			Delivered, Failed int
			FailureRate       float64 `json:"failure_rate"`
		} `json:"items"`
	}
	a.raw("riders?period=today", &rr)
	riders := rr.Items
	if len(riders) != 1 || riders[0].Failed != 1 || riders[0].Delivered != 1 || riders[0].FailureRate != 0.5 {
		t.Errorf("riders: %+v", riders)
	}
	var shops []struct{ Orders, Delivered, Failed int }
	a.raw("shops?period=today", &shops)
	if len(shops) != 1 || shops[0].Failed != 1 || shops[0].Orders != 3 {
		t.Errorf("shops: %+v", shops)
	}
}

func TestAnalytics_FlagRule(t *testing.T) {
	a := newAn(t)
	rec := istAt(0, 9, 0)
	fail := func(cust, reason string) string {
		o := a.order(cust, "ready", "20.00", rec, "")
		a.delivery(o, "failed", fmt.Sprintf("failure_reason = '%s', failed_at = now() - interval '1 day'", reason))
		return o
	}
	two, _ := a.e.User("9876500011") // 2 refused/not_found: flagged
	fail(two, "refused")
	fail(two, "not_found")
	other, _ := a.e.User("9876500012") // refused + other: not flagged
	fail(other, "refused")
	fail(other, "other")
	same, _ := a.e.User("9876500013") // one failed order only: not flagged
	fail(same, "refused")
	cancelled, _ := a.e.User("9876500014") // refused + cancelled: not flagged
	fail(cancelled, "refused")
	oc := a.order(cancelled, "cancelled", "5.00", rec, "")
	a.delivery(oc, "cancelled", "failed_at = now()")
	old, _ := a.e.User("9876500015") // one recent, one 40 days old: not flagged
	fail(old, "refused")
	oo := a.order(old, "ready", "5.00", rec, "")
	a.delivery(oo, "failed", "failure_reason = 'refused', failed_at = now() - interval '40 days'")

	var fl []struct {
		UserID      string `json:"user_id"`
		Phone       string
		FailedCount int `json:"failed_count"`
		Failures    []struct{ Reason string }
	}
	a.raw("flagged", &fl)
	if len(fl) != 1 || fl[0].UserID != two || fl[0].FailedCount != 2 || fl[0].Phone != "98••••0011" || len(fl[0].Failures) != 2 {
		t.Fatalf("flagged: %+v", fl)
	}
	// The review lists every failure with its reason, including 'other', once the customer is flagged.
	fail(two, "other")
	a.raw("flagged", &fl)
	if len(fl) != 1 || fl[0].FailedCount != 2 || len(fl[0].Failures) != 3 {
		t.Fatalf("flagged with other: %+v", fl)
	}
	at := a.get("attention")
	if at["flagged_count"] != 1.0 {
		t.Errorf("attention: %v", at)
	}
	if cur(a.get("summary?period=today"), "failed_cod") == nil || a.get("summary")["flagged_customers"] != 1.0 {
		t.Errorf("summary flagged")
	}
}

func TestAnalytics_StuckThresholds(t *testing.T) {
	a := newAn(t)
	c, _ := a.e.User("9876500010")
	mins := func(n int) string { return fmt.Sprintf("now() - interval '%d minutes'", n) }
	placedStuck := a.order(c, "placed", "1.00", mins(16), "")
	a.order(c, "placed", "1.00", mins(14), "") // not yet
	readyStuck := a.order(c, "ready", "1.00", mins(60), "ready_at = "+mins(21))
	a.order(c, "ready", "1.00", mins(60), "ready_at = "+mins(19)) // not yet
	a.order(c, "ready", "1.00", mins(600), "")                    // old order: null ready_at, excluded
	acc := a.order(c, "ready", "1.00", mins(60), "ready_at = "+mins(30))
	a.delivery(acc, "accepted", "accepted_at = now()") // rider accepted: not stuck
	arr := a.order(c, "ready", "1.00", mins(60), "ready_at = "+mins(30))
	a.delivery(arr, "arrived", "arrived_at = "+mins(21))
	arrOK := a.order(c, "ready", "1.00", mins(60), "ready_at = "+mins(30))
	a.delivery(arrOK, "arrived", "arrived_at = "+mins(5))
	arrNull := a.order(c, "ready", "1.00", mins(60), "ready_at = "+mins(30))
	a.delivery(arrNull, "arrived", "") // null arrived_at: excluded
	// ready_at older than 20 min but delivery is only 'assigned': still stuck.
	asg := a.order(c, "ready", "1.00", mins(60), "ready_at = "+mins(25))
	a.delivery(asg, "assigned", "")

	var at struct {
		Stuck []struct {
			OrderID string `json:"order_id"`
			Kind    string
			Minutes int
		} `json:"stuck_orders"`
	}
	a.raw("attention", &at)
	got := map[string]string{}
	for _, s := range at.Stuck {
		got[s.OrderID] = s.Kind
	}
	want := map[string]string{placedStuck: "placed", readyStuck: "ready", arr: "arrived", asg: "ready"}
	if len(got) != len(want) {
		t.Fatalf("stuck got %v want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("order %s: got %q want %q (all %v)", k, got[k], v, got)
		}
	}
}

func TestAnalytics_LoginBursts(t *testing.T) {
	a := newAn(t)
	ins := func(phone, ago string) {
		a.e.Exec(`insert into activity_log (kind, action, app, meta, at) values ('event', 'auth.login_failed', 'admin', jsonb_build_object('phone', $1::text), now() - $2::interval)`, phone, ago)
	}
	for _, ago := range []string{"1 minute", "2 minutes", "3 minutes", "4 minutes", "5 minutes"} {
		ins("9876543210", ago) // 5 within 10 min: burst
	}
	for _, ago := range []string{"1 minute", "3 minutes", "5 minutes", "7 minutes"} {
		ins("9123456780", ago) // only 4
	}
	for _, ago := range []string{"1 minute", "12 minutes", "24 minutes", "36 minutes", "48 minutes"} {
		ins("9000011111", ago) // 5 total, never 5 in 10 min
	}
	var at struct {
		Bursts []struct {
			Phone    string
			Failures int
		} `json:"login_bursts"`
	}
	a.raw("attention", &at)
	if len(at.Bursts) != 1 || at.Bursts[0].Phone != "98••••3210" || at.Bursts[0].Failures != 5 {
		t.Errorf("bursts: %+v", at.Bursts)
	}
}

func TestAnalytics_SeriesAndNewCustomers(t *testing.T) {
	a := newAn(t)
	c, _ := a.e.User("9876500010")
	o := a.order(c, "ready", "25.00", istAt(0, 10, 0), "")
	a.delivery(o, "delivered", "delivered_at = "+istAt(0, 11, 0)+", picked_up_at = "+istAt(0, 10, 30))
	var ser []struct {
		Date      string
		Orders    int
		Delivered int
		Sales     string
	}
	a.raw("series?period=week", &ser)
	if len(ser) != 7 {
		t.Fatalf("series: %+v", ser)
	}
	today := time.Now().In(service.IST).Format("2006-01-02")
	found := false
	for _, d := range ser {
		if d.Date == today {
			found = d.Orders == 1 && d.Delivered == 1 && d.Sales == "25.00"
		}
	}
	if !found {
		t.Errorf("today bucket missing: %+v", ser)
	}
	b := a.get("summary?period=month")
	if cur(b, "new_customers") != 1.0 {
		t.Errorf("new customers: %v", b)
	}
	var rr struct {
		Items []struct {
			AvgDeliverSec *float64 `json:"avg_deliver_sec"`
		} `json:"items"`
	}
	a.raw("riders?period=today", &rr)
	riders := rr.Items
	if len(riders) != 1 || riders[0].AvgDeliverSec == nil || *riders[0].AvgDeliverSec != 1800 {
		t.Errorf("riders avg: %+v", riders)
	}
}

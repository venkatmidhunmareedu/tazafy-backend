package httpapi_test

import (
	"fmt"
	"strings"
	"testing"
)

func TestQA01_PendingExcludesEndedDeliveries(t *testing.T) {
	a := newAn(t)
	c, _ := a.e.User("9876500010")
	now := istAt(0, 12, 0)
	a.order(c, "placed", "10.00", now, "")
	a.order(c, "cancelled", "10.00", now, "")
	d := a.order(c, "ready", "10.00", now, "")
	a.delivery(d, "delivered", "delivered_at = "+now)
	f := a.order(c, "ready", "10.00", now, "")
	a.delivery(f, "failed", "failure_reason = 'refused', failed_at = "+now)
	o := a.order(c, "ready", "10.00", now, "")
	a.delivery(o, "picked_up", "")
	a.order(c, "ready", "10.00", now, "") // ready, no delivery yet
	if got := a.get("summary?period=today")["pending_orders"]; got != 3.0 {
		t.Fatalf("pending_orders = %v, want 3 (placed, out for delivery, ready without a delivery)", got)
	}
}

func TestQA02_OrderNumberSearch(t *testing.T) {
	a := newAdminShop(t)
	oid := a.order(1)
	var n int
	a.e.Scan(&n, `select order_number from orders where id = $1`, oid)
	for _, q := range []string{fmt.Sprint(n), "#" + fmt.Sprint(n), fmt.Sprintf("TZ-%d", n), fmt.Sprintf("#TZ-%d", n), fmt.Sprintf("tz%d", n),
		fmt.Sprintf("tz-%d", n), fmt.Sprintf("# tz - %d", n), fmt.Sprintf(" Tz %d ", n)} {
		st, b := a.call("GET", "/orders?q="+strings.ReplaceAll(strings.ReplaceAll(q, "#", "%23"), " ", "%20"), nil)
		items, _ := b["items"].([]any)
		if st != 200 || len(items) != 1 {
			t.Errorf("orders q=%q: %d %v", q, st, b)
		}
	}
	// an order number never matches by phone digits, and a different number finds nothing
	if _, b := a.call("GET", fmt.Sprintf("/orders?q=TZ-%d", n+50), nil); len(b["items"].([]any)) != 0 {
		t.Errorf("unexpected match: %v", b)
	}
	// activity search finds the order's events by number
	a.ready(oid)
	a.assign(oid)
	a.call("POST", "/orders/"+oid+"/cancel", map[string]any{"reason": "test"})
	for _, q := range []string{fmt.Sprint(n), fmt.Sprintf("%%23TZ-%d", n), fmt.Sprintf("tz%d", n)} {
		_, b := a.call("GET", "/activity?q="+q, nil)
		items, _ := b["items"].([]any)
		if len(items) == 0 {
			t.Errorf("activity q=%q found nothing", q)
		}
	}
}

func TestQA04_07_EventWording(t *testing.T) {
	a := newAdminShop(t)
	_, user2, _ := a.e.Rider("9000000004")
	var rider2 string
	a.e.Scan(&rider2, `select id from riders where user_id = $1`, user2)
	a.e.Exec(`update users set name = 'Admin Tester' where id = $1`, a.admID)
	a.e.Exec(`update users set name = 'Second Rider' where id = $1`, user2)
	a.e.Exec(`update users set name = 'Test Rider' where id = (select user_id from riders where id = $1)`, a.riderID)

	oid := a.order(1)
	a.ready(oid)
	var num int
	a.e.Scan(&num, `select order_number from orders where id = $1`, oid)
	ref := fmt.Sprintf("#TZ-%d", num)
	summary := func(action string) string {
		var s string
		a.e.Scan(&s, `select summary from activity_log where kind = 'event' and action = $1 order by id desc limit 1`, action)
		return s
	}

	st, b := a.call("POST", "/orders/"+oid+"/assign", map[string]any{"rider_id": a.riderID, "reason": "first"})
	a.code(st, b, 200, "")
	if got, want := summary("delivery.assigned"), "Admin Tester assigned "+ref+" to Test Rider"; got != want {
		t.Errorf("assign: %q want %q", got, want)
	}
	st, b = a.call("POST", "/orders/"+oid+"/assign", map[string]any{"rider_id": rider2, "reason": "second"})
	a.code(st, b, 200, "")
	if got, want := summary("delivery.assigned"), "Admin Tester reassigned "+ref+" from Test Rider to Second Rider"; got != want {
		t.Errorf("reassign: %q want %q", got, want)
	}
	var from, fn, tn string
	a.e.Scan(&from, `select meta ->> 'reassigned_from' from activity_log where action = 'delivery.assigned' order by id desc limit 1`)
	a.e.Scan(&fn, `select meta ->> 'from_name' from activity_log where action = 'delivery.assigned' order by id desc limit 1`)
	a.e.Scan(&tn, `select meta ->> 'to_name' from activity_log where action = 'delivery.assigned' order by id desc limit 1`)
	if from != a.riderID || fn != "Test Rider" || tn != "Second Rider" {
		t.Errorf("reassign meta: %s %s %s", from, fn, tn)
	}
	st, b = a.call("POST", "/orders/"+oid+"/cancel", map[string]any{"reason": "customer asked"})
	a.code(st, b, 200, "")
	if got, want := summary("order.cancelled"), "Admin Tester cancelled "+ref; got != want {
		t.Errorf("cancel: %q want %q", got, want)
	}

	// failed and override, on fresh orders taken to arrived
	oid2 := a.toArrivedOrder()
	var n2 int
	a.e.Scan(&n2, `select order_number from orders where id = $1`, oid2)
	st, b = a.call("POST", "/orders/"+oid2+"/override-delivery", map[string]any{"reason": "no code", "cod_collected": true})
	a.code(st, b, 200, "")
	got := summary("delivery.overridden")
	if !strings.HasPrefix(got, fmt.Sprintf("Admin Tester completed #TZ-%d without the code · ₹", n2)) || !strings.HasSuffix(got, " collected") || strings.Contains(got, ".00") {
		t.Errorf("override: %q", got)
	}
	oid3 := a.toArrivedOrder()
	var n3 int
	a.e.Scan(&n3, `select order_number from orders where id = $1`, oid3)
	st, b = a.call("POST", "/orders/"+oid3+"/fail-delivery", map[string]any{"reason": "refused", "note": "would not pay"})
	a.code(st, b, 200, "")
	if got, want := summary("delivery.failed"), fmt.Sprintf("Admin Tester marked #TZ-%d failed (refused)", n3); got != want {
		t.Errorf("fail: %q want %q", got, want)
	}

	// account events lead with the actor too
	target, _ := a.e.User("9000000050")
	a.e.Exec(`update users set name = 'QA Staff' where id = $1`, target)
	for _, tc := range []struct{ path, action, want string }{
		{"/accounts/" + target + "/password", "account.password_reset", "Admin Tester reset QA Staff's password"},
		{"/accounts/" + target + "/disable", "account.disabled", "Admin Tester disabled QA Staff's account"},
		{"/accounts/" + target + "/enable", "account.enabled", "Admin Tester enabled QA Staff's account"},
	} {
		body := map[string]any{"reason": "because"}
		if strings.HasSuffix(tc.path, "/password") {
			body["password"] = "a-long-password-1"
		}
		st, b := a.call("POST", tc.path, body)
		if st >= 300 {
			t.Fatalf("%s: %d %v", tc.path, st, b)
		}
		if got := summary(tc.action); got != tc.want {
			t.Errorf("%s: %q want %q", tc.action, got, tc.want)
		}
	}

	// entries expose actor_name, actor_role_label and entity_label
	_, feed := a.call("GET", "/activity?action_prefix=account.disabled", nil)
	it := feed["items"].([]any)[0].(map[string]any)
	if it["actor_name"] != "Admin Tester" || it["actor_role_label"] != "admin" || it["entity_label"] != "QA Staff" {
		t.Errorf("entry: %v", it)
	}
	_, feed = a.call("GET", "/activity?action_prefix=order.cancelled", nil)
	id := fmt.Sprint(feed["items"].([]any)[0].(map[string]any)["id"])
	_, det := a.call("GET", "/activity/"+strings.TrimSuffix(id, ".0"), nil)
	if det["entity_label"] != ref || det["actor_role_label"] != "admin" {
		t.Errorf("detail: %v", det)
	}
	if at, _ := det["at"].(string); !strings.Contains(at, "+") && !strings.HasSuffix(at, "Z") {
		t.Errorf("at not RFC3339 with offset: %q", at)
	}
}

// toArrivedOrder places a fresh order (the fixture customer must have no other open order) and takes it to arrived.
func (a *adminFx) toArrivedOrder() string {
	a.e.Exec(`update orders set status = 'cancelled' where status = 'placed'`)
	oid := a.order(1)
	a.toArrived(oid)
	return oid
}

func TestQA05_06_ChangeRows(t *testing.T) {
	a := newAn(t)
	c, _ := a.e.User("9876500010")
	oid := a.order(c, "placed", "10.00", istAt(0, 12, 0), "")
	var num int
	a.e.Scan(&num, `select order_number from orders where id = $1`, oid)
	a.e.Exec(`update orders set status = 'accepted', cancel_reason = null where id = $1`, oid)

	_, b := a.e.Do("GET", "/v1/admin/activity?entity_type=order&entity_id="+oid, a.tok, nil)
	var upd map[string]any
	for _, x := range b["items"].([]any) {
		m := x.(map[string]any)
		if m["action"] == "orders.update" {
			upd = m
		}
		if m["action"] == "orders.insert" {
			if want := fmt.Sprintf("Direct database change · Order #TZ-%d", num); m["summary"] != want {
				t.Errorf("insert summary %q want %q", m["summary"], want)
			}
		}
	}
	if upd == nil {
		t.Fatalf("no update row: %v", b)
	}
	if want := fmt.Sprintf("Direct database change · Order #TZ-%d", num); upd["summary"] != want || upd["entity_label"] != fmt.Sprintf("#TZ-%d", num) {
		t.Errorf("update: %v", upd)
	}
	ch := upd["changes"].([]any)
	if len(ch) != 1 || ch[0].(map[string]any)["field"] != "status" || ch[0].(map[string]any)["label"] != "Status" ||
		ch[0].(map[string]any)["before"] != "placed" || ch[0].(map[string]any)["after"] != "accepted" {
		t.Errorf("changes: %v", ch)
	}
	// the detail agrees with the feed
	_, det := a.e.Do("GET", fmt.Sprintf("/v1/admin/activity/%v", int64(upd["id"].(float64))), a.tok, nil)
	if det["summary"] != upd["summary"] {
		t.Errorf("detail summary %v vs feed %v", det["summary"], upd["summary"])
	}
	// changes are dropped for equal values
	if strings.Contains(fmt.Sprint(ch), "cancel_reason") {
		t.Errorf("null->null kept: %v", ch)
	}
}

func TestQA12_SubjectFilter(t *testing.T) {
	a := newAdminShop(t)
	target, _ := a.e.User("9000000050")
	st, b := a.call("POST", "/accounts/"+target+"/disable", map[string]any{"reason": "x"})
	a.code(st, b, 200, "")
	other, _ := a.e.User("9000000051")
	a.call("POST", "/accounts/"+other+"/disable", map[string]any{"reason": "y"})
	_, b = a.call("GET", "/activity?subject_id="+target, nil)
	items := b["items"].([]any)
	if len(items) == 0 {
		t.Fatal("nothing about the person")
	}
	for _, x := range items {
		if x.(map[string]any)["entity_id"] != target && x.(map[string]any)["actor_id"] != target {
			t.Errorf("unrelated row: %v", x)
		}
	}
	// by the person: the admin did both
	_, b = a.call("GET", "/activity?subject_id="+a.admID+"&kind=event", nil)
	if n := len(b["items"].([]any)); n < 2 {
		t.Errorf("by-actor rows: %d", n)
	}
	// actor_id stays "by" only
	_, b = a.call("GET", "/activity?actor_id="+target, nil)
	if n := len(b["items"].([]any)); n != 0 {
		t.Errorf("actor_id returned rows about, not by: %d", n)
	}
}

func TestQA13_DisabledDetailAndQA11_CreateOut(t *testing.T) {
	a := newAdminShop(t)
	a.e.Exec(`update users set name = 'Admin Tester' where id = $1`, a.admID)
	target, _ := a.e.User("9000000050")
	_, b := a.call("GET", "/accounts/"+target, nil)
	if b["disabled"] != nil {
		t.Fatalf("enabled account has disabled: %v", b["disabled"])
	}
	st, b := a.call("POST", "/accounts/"+target+"/disable", map[string]any{"reason": "fraud"})
	a.code(st, b, 200, "")
	_, b = a.call("GET", "/accounts/"+target, nil)
	d, _ := b["disabled"].(map[string]any)
	by, _ := d["by"].(map[string]any)
	if d == nil || d["reason"] != "fraud" || by["name"] != "Admin Tester" || by["id"] != a.admID || d["at"] == nil {
		t.Fatalf("disabled: %v", b["disabled"])
	}
	// a rider whose access was removed is not a disabled account
	_, ruser, _ := a.e.Rider("9000000060")
	st, b = a.call("POST", "/accounts/"+ruser+"/rider-access", map[string]any{"enabled": false, "reason": "late"})
	if st >= 300 {
		t.Fatalf("rider access: %d %v", st, b)
	}
	_, b = a.call("GET", "/accounts/"+ruser, nil)
	rd := b["rider"].(map[string]any)
	if b["disabled"] != nil || rd["access"] != "removed" || rd["disabled_at"] == nil {
		t.Fatalf("access removed: %v", b)
	}

	// QA-11: existing phone keeps the stored name
	a.e.Exec(`update users set name = 'QA Staff' where id = $1`, target)
	a.e.Exec(`insert into auth_identities (user_id, provider, subject, secret_hash) values ($1, 'password', '9000000050', 'x')`, target)
	st, b = a.call("POST", "/accounts", map[string]any{"type": "staff", "name": "QA Staff One", "phone": "9000000050", "password": "a-long-password-1", "merchant_id": a.m, "role": "staff"})
	if st >= 300 {
		t.Fatalf("create: %d %v", st, b)
	}
	if b["user_id"] != target || b["name"] != "QA Staff" || b["existing"] != true || b["password_kept"] != true {
		t.Errorf("create out: %v", b)
	}
	st, b = a.call("POST", "/accounts", map[string]any{"type": "staff", "name": " Fresh One ", "phone": "9000000070", "password": "a-long-password-1", "merchant_id": a.m, "role": "staff"})
	if st >= 300 || b["name"] != "Fresh One" || b["existing"] != false || b["password_kept"] != false {
		t.Errorf("create new: %d %v", st, b)
	}
}

func TestQA28_BestSellersSkipZeroSales(t *testing.T) {
	a := newAdminShop(t)
	idle := a.e.Product(a.m, "Idle", "10.00", 5, true)
	oid := a.order(1)
	_ = oid
	for _, w := range []string{"", "&window=today"} {
		_, raw := a.e.DoRaw("GET", "/v1/admin/products?filter=best"+w, a.adm, nil)
		if strings.Contains(raw, idle) || !strings.Contains(raw, a.p) {
			t.Errorf("best%s: %s", w, raw)
		}
	}
	if st, _ := a.call("GET", "/products?filter=best&window=year", nil); st != 422 {
		t.Errorf("bad window: %d", st)
	}
}

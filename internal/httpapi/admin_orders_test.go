package httpapi_test

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/realtime"
)

type adminFx struct {
	*fx
	adm, admID string
}

func newAdminShop(t *testing.T) *adminFx {
	f := newShop(t)
	id, tok := f.e.Admin("9000000099", "admin")
	return &adminFx{fx: f, adm: tok, admID: id}
}

func (a *adminFx) call(method, path string, body any) (int, map[string]any) {
	a.t.Helper()
	return a.e.DoApp(method, "/v1/admin"+path, a.adm, "admin", body)
}

func (a *adminFx) code(st int, b map[string]any, want int, code string) {
	a.t.Helper()
	if st != want || (code != "" && str(b, "error", "code") != code) {
		a.t.Fatalf("got %d %v, want %d %s", st, b, want, code)
	}
}

// event returns the meta and actor of the single named event for an entity.
func (a *adminFx) event(action, entityID string) (meta map[string]any, role string) {
	a.t.Helper()
	if n := a.e.Count(`select count(*) from activity_log where kind = 'event' and action = $1 and entity_id = $2`, action, entityID); n != 1 {
		a.t.Fatalf("%s events for %s: %d", action, entityID, n)
	}
	var raw []byte
	a.e.Scan(&raw, `select meta from activity_log where kind = 'event' and action = $1 and entity_id = $2`, action, entityID)
	a.e.Scan(&role, `select actor_role from activity_log where kind = 'event' and action = $1 and entity_id = $2`, action, entityID)
	if err := json.Unmarshal(raw, &meta); err != nil {
		a.t.Fatal(err)
	}
	return
}

func (a *adminFx) delivery(oid string) (id, status, rider string) {
	a.e.Scan(&id, `select id from deliveries where order_id = $1`, oid)
	a.e.Scan(&status, `select status from deliveries where id = $1`, id)
	a.e.Scan(&rider, `select rider_id from deliveries where id = $1`, id)
	return
}

func TestAdminOrders_NonAdminGets403(t *testing.T) {
	f := newShop(t)
	oid := f.order(1)
	for name, tok := range map[string]string{"customer": f.cust, "merchant": f.owner, "rider": f.rtok} {
		for _, rt := range [][2]string{{"GET", "/orders"}, {"GET", "/orders/" + oid}, {"POST", "/orders/" + oid + "/assign"},
			{"POST", "/orders/" + oid + "/fail-delivery"}, {"POST", "/orders/" + oid + "/override-delivery"}, {"POST", "/orders/" + oid + "/cancel"},
			{"GET", "/riders"}, {"GET", "/products"}} {
			if st, b := f.e.Do(rt[0], "/v1/admin"+rt[1], tok, map[string]any{}); st != 403 || str(b, "error", "code") != "not_admin" {
				t.Errorf("%s %s %s: %d %v", name, rt[0], rt[1], st, b)
			}
		}
	}
	if f.e.Count(`select count(*) from deliveries where order_id = $1`, oid) != 0 || f.e.Count(`select count(*) from activity_log where kind = 'event' and action like 'delivery.%'`) != 0 {
		t.Fatal("order touched")
	}
}

func TestAdminAssign_ReassignFromAssignedAcceptedDeclined_OneRow_BothRidersNotified(t *testing.T) {
	a := newAdminShop(t)
	a.e.StartHub()
	sub := a.e.Hub.Subscribe(func(realtime.Event) bool { return true })
	defer sub.Close()
	rider2, user2, _ := a.e.Rider("9000000004")
	oid := a.order(1)
	a.ready(oid)
	did := a.assign(oid)

	// Reason is required.
	st, b := a.call("POST", "/orders/"+oid+"/assign", map[string]any{"rider_id": rider2})
	a.code(st, b, 422, "reason_required")

	for _, from := range []string{"assigned", "accepted", "declined"} {
		a.e.Exec(`update deliveries set rider_id = $2, status = $3, accepted_at = case when $3 = 'accepted' then now() end,
			declined_at = case when $3 = 'declined' then now() end where id = $1`, did, a.riderID, from)
		for len(sub.C) > 0 {
			<-sub.C
		}
		st, b = a.call("POST", "/orders/"+oid+"/assign", map[string]any{"rider_id": rider2, "reason": "rider unreachable"})
		a.code(st, b, 200, "")
		if n := a.e.Count(`select count(*) from deliveries where order_id = $1`, oid); n != 1 {
			t.Fatalf("%s: %d delivery rows", from, n)
		}
		id, status, rider := a.delivery(oid)
		if id != did || status != "assigned" || rider != rider2 {
			t.Fatalf("%s: %s %s %s", from, id, status, rider)
		}
		if n := a.e.Count(`select count(*) from deliveries where id = $1 and accepted_at is null and declined_at is null`, did); n != 1 {
			t.Fatalf("%s: accepted/declined not reset", from)
		}
		seen := map[string]bool{}
		timeout := time.After(3 * time.Second)
		for !(seen[user2] && seen[a.riderUser]) {
			select {
			case e := <-sub.C:
				seen[e.RiderUserID] = true
			case <-timeout:
				t.Fatalf("%s: riders notified: %v", from, seen)
			}
		}
		a.e.Exec(`update deliveries set rider_id = $2 where id = $1`, did, rider2)
		a.e.Exec(`update deliveries set rider_id = $2 where id = $1`, did, a.riderID) // back to rider 1 for the next round
	}
	// One event per call, with reason and reassigned_from.
	if n := a.e.Count(`select count(*) from activity_log where action = 'delivery.assigned' and meta ->> 'reassigned_from' = $1 and meta ->> 'reason' = 'rider unreachable' and actor_role = 'admin' and app = 'admin'`, a.riderID); n != 3 {
		t.Fatalf("delivery.assigned events: %d", n)
	}
}

func TestAdminAssign_NoDeliveryYet_RefusedForPackingAndPickedUp(t *testing.T) {
	a := newAdminShop(t)
	rider2, _, _ := a.e.Rider("9000000004")
	oid := a.order(1)
	a.act(oid, "accept", map[string]any{})
	a.act(oid, "status", map[string]any{"status": "packing"})
	st, b := a.call("POST", "/orders/"+oid+"/assign", map[string]any{"rider_id": rider2, "reason": "x y z"})
	a.code(st, b, 409, "invalid_transition")
	a.act(oid, "status", map[string]any{"status": "ready"})
	st, b = a.call("POST", "/orders/"+oid+"/assign", map[string]any{"rider_id": rider2, "reason": "shop is slow"})
	a.code(st, b, 200, "")
	if _, status, rider := a.delivery(oid); status != "assigned" || rider != rider2 {
		t.Fatalf("fresh assign: %s %s", status, rider)
	}
	meta, _ := a.event("delivery.assigned", func() string { id, _, _ := a.delivery(oid); return id }())
	if meta["reassigned_from"] != nil || meta["by_admin"] != true {
		t.Fatalf("meta %v", meta)
	}

	// picked up: refused, and the delivery stays with the rider.
	oid2 := a.order(1)
	did2 := a.toArrived(oid2)
	for _, state := range []string{"arrived", "picked_up"} {
		a.e.Exec(`update deliveries set status = $2 where id = $1`, did2, state)
		st, b = a.call("POST", "/orders/"+oid2+"/assign", map[string]any{"rider_id": rider2, "reason": "x y z"})
		a.code(st, b, 409, "invalid_transition")
	}
	if _, _, rider := a.delivery(oid2); rider != a.riderID {
		t.Fatal("picked-up delivery moved")
	}
	st, b = a.call("POST", "/orders/"+oid+"/assign", map[string]any{"rider_id": "not-a-uuid", "reason": "x y z"})
	a.code(st, b, 404, "not_found")
	a.e.Exec(`update riders set disabled_at = now() where id = $1`, rider2)
	a.e.Exec(`update deliveries set status = 'declined' where order_id = $1`, oid)
	st, b = a.call("POST", "/orders/"+oid+"/assign", map[string]any{"rider_id": rider2, "reason": "x y z"})
	a.code(st, b, 404, "not_found")
}

func TestAdminFailDelivery_StrikesOnlyRefusedAndNotFound_StockLikeRiderPath(t *testing.T) {
	for _, tc := range []struct {
		reason string
		strike int
	}{{"refused", 1}, {"not_found", 1}, {"other", 0}} {
		a := newAdminShop(t)
		setTrust(a.e, a.m, a.custID, "trusted")
		oid := a.order(2)
		did := a.toArrived(oid)
		before := a.stock()
		st, b := a.call("POST", "/orders/"+oid+"/fail-delivery", map[string]any{"reason": tc.reason})
		a.code(st, b, 422, "reason_required")
		st, b = a.call("POST", "/orders/"+oid+"/fail-delivery", map[string]any{"reason": "weird", "note": "customer rang"})
		a.code(st, b, 422, "validation_failed")
		st, b = a.call("POST", "/orders/"+oid+"/fail-delivery", map[string]any{"reason": tc.reason, "note": "customer rang"})
		a.code(st, b, 200, "")
		// Same as the rider path (TestRiderFailed_...): the order is cancelled through cancelLocked, which restores stock.
		if a.dstatus(did) != "failed" || a.stock() != before+2 {
			t.Fatalf("%s: delivery %s stock %d->%d", tc.reason, a.dstatus(did), before, a.stock())
		}
		if got := a.e.Count(`select strikes from merchant_customers where merchant_id = $1 and user_id = $2`, a.m, a.custID); got != tc.strike {
			t.Fatalf("%s: strikes %d", tc.reason, got)
		}
		if a.e.Count(`select count(*) from deliveries where id = $1 and failed_at is not null and failure_reason like $2`, did, tc.reason+": customer rang%") != 1 {
			t.Fatalf("%s: failure fields", tc.reason)
		}
		meta, role := a.event("delivery.failed", did)
		if meta["by_admin"] != true || meta["reason"] != "customer rang" || meta["failure_reason"] != tc.reason || role != "admin" {
			t.Fatalf("%s: meta %v %s", tc.reason, meta, role)
		}
		st, b = a.call("POST", "/orders/"+oid+"/fail-delivery", map[string]any{"reason": tc.reason, "note": "again"})
		a.code(st, b, 409, "invalid_transition")
	}
}

func TestAdminFailDelivery_RefusedWhenNotPickedUp(t *testing.T) {
	a := newAdminShop(t)
	oid := a.order(1)
	a.ready(oid)
	a.assign(oid)
	st, b := a.call("POST", "/orders/"+oid+"/fail-delivery", map[string]any{"reason": "other", "note": "no"})
	a.code(st, b, 409, "invalid_transition")
}

func TestAdminOverrideDelivery(t *testing.T) {
	a := newAdminShop(t)
	oid := a.order(1)
	did := a.toArrived(oid)
	st, b := a.call("POST", "/orders/"+oid+"/override-delivery", map[string]any{"cod_collected": true})
	a.code(st, b, 422, "reason_required")
	st, b = a.call("POST", "/orders/"+oid+"/override-delivery", map[string]any{"reason": "customer lost phone"})
	a.code(st, b, 422, "validation_failed")
	st, b = a.call("POST", "/orders/"+oid+"/override-delivery", map[string]any{"reason": "customer lost phone", "cod_collected": true})
	a.code(st, b, 200, "")
	if a.dstatus(did) != "delivered" || a.e.Count(`select count(*) from deliveries where id = $1 and overridden_by = $2 and cod_collected_at is not null`, did, a.admID) != 1 {
		t.Fatal("not overridden by admin")
	}
	if meta, _ := a.event("delivery.overridden", did); meta["reason"] != "customer lost phone" || meta["cod_collected"] != true {
		t.Fatalf("meta %v", meta)
	}
	// only 'arrived' deliveries
	oid2 := a.order(1)
	did2 := a.toArrived(oid2)
	a.e.Exec(`update deliveries set status = 'picked_up' where id = $1`, did2)
	st, b = a.call("POST", "/orders/"+oid2+"/override-delivery", map[string]any{"reason": "customer lost phone", "cod_collected": true})
	a.code(st, b, 409, "invalid_transition")
}

func TestAdminCancel_WithAcceptedDelivery_RestoresStock_NotifiesRider(t *testing.T) {
	a := newAdminShop(t)
	a.e.StartHub()
	sub := a.e.Hub.Subscribe(func(realtime.Event) bool { return true })
	defer sub.Close()
	oid := a.order(3)
	a.ready(oid)
	did := a.assign(oid)
	if st, b := a.rid("POST", "/deliveries/"+did+"/accept", nil); st != 200 {
		t.Fatal(st, b)
	}
	if a.stock() != 7 {
		t.Fatalf("stock %d", a.stock())
	}
	st, b := a.call("POST", "/orders/"+oid+"/cancel", map[string]any{"reason": "  "})
	a.code(st, b, 422, "reason_required")
	for len(sub.C) > 0 {
		<-sub.C
	}
	st, b = a.call("POST", "/orders/"+oid+"/cancel", map[string]any{"reason": "shop closed early"})
	a.code(st, b, 200, "")
	if a.dstatus(did) != "cancelled" || a.stock() != 10 {
		t.Fatalf("delivery %s stock %d", a.dstatus(did), a.stock())
	}
	if n := a.e.Count(`select count(*) from orders where id = $1 and status = 'cancelled' and cancel_reason = 'admin: shop closed early' and cancelled_at is not null`, oid); n != 1 {
		t.Fatal("order not cancelled with reason")
	}
	notified := false
	for end := time.After(3 * time.Second); !notified; {
		select {
		case e := <-sub.C:
			notified = e.RiderUserID == a.riderUser
		case <-end:
			t.Fatal("rider not notified")
		}
	}
	if meta, role := a.event("order.cancelled", oid); meta["reason"] != "shop closed early" || role != "admin" {
		t.Fatalf("meta %v %s", meta, role)
	}
	st, b = a.call("POST", "/orders/"+oid+"/cancel", map[string]any{"reason": "again"})
	a.code(st, b, 409, "invalid_transition")
}

func TestAdminCancel_RefusedAfterPickup(t *testing.T) {
	a := newAdminShop(t)
	oid := a.order(1)
	a.toArrived(oid)
	st, b := a.call("POST", "/orders/"+oid+"/cancel", map[string]any{"reason": "oops"})
	a.code(st, b, 409, "invalid_transition")
	// the shop's own path still refuses an accepted delivery
	oid2 := a.order(1)
	a.ready(oid2)
	did := a.assign(oid2)
	a.rid("POST", "/deliveries/"+did+"/accept", nil)
	if st, _ := a.mer("POST", "/orders/"+oid2+"/reject", map[string]any{"reason": "nope"}); st != 409 {
		t.Fatalf("merchant reject of accepted delivery: %d", st)
	}
}

func TestAdminReassign_RacingRiderPickup_OnlyOneWins(t *testing.T) {
	// Sequential: pickup first, then reassign is refused.
	a := newAdminShop(t)
	rider2, _, _ := a.e.Rider("9000000004")
	oid := a.order(1)
	a.ready(oid)
	did := a.assign(oid)
	a.rid("POST", "/deliveries/"+did+"/accept", nil)
	if st, b := a.rid("POST", "/deliveries/"+did+"/picked-up", nil); st != 200 {
		t.Fatal(st, b)
	}
	st, b := a.call("POST", "/orders/"+oid+"/assign", map[string]any{"rider_id": rider2, "reason": "late"})
	a.code(st, b, 409, "invalid_transition")

	// Concurrent: exactly one succeeds and the delivery ends consistent.
	for i := 0; i < 5; i++ {
		oid := a.orderBy(a.cust, a.p, 1)
		a.ready(oid)
		did := a.assign(oid)
		a.rid("POST", "/deliveries/"+did+"/accept", nil)
		var wg sync.WaitGroup
		var rst, ast int
		var ab map[string]any
		wg.Add(2)
		go func() { defer wg.Done(); rst, _ = a.rid("POST", "/deliveries/"+did+"/picked-up", nil) }()
		go func() {
			defer wg.Done()
			ast, ab = a.call("POST", "/orders/"+oid+"/assign", map[string]any{"rider_id": rider2, "reason": "race"})
		}()
		wg.Wait()
		_, status, rider := a.delivery(oid)
		switch {
		case rst == 200 && ast == 409 && str(ab, "error", "code") == "invalid_transition" && status == "picked_up" && rider == a.riderID:
		case ast == 200 && rst != 200 && status == "assigned" && rider == rider2:
		default:
			t.Fatalf("round %d: rider %d admin %d %v, delivery %s %s", i, rst, ast, ab, status, rider)
		}
		a.e.Exec(`update orders set status = 'cancelled' where id = $1`, oid) // free the customer for the next order
	}
}

func TestAdminOrders_ListFiltersStateAndDetailTimeline(t *testing.T) {
	a := newAdminShop(t)
	other := a.e.Merchant("Other")
	otherP := a.e.Product(other, "Dal", "50.00", 5, true)
	_, otherCust := a.e.User("9000000077")
	oNew := a.order(1)
	ob := orderBody("11111111-1111-1111-1111-111111111111", line{otherP, 1})
	ob["merchant_id"] = other
	st, b := a.e.Do("POST", "/v1/orders", otherCust, ob)
	if st != 201 {
		t.Fatal(st, b)
	}
	oOther := b["order_id"].(string)
	_, c2 := a.e.User("9000000078")
	oOut := a.orderBy(c2, a.p, 1)
	a.ready(oOut)
	a.assign(oOut)

	list := func(q string) map[string]any {
		st, b := a.call("GET", "/orders"+q, nil)
		a.code(st, b, 200, "")
		return b
	}
	ids := func(b map[string]any) map[string]map[string]any {
		m := map[string]map[string]any{}
		for _, it := range b["items"].([]any) {
			r := it.(map[string]any)
			m[r["order_id"].(string)] = r
		}
		return m
	}
	if all := ids(list("")); len(all) != 3 {
		t.Fatalf("all: %v", all)
	}
	if r := ids(list("?status=new")); len(r) != 2 || r[oNew] == nil || r[oOther] == nil {
		t.Fatalf("new: %v", r)
	}
	r := ids(list("?status=out"))
	if len(r) != 1 || r[oOut]["state"] != "assigned" || r[oOut]["payment"] != "COD" || r[oOut]["customer_phone"] != "90••••0078" || r[oOut]["time_unknown"] != false {
		t.Fatalf("out: %v", r)
	}
	if r := ids(list("?merchant_id=" + other)); len(r) != 1 || r[oOther]["shop"] != "Other" {
		t.Fatalf("merchant: %v", r)
	}
	if r := ids(list("?q=Test")); len(r) != 3 {
		t.Fatalf("q name: %v", r)
	}
	if r := ids(list("?q=9000000078")); len(r) != 1 {
		t.Fatalf("q phone: %v", r)
	}
	if st, b := a.call("GET", "/orders?status=bogus", nil); st != 422 {
		t.Fatalf("bogus status %d %v", st, b)
	}
	if b := list("?limit=2"); len(b["items"].([]any)) != 2 || b["next_cursor"] == "" {
		t.Fatalf("paging: %v", b)
	} else if n := len(list("?limit=2&cursor=" + b["next_cursor"].(string))["items"].([]any)); n != 1 {
		t.Fatalf("page 2: %d", n)
	}

	// Stuck: placed > 15 min, ready > 20 min w/o accepted delivery; null times are left out.
	if r := ids(list("?stuck=true")); len(r) != 0 {
		t.Fatalf("fresh orders stuck: %v", r)
	}
	a.e.Exec(`update orders set created_at = now() - interval '16 minutes' where id = $1`, oNew)
	a.e.Exec(`update orders set ready_at = now() - interval '21 minutes' where id = $1`, oOut)
	if r := ids(list("?stuck=true")); len(r) != 2 || r[oNew]["stuck"] != true {
		t.Fatalf("stuck: %v", r)
	}
	a.e.Exec(`update orders set ready_at = null where id = $1`, oOut)
	a.e.Exec(`update deliveries set assigned_at = assigned_at where order_id = $1`, oOut)
	if r := ids(list("?stuck=true")); len(r) != 1 {
		t.Fatalf("null ready_at counted as stuck: %v", r)
	}
	a.e.Exec(`update deliveries set assigned_at = now() where order_id = $1`, oOut)

	// A null status time reads "time unknown".
	a.e.Exec(`update deliveries set assigned_at = assigned_at where order_id = $1`, oOut)
	a.e.Exec(`update orders set created_at = created_at where id = $1`, oNew)
	a.e.Exec(`alter table orders disable trigger activity_orders`)
	a.e.Exec(`update orders set status = 'packing', packing_at = null where id = $1`, oOther)
	if r := ids(list("?merchant_id=" + other)); r[oOther]["state"] != "packing" || r[oOther]["state_since"] != nil || r[oOther]["time_unknown"] != true {
		t.Fatalf("unknown time: %v", r)
	}
}

func TestAdminOrderDetail_TimelineAndActions(t *testing.T) {
	a := newAdminShop(t)
	oid := a.order(2)
	a.ready(oid)
	a.assign(oid)
	rider2, _, _ := a.e.Rider("9000000004")
	if st, b := a.call("POST", "/orders/"+oid+"/assign", map[string]any{"rider_id": rider2, "reason": "reroute"}); st != 200 {
		t.Fatal(st, b)
	}
	st, b := a.call("GET", "/orders/"+oid, nil)
	a.code(st, b, 200, "")
	if b["customer_phone"] != "9000000002" || b["state"] != "assigned" || len(b["items"].([]any)) != 1 || str(b, "delivery", "status") != "assigned" || str(b, "delivery", "rider", "rider_id") != rider2 {
		t.Fatalf("detail: %v", b)
	}
	acts := b["actions"].(map[string]any)
	if acts["assign"] != true || acts["cancel"] != true || acts["fail_delivery"] != false || acts["override_delivery"] != false {
		t.Fatalf("actions %v", acts)
	}
	var sawEvent, sawAccept bool
	for _, e := range b["timeline"].([]any) {
		t := e.(map[string]any)
		if t["action"] == "delivery.assigned" && t["kind"] == "event" && str(t, "meta", "reason") == "reroute" && t["actor_role"] == "admin" {
			sawEvent = true
		}
		if t["action"] == "orders.update" && t["actor_role"] == "shop_owner" {
			sawAccept = true
		}
	}
	if !sawEvent || !sawAccept {
		t.Fatalf("timeline: %v", b["timeline"])
	}
	if st, b := a.call("GET", "/orders/"+"00000000-0000-0000-0000-000000000000", nil); st != 404 {
		t.Fatalf("missing: %d %v", st, b)
	}
	if st, _ := a.call("GET", "/orders/garbage", nil); st != 404 {
		t.Fatalf("garbage id: %d", st)
	}
}

func TestAdminRidersAndProducts(t *testing.T) {
	a := newAdminShop(t)
	a.e.Exec(`update riders set is_online = true where id = $1`, a.riderID)
	a.e.Rider("9000000004")
	_, raw := a.e.DoRaw("GET", "/v1/admin/riders", a.adm, nil)
	var rs []map[string]any
	if err := json.Unmarshal([]byte(raw), &rs); err != nil || len(rs) != 2 {
		t.Fatalf("riders: %s", raw)
	}
	_, raw = a.e.DoRaw("GET", "/v1/admin/riders?online=true", a.adm, nil)
	if json.Unmarshal([]byte(raw), &rs); len(rs) != 1 || rs[0]["status"] != "online" || rs[0]["phone"] != "90••••0003" {
		t.Fatalf("online riders: %s", raw)
	}
	a.e.Exec(`update products set stock_qty = 3 where id = $1`, a.p)
	out := a.e.Product(a.m, "Salt", "10.00", 0, true)
	for filter, want := range map[string]string{"low": a.p, "out": out} {
		_, raw = a.e.DoRaw("GET", "/v1/admin/products?filter="+filter, a.adm, nil)
		var ps []map[string]any
		if err := json.Unmarshal([]byte(raw), &ps); err != nil || len(ps) != 1 || ps[0]["product_id"] != want {
			t.Fatalf("%s: %s", filter, raw)
		}
	}
	if st, _ := a.call("GET", "/products?filter=bogus", nil); st != 422 {
		t.Fatal("bogus filter accepted")
	}
}

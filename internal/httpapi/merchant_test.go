package httpapi_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestMerchantAccept_WithTrust_NextOrderIsAutoAccepted(t *testing.T) {
	f := newShop(t)
	o1 := f.order(1)
	b := f.act(o1, "accept", map[string]any{"trust_customer": true})
	if b["status"] != "accepted" || str(b, "customer", "trust_level") != "trusted" {
		t.Fatalf("%v", b)
	}
	if _, b := place(f.e, f.cust, line{f.p, 1}); b["status"] != "accepted" {
		t.Fatalf("trusted customer's next order: %v", b)
	}
}

func TestMerchantAccept_WithoutTrust_CustomerStaysUnknown(t *testing.T) {
	f := newShop(t)
	b := f.act(f.order(1), "accept", nil)
	if str(b, "customer", "trust_level") != "unknown" {
		t.Fatalf("%v", b)
	}
	if _, b := place(f.e, f.cust, line{f.p, 1}); b["status"] != "placed" {
		t.Fatalf("%v", b)
	}
}

func TestMerchantAccept_TrustDoesNotUnblockABlockedCustomer(t *testing.T) {
	f := newShop(t)
	oid := f.order(1)
	setTrust(f.e, f.m, f.custID, "blocked") // blocked after ordering
	f.act(oid, "accept", map[string]any{"trust_customer": true})
	if lvl := f.e.Count(`select count(*) from merchant_customers where user_id = $1 and trust_level = 'blocked'`, f.custID); lvl != 1 {
		t.Fatal("blocked customer was trusted")
	}
}

func TestMerchantReject_FromEachAllowedState_RestoresStockExactly(t *testing.T) {
	for _, state := range []string{"placed", "accepted", "packing", "ready"} {
		t.Run(state, func(t *testing.T) {
			f := newShop(t)
			oid := f.order(3)
			if f.stock() != 7 {
				t.Fatal("stock not taken")
			}
			if state != "placed" {
				f.act(oid, "accept", nil)
			}
			if state == "packing" || state == "ready" {
				f.act(oid, "status", map[string]any{"status": "packing"})
			}
			if state == "ready" {
				f.act(oid, "status", map[string]any{"status": "ready"})
			}
			b := f.act(oid, "reject", map[string]any{"reason": "  out of eggs  "})
			if b["status"] != "cancelled" || b["cancel_reason"] != "merchant: out of eggs" {
				t.Fatalf("%v", b)
			}
			if f.stock() != 10 {
				t.Fatalf("stock = %d, want 10", f.stock())
			}
		})
	}
}

func TestMerchantReject_ReasonLengthIsValidated(t *testing.T) {
	f := newShop(t)
	oid := f.order(1)
	for _, r := range []string{"", "ab", strings.Repeat("x", 201)} {
		st, b := f.mer("POST", "/orders/"+oid+"/reject", map[string]any{"reason": r})
		wantErr(t, st, b, 422, "validation_failed")
	}
}

func TestMerchantReject_AssignedDeliveryIsClosedButAcceptedOneBlocksIt(t *testing.T) {
	f := newShop(t)
	oid := f.order(1)
	f.ready(oid)
	did := f.assign(oid)
	f.act(oid, "reject", map[string]any{"reason": "changed mind"}) // only 'assigned': allowed
	if f.dstatus(did) != "cancelled" {
		t.Fatal("assigned delivery should be cancelled")
	}

	o2 := f.order(2) // the first order is cancelled, so the unknown customer may order again
	f.ready(o2)
	d2 := f.assign(o2)
	st, b := f.rid("POST", "/deliveries/"+d2+"/accept", nil)
	f.ok(st, b, 200)
	st, b = f.mer("POST", "/orders/"+o2+"/reject", map[string]any{"reason": "too late now"})
	wantErr(t, st, b, 409, "invalid_transition")
	if f.stock() != 8 { // o1 restored, o2 still taken
		t.Fatalf("stock = %d", f.stock())
	}
}

func TestMerchantInvalidTransitions_Return409(t *testing.T) {
	f := newShop(t)
	oid := f.order(1)
	cases := []struct {
		action string
		body   any
	}{
		{"status", map[string]any{"status": "packing"}}, // placed -> packing
		{"status", map[string]any{"status": "ready"}},   // placed -> ready
		{"assign", map[string]any{"rider_id": f.riderID}},
		{"override-delivery", map[string]any{"reason": "customer lost phone"}},
	}
	for _, c := range cases {
		st, b := f.mer("POST", "/orders/"+oid+"/"+c.action, c.body)
		wantErr(t, st, b, 409, "invalid_transition")
	}
	f.act(oid, "accept", nil)
	st, b := f.mer("POST", "/orders/"+oid+"/accept", nil)
	wantErr(t, st, b, 409, "invalid_transition")
	f.act(oid, "status", map[string]any{"status": "packing"})
	st, b = f.mer("POST", "/orders/"+oid+"/status", map[string]any{"status": "packing"})
	wantErr(t, st, b, 409, "invalid_transition")
	st, b = f.mer("POST", "/orders/"+oid+"/status", map[string]any{"status": "delivered"})
	wantErr(t, st, b, 422, "validation_failed")
	f.act(oid, "reject", map[string]any{"reason": "no stock left"})
	st, b = f.mer("POST", "/orders/"+oid+"/accept", nil)
	wantErr(t, st, b, 409, "invalid_transition")
	st, b = f.mer("POST", "/orders/"+oid+"/reject", map[string]any{"reason": "again please"})
	wantErr(t, st, b, 409, "invalid_transition")
}

func TestMerchantStatus_AcceptedToReadyIsAllowed(t *testing.T) {
	f := newShop(t)
	oid := f.order(1)
	f.act(oid, "accept", nil)
	if b := f.act(oid, "status", map[string]any{"status": "ready"}); b["status"] != "ready" {
		t.Fatalf("%v", b)
	}
}

func TestMerchantAssign_CreatesDeliveryWithCODEqualToTotal(t *testing.T) {
	f := newShop(t)
	oid := f.order(3)
	f.ready(oid)
	st, raw := f.e.DoRaw("POST", "/v1/merchant/"+f.m+"/orders/"+oid+"/assign", f.owner, map[string]any{"rider_id": f.riderID})
	if st != 200 || !strings.Contains(raw, `"cod_amount":300.00`) || !strings.Contains(raw, `"status":"assigned"`) {
		t.Fatalf("%d %s", st, raw)
	}
	if f.e.Count(`select count(*) from deliveries where order_id = $1 and cod_amount = 300`, oid) != 1 {
		t.Fatal("delivery row")
	}
}

func TestMerchantAssign_RejectsUnknownOrBlockedRiderAndUnreadyOrder(t *testing.T) {
	f := newShop(t)
	oid := f.order(1)
	f.ready(oid)
	st, b := f.mer("POST", "/orders/"+oid+"/assign", map[string]any{"rider_id": uuid.NewString()})
	wantErr(t, st, b, 404, "not_found")
	f.e.Exec(`update users set blocked_at = now() where id = $1`, f.riderUser)
	st, b = f.mer("POST", "/orders/"+oid+"/assign", map[string]any{"rider_id": f.riderID})
	wantErr(t, st, b, 404, "not_found")
	if f.e.Count(`select count(*) from deliveries`) != 0 {
		t.Fatal("delivery created")
	}
}

func TestMerchantAssign_ReassignsAfterDecline_ButNotAfterRiderAccepted(t *testing.T) {
	f := newShop(t)
	rider2, _, tok2 := f.e.Rider("9000000004")
	oid := f.order(1)
	f.ready(oid)
	did := f.assign(oid)
	st, _ := f.rid("POST", "/deliveries/"+did+"/decline", nil)
	if st != 204 {
		t.Fatalf("decline: %d", st)
	}
	b := f.act(oid, "assign", map[string]any{"rider_id": rider2})
	d := b["delivery"].(map[string]any)
	if d["delivery_id"] != did || d["status"] != "assigned" || str(d, "rider", "rider_id") != rider2 {
		t.Fatalf("reassign in place: %v", d)
	}
	st, b = f.ridAs(tok2, "POST", "/deliveries/"+did+"/accept", nil)
	f.ok(st, b, 200)
	st, b = f.mer("POST", "/orders/"+oid+"/assign", map[string]any{"rider_id": f.riderID})
	wantErr(t, st, b, 409, "invalid_transition")
}

func TestMerchantOverrideDelivery_RecordsWhoAndWhy(t *testing.T) {
	f := newShop(t)
	oid := f.order(1)
	did := f.toArrived(oid)
	st, b := f.mer("POST", "/orders/"+oid+"/override-delivery", map[string]any{"reason": "ab"})
	wantErr(t, st, b, 422, "validation_failed")
	o := f.act(oid, "override-delivery", map[string]any{"reason": " customer phone dead "})
	d := o["delivery"].(map[string]any)
	if d["status"] != "delivered" || d["cod_collected"] != true || d["delivered_at"] == nil {
		t.Fatalf("%v", d)
	}
	var reason string
	var by string
	var verified bool
	f.e.Scan(&reason, `select override_reason from deliveries where id = $1`, did)
	f.e.Scan(&by, `select overridden_by from deliveries where id = $1`, did)
	f.e.Scan(&verified, `select code_verified_at is null from deliveries where id = $1`, did)
	if reason != "customer phone dead" || by != f.ownerID || !verified {
		t.Fatalf("reason=%q by=%q unverified=%v", reason, by, verified)
	}
}

func TestMerchantBuckets_OrderMovesThroughEveryBucket(t *testing.T) {
	f := newShop(t)
	oid := f.order(1)
	at := func(want string) {
		t.Helper()
		for _, b := range []string{"new", "preparing", "ready", "out", "done"} {
			if got := f.inBucket(b, oid); got != (b == want) {
				t.Fatalf("bucket %s contains order = %v, want it only in %s", b, got, want)
			}
		}
	}
	at("new")
	f.act(oid, "accept", nil)
	at("preparing")
	f.act(oid, "status", map[string]any{"status": "packing"})
	at("preparing")
	f.act(oid, "status", map[string]any{"status": "ready"})
	at("ready")
	did := f.assign(oid)
	at("out")
	f.rid("POST", "/deliveries/"+did+"/accept", nil)
	f.rid("POST", "/deliveries/"+did+"/picked-up", nil)
	f.rid("POST", "/deliveries/"+did+"/arrived", nil)
	at("out")
	f.act(oid, "override-delivery", map[string]any{"reason": "no code shown"})
	at("done")
}

func TestMerchantBuckets_DeclinedDeliveryPutsOrderBackInReady(t *testing.T) {
	f := newShop(t)
	oid := f.order(1)
	f.ready(oid)
	did := f.assign(oid)
	if f.inBucket("ready", oid) {
		t.Fatal("assigned order still in ready")
	}
	f.rid("POST", "/deliveries/"+did+"/decline", nil)
	if !f.inBucket("ready", oid) || f.inBucket("out", oid) {
		t.Fatal("declined order should be back in ready")
	}
}

func TestMerchantBuckets_CancelledIsDone_AndListPaginatesNewestFirst(t *testing.T) {
	f := newShop(t)
	f.e.Exec(`insert into merchant_customers (merchant_id, user_id, trust_level) values ($1, $2, 'trusted') on conflict (merchant_id, user_id) do update set trust_level = 'trusted'`, f.m, f.custID)
	var ids []string
	for range 3 {
		ids = append(ids, f.order(1))
	}
	f.act(ids[0], "reject", map[string]any{"reason": "nope nope"})
	if !f.inBucket("done", ids[0]) {
		t.Fatal("cancelled not in done")
	}
	all := f.list("/v1/merchant/"+f.m+"/orders?limit=2", f.owner)
	if len(all) != 2 || all[0]["order_id"] != ids[2] || all[1]["order_id"] != ids[1] {
		t.Fatalf("newest first: %v", all)
	}
	next := f.list("/v1/merchant/"+f.m+"/orders?limit=2&before="+url.QueryEscape(all[1]["created_at"].(string)), f.owner)
	if len(next) != 1 || next[0]["order_id"] != ids[0] {
		t.Fatalf("before cursor: %v", next)
	}
	st, b := f.e.Do("GET", "/v1/merchant/"+f.m+"/orders?bucket=bogus", f.owner, nil)
	wantErr(t, st, b, 422, "validation_failed")
	st, b = f.e.Do("GET", "/v1/merchant/"+f.m+"/orders?before=yesterday", f.owner, nil)
	wantErr(t, st, b, 422, "validation_failed")
}

func TestMerchantProducts_CreateValidatesEveryField(t *testing.T) {
	f := newShop(t)
	good := func() map[string]any {
		return map[string]any{"category": "Grains", "name": "Dal", "price": 49.5, "unit": "1 kg", "stock_qty": 5}
	}
	st, raw := f.e.DoRaw("POST", "/v1/merchant/"+f.m+"/products", f.owner, good())
	if st != 201 || !strings.Contains(raw, `"price":49.50`) || !strings.Contains(raw, `"stock_qty":5`) {
		t.Fatalf("%d %s", st, raw)
	}
	bads := map[string]func(map[string]any){
		"empty category":   func(m map[string]any) { m["category"] = "  " },
		"empty name":       func(m map[string]any) { m["name"] = "" },
		"empty unit":       func(m map[string]any) { delete(m, "unit") },
		"long name":        func(m map[string]any) { m["name"] = strings.Repeat("n", 121) },
		"negative price":   func(m map[string]any) { m["price"] = -1 },
		"3 decimals":       func(m map[string]any) { m["price"] = 1.234 },
		"missing price":    func(m map[string]any) { delete(m, "price") },
		"negative stock":   func(m map[string]any) { m["stock_qty"] = -1 },
		"missing stock":    func(m map[string]any) { delete(m, "stock_qty") },
		"bad image":        func(m map[string]any) { m["image_url"] = "javascript:alert(1)" },
		"long description": func(m map[string]any) { m["description"] = strings.Repeat("d", 1001) },
	}
	for name, mutate := range bads {
		m := good()
		mutate(m)
		st, b := f.mer("POST", "/products", m)
		if st != 422 || errCode(t, b) != "validation_failed" {
			t.Fatalf("%s: %d %v", name, st, b)
		}
	}
	if f.e.Count(`select count(*) from products where merchant_id = $1`, f.m) != 2 {
		t.Fatal("invalid products were stored")
	}
}

func TestMerchantProducts_PatchNullClearsOptionalFields_AbsentLeavesThem(t *testing.T) {
	f := newShop(t)
	st, b := f.mer("POST", "/products", map[string]any{"category": "C", "name": "N", "price": 10, "unit": "u", "stock_qty": 1,
		"description": "tasty", "image_url": "https://x.test/a.png"})
	f.ok(st, b, 201)
	pid := b["id"].(string)
	st, b = f.mer("PATCH", "/products/"+pid, map[string]any{"name": "N2"})
	if f.ok(st, b, 200); b["description"] != "tasty" || b["image_url"] != "https://x.test/a.png" || b["name"] != "N2" {
		t.Fatalf("absent keys changed: %v", b)
	}
	st, b = f.mer("PATCH", "/products/"+pid, `{"description": null, "image_url": null}`)
	if f.ok(st, b, 200); b["description"] != nil || b["image_url"] != nil {
		t.Fatalf("null did not clear: %v", b)
	}
	for _, body := range []string{`{"name": null}`, `{"price": null}`, `{"is_active": null}`, `{"category": null}`, `{"unit": null}`} {
		st, b = f.mer("PATCH", "/products/"+pid, body)
		wantErr(t, st, b, 422, "validation_failed")
	}
	st, b = f.mer("PATCH", "/products/"+pid, `{}`)
	wantErr(t, st, b, 422, "validation_failed")
	st, b = f.mer("PATCH", "/products/"+pid, `{"stock_qty": 5}`)
	wantErr(t, st, b, 422, "validation_failed")
	st, b = f.mer("PATCH", "/products/"+pid, map[string]any{"price": 12.345})
	wantErr(t, st, b, 422, "validation_failed")
}

func TestMerchantProducts_HidingRemovesItFromPublicCatalog(t *testing.T) {
	f := newShop(t)
	catalog := func() int {
		_, b := f.e.Do("GET", "/v1/catalog?merchant_id="+f.m, "", nil)
		return len(b["products"].([]any))
	}
	if catalog() != 1 {
		t.Fatal("setup")
	}
	st, b := f.mer("PATCH", "/products/"+f.p, map[string]any{"is_active": false})
	f.ok(st, b, 200)
	if catalog() != 0 {
		t.Fatal("hidden product still in catalog")
	}
	if n := len(f.list("/v1/merchant/"+f.m+"/products", f.owner)); n != 0 {
		t.Fatalf("default list shows inactive: %d", n)
	}
	if n := len(f.list("/v1/merchant/"+f.m+"/products?include_inactive=true", f.owner)); n != 1 {
		t.Fatalf("include_inactive: %d", n)
	}
}

func TestMerchantStock_DeltaIsAtomicAndNeverGoesBelowZero(t *testing.T) {
	f := newShop(t) // stock 10
	st, b := f.mer("POST", "/products/"+f.p+"/stock", map[string]any{"delta": -4})
	if f.ok(st, b, 200); b["stock_qty"] != float64(6) {
		t.Fatalf("%v", b)
	}
	st, b = f.mer("POST", "/products/"+f.p+"/stock", map[string]any{"delta": -7})
	wantErr(t, st, b, 422, "validation_failed")
	st, b = f.mer("POST", "/products/"+f.p+"/stock", map[string]any{"delta": 0})
	wantErr(t, st, b, 422, "validation_failed")
	if f.stock() != 6 {
		t.Fatalf("stock = %d", f.stock())
	}
	// 20 concurrent -1 against stock 6: exactly 6 succeed.
	done := make(chan int, 20)
	for range 20 {
		go func() {
			st, _ := f.e.Do("POST", "/v1/merchant/"+f.m+"/products/"+f.p+"/stock", f.owner, map[string]any{"delta": -1})
			done <- st
		}()
	}
	okN := 0
	for range 20 {
		if <-done == 200 {
			okN++
		}
	}
	if okN != 6 || f.stock() != 0 {
		t.Fatalf("succeeded %d, stock %d", okN, f.stock())
	}
}

func TestMerchantShop_ClosingMakesOrdersFailWithShopClosed(t *testing.T) {
	f := newShop(t)
	st, b := f.mer("PATCH", "/shop", map[string]any{"is_open": false})
	if f.ok(st, b, 200); b["is_open"] != false || b["role"] != "owner" {
		t.Fatalf("%v", b)
	}
	st, b = f.e.Do("POST", "/v1/orders", f.cust, orderBody(uuid.NewString(), line{f.p, 1}))
	wantErr(t, st, b, 409, "shop_closed")
	st, b = f.mer("PATCH", "/shop", map[string]any{})
	wantErr(t, st, b, 422, "validation_failed")
	st, b = f.mer("PATCH", "/shop", map[string]any{"cod_cap_unknown": -5})
	wantErr(t, st, b, 422, "validation_failed")
}

func TestMerchantShop_RaisingCODCapAllowsLargerOrdersFromUnknownCustomers(t *testing.T) {
	f := newShop(t) // cap 500
	st, b := f.e.Do("POST", "/v1/orders", f.cust, orderBody(uuid.NewString(), line{f.p, 6}))
	wantErr(t, st, b, 422, "cod_cap_exceeded")
	st, raw := f.e.DoRaw("PATCH", "/v1/merchant/"+f.m+"/shop", f.owner, map[string]any{"cod_cap_unknown": 1000})
	if st != 200 || !strings.Contains(raw, `"cod_cap_unknown":1000.00`) {
		t.Fatalf("%d %s", st, raw)
	}
	f.order(6)
}

func TestMerchantCustomers_ListFilterAndTrust(t *testing.T) {
	f := newShop(t)
	f.order(1)
	all := f.list("/v1/merchant/"+f.m+"/customers", f.owner)
	if len(all) != 1 || all[0]["user_id"] != f.custID || all[0]["phone"] != "9000000002" || all[0]["name"] != "Test User" {
		t.Fatalf("%v", all)
	}
	if n := len(f.list("/v1/merchant/"+f.m+"/customers?trust=blocked", f.owner)); n != 0 {
		t.Fatal("filter")
	}
	f.e.Exec(`update merchant_customers set strikes = 2`)
	st, b := f.mer("POST", "/customers/"+f.custID+"/trust", map[string]any{"trust_level": "trusted"})
	if f.ok(st, b, 200); b["trust_level"] != "trusted" || b["strikes"] != float64(0) {
		t.Fatalf("%v", b)
	}
	if f.e.Count(`select count(*) from merchant_customers where trusted_at is not null`) != 1 {
		t.Fatal("trusted_at not set")
	}
	st, b = f.mer("POST", "/customers/"+f.custID+"/trust", map[string]any{"trust_level": "blocked"})
	f.ok(st, b, 200)
	st, b = f.mer("POST", "/customers/"+f.custID+"/trust", map[string]any{"trust_level": "maybe"})
	wantErr(t, st, b, 422, "validation_failed")
	st, b = f.mer("POST", "/customers/"+uuid.NewString()+"/trust", map[string]any{"trust_level": "trusted"})
	wantErr(t, st, b, 404, "not_found")
}

func TestMerchantCustomers_BlockingMakesTheirOrderFailWithCustomerBlocked(t *testing.T) {
	f := newShop(t)
	f.order(1)
	f.mer("POST", "/customers/"+f.custID+"/trust", map[string]any{"trust_level": "blocked"})
	st, b := f.e.Do("POST", "/v1/orders", f.cust, orderBody(uuid.NewString(), line{f.p, 1}))
	wantErr(t, st, b, 403, "customer_blocked")
}

func TestMerchantShops_ListsOnlyOwnMembershipsAndRidersExcludeBlocked(t *testing.T) {
	f := newShop(t)
	other := f.e.Merchant("Other")
	_ = other
	shops := f.list("/v1/merchant/shops", f.owner)
	if len(shops) != 1 || shops[0]["merchant_id"] != f.m || shops[0]["role"] != "owner" {
		t.Fatalf("%v", shops)
	}
	if n := len(f.list("/v1/merchant/shops", f.cust)); n != 0 {
		t.Fatalf("customer sees shops: %d", n)
	}
	_, ru2, _ := f.e.Rider("9000000005")
	if n := len(f.list("/v1/merchant/"+f.m+"/riders", f.owner)); n != 2 {
		t.Fatalf("riders: %d", n)
	}
	f.e.Exec(`update users set blocked_at = now() where id = $1`, ru2)
	if n := len(f.list("/v1/merchant/"+f.m+"/riders", f.owner)); n != 1 {
		t.Fatalf("blocked rider listed: %d", n)
	}
}

func TestStaffRoleMayUseEveryMerchantRoute(t *testing.T) {
	f := newShop(t)
	_, staffTok := f.e.Member(f.m, "9000000006", "staff")
	oid := f.order(1)
	st, b := f.e.Do("POST", "/v1/merchant/"+f.m+"/orders/"+oid+"/accept", staffTok, nil)
	f.ok(st, b, 200)
	st, b = f.e.Do("PATCH", "/v1/merchant/"+f.m+"/shop", staffTok, map[string]any{"is_open": true})
	f.ok(st, b, 200)
}

func TestStatusTimestamps_SetAtEachTransition(t *testing.T) {
	f := newShop(t)
	oid := f.order(1)
	set := func(table, col, id string) bool {
		return f.e.Count(`select count(*) from `+table+` where id = $1 and `+col+` is not null`, id) == 1
	}
	if set("orders", "accepted_at", oid) {
		t.Fatal("accepted_at set before accept")
	}
	f.act(oid, "accept", map[string]any{})
	f.act(oid, "status", map[string]any{"status": "packing"})
	if !set("orders", "accepted_at", oid) || !set("orders", "packing_at", oid) || set("orders", "ready_at", oid) {
		t.Fatal("accept/packing timestamps wrong")
	}
	f.act(oid, "status", map[string]any{"status": "ready"})
	if !set("orders", "ready_at", oid) {
		t.Fatal("ready_at not set")
	}
	did := f.assign(oid)
	for _, step := range []struct{ path, col string }{{"accept", "accepted_at"}, {"picked-up", "picked_up_at"}, {"arrived", "arrived_at"}} {
		if set("deliveries", step.col, did) {
			t.Fatalf("%s set early", step.col)
		}
		st, b := f.rid("POST", "/deliveries/"+did+"/"+step.path, nil)
		f.ok(st, b, 200)
		if !set("deliveries", step.col, did) {
			t.Fatalf("%s not set", step.col)
		}
	}
	st, b := f.rid("POST", "/deliveries/"+did+"/failed", map[string]any{"reason": "other"})
	f.ok(st, b, 200)
	if !set("deliveries", "failed_at", did) || !set("orders", "cancelled_at", oid) {
		t.Fatal("failed_at / cancelled_at not set")
	}
	if f.e.Count(`select count(*) from deliveries where id = $1 and status = 'failed'`, did) != 1 {
		t.Fatal("rider-failed delivery must stay failed, not cancelled")
	}
}

func TestDeclinedAt_SetOnDecline(t *testing.T) {
	f := newShop(t)
	oid := f.order(1)
	f.ready(oid)
	did := f.assign(oid)
	st, b := f.rid("POST", "/deliveries/"+did+"/decline", nil)
	if st != 200 && st != 204 {
		t.Fatalf("decline: %d %v", st, b)
	}
	if f.e.Count(`select count(*) from deliveries where id = $1 and declined_at is not null`, did) != 1 {
		t.Fatal("declined_at not set")
	}
}

func TestCancelWithAssignedDelivery_MarksDeliveryCancelled(t *testing.T) {
	f := newShop(t)
	oid := f.order(1)
	f.ready(oid)
	did := f.assign(oid)
	f.act(oid, "reject", map[string]any{"reason": "changed mind"})
	if f.dstatus(did) != "cancelled" {
		t.Fatalf("delivery = %s", f.dstatus(did))
	}
	if f.e.Count(`select count(*) from deliveries where id = $1 and failure_reason is null and failed_at is null`, did) != 1 {
		t.Fatal("cancelled delivery should carry no failure")
	}
	if f.e.Count(`select count(*) from orders where id = $1 and cancelled_at is not null`, oid) != 1 {
		t.Fatal("cancelled_at not set")
	}
}

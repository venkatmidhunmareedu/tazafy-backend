package httpapi_test

import (
	"regexp"
	"strings"
	"sync"
	"testing"
)

func TestRiderFlow_HappyPath_ThroughEveryStep(t *testing.T) {
	f := newShop(t)
	oid := f.order(2)
	f.ready(oid)
	did := f.assign(oid)

	st, b := f.rid("GET", "/me", nil)
	if f.ok(st, b, 200); b["rider_id"] != f.riderID || b["is_online"] != false {
		t.Fatalf("%v", b)
	}
	st, b = f.rid("POST", "/status", map[string]any{"is_online": true})
	if f.ok(st, b, 200); b["is_online"] != true {
		t.Fatalf("%v", b)
	}
	if n := len(f.list("/v1/rider/deliveries", f.rtok)); n != 1 { // default scope is active
		t.Fatalf("active: %d", n)
	}
	st, b = f.rid("GET", "/deliveries/"+did, nil)
	f.ok(st, b, 200)
	if str(b, "shop", "name") != "Shop" || str(b, "customer", "phone") != "9000000002" || b["cod_amount"] != float64(200) || b["item_count"] != float64(2) {
		t.Fatalf("%v", b)
	}
	for _, step := range []struct{ path, status string }{{"accept", "accepted"}, {"picked-up", "picked_up"}, {"arrived", "arrived"}} {
		st, b = f.rid("POST", "/deliveries/"+did+"/"+step.path, nil)
		if f.ok(st, b, 200); b["status"] != step.status {
			t.Fatalf("%s: %v", step.path, b)
		}
	}
	if f.e.Count(`select count(*) from deliveries where picked_up_at is not null`) != 1 {
		t.Fatal("picked_up_at not set")
	}
	st, b = f.rid("POST", "/deliveries/"+did+"/delivered", map[string]any{"delivery_code": f.code(oid), "cod_collected": true})
	if f.ok(st, b, 200); b["status"] != "delivered" || b["delivered_at"] == nil {
		t.Fatalf("%v", b)
	}
	if f.e.Count(`select count(*) from deliveries where code_verified_at is not null and cod_collected_at is not null`) != 1 {
		t.Fatal("verification columns")
	}
	if n := len(f.list("/v1/rider/deliveries?scope=active", f.rtok)); n != 0 {
		t.Fatalf("active after delivery: %d", n)
	}
	if n := len(f.list("/v1/rider/deliveries?scope=today", f.rtok)); n != 1 {
		t.Fatalf("today: %d", n)
	}
	st, b = f.rid("GET", "/deliveries?scope=week", nil)
	wantErr(t, st, b, 422, "validation_failed")
}

func TestRiderTransitions_WrongStateReturns409(t *testing.T) {
	f := newShop(t)
	oid := f.order(1)
	f.ready(oid)
	did := f.assign(oid)
	for _, p := range []string{"picked-up", "arrived"} {
		st, b := f.rid("POST", "/deliveries/"+did+"/"+p, nil)
		wantErr(t, st, b, 409, "invalid_transition")
	}
	st, b := f.rid("POST", "/deliveries/"+did+"/delivered", map[string]any{"delivery_code": f.code(oid), "cod_collected": true})
	wantErr(t, st, b, 409, "invalid_transition")
	st, b = f.rid("POST", "/deliveries/"+did+"/failed", map[string]any{"reason": "other"})
	wantErr(t, st, b, 409, "invalid_transition")
	f.rid("POST", "/deliveries/"+did+"/accept", nil)
	st, b = f.rid("POST", "/deliveries/"+did+"/accept", nil)
	wantErr(t, st, b, 409, "invalid_transition")
	st, _ = f.rid("POST", "/deliveries/"+did+"/decline", nil)
	if st != 409 {
		t.Fatalf("decline after accept: %d", st)
	}
}

func TestRiderDelivered_WrongCodeCountsAttempts_ThenLocksOutUntilMerchantOverrides(t *testing.T) {
	f := newShop(t)
	f.e.Svc.CodeMaxAttempts = 3
	oid := f.order(1)
	did := f.toArrived(oid)
	right := f.code(oid)
	wrong := "0000"
	if right == wrong {
		wrong = "1111"
	}
	for i := 1; i <= 3; i++ {
		st, b := f.rid("POST", "/deliveries/"+did+"/delivered", map[string]any{"delivery_code": wrong, "cod_collected": true})
		wantErr(t, st, b, 422, "wrong_code")
		if n := f.e.Count(`select code_attempts from deliveries where id = $1`, did); n != i {
			t.Fatalf("attempts = %d, want %d (increment must survive the failed request)", n, i)
		}
	}
	st, b := f.rid("POST", "/deliveries/"+did+"/delivered", map[string]any{"delivery_code": right, "cod_collected": true})
	wantErr(t, st, b, 429, "code_attempts_exceeded")
	if f.dstatus(did) != "arrived" {
		t.Fatal("must not complete")
	}
	f.act(oid, "override-delivery", map[string]any{"reason": "code locked, confirmed by phone"})
	if f.dstatus(did) != "delivered" {
		t.Fatal("override should complete it")
	}
}

func TestRiderDelivered_CashMustBeConfirmedOnlyWhenOwed(t *testing.T) {
	f := newShop(t)
	oid := f.order(1)
	did := f.toArrived(oid)
	st, b := f.rid("POST", "/deliveries/"+did+"/delivered", map[string]any{"delivery_code": f.code(oid), "cod_collected": false})
	wantErr(t, st, b, 422, "validation_failed")
	if f.dstatus(did) != "arrived" {
		t.Fatal("must stay arrived")
	}

	free := f.e.Product(f.m, "Free sample", "0.00", 5, true)
	o2 := f.orderBy(f.cust, free, 1) // total 0.00: nothing to collect
	did2 := f.toArrived(o2)
	st, b = f.rid("POST", "/deliveries/"+did2+"/delivered", map[string]any{"delivery_code": f.code(o2), "cod_collected": false})
	if f.ok(st, b, 200); b["status"] != "delivered" || b["cod_amount"] != float64(0) {
		t.Fatalf("%v", b)
	}
}

func TestRiderFailed_CancelsOrderRestoresStockAndStrikesOnlyForRefusedOrNotFound(t *testing.T) {
	cases := []struct {
		reason  string
		strikes int
	}{{"refused", 1}, {"not_found", 1}, {"other", 0}}
	for _, c := range cases {
		t.Run(c.reason, func(t *testing.T) {
			f := newShop(t)
			oid := f.order(4)
			did := f.toArrived(oid)
			st, b := f.rid("POST", "/deliveries/"+did+"/failed", map[string]any{"reason": c.reason, "note": "  nobody home "})
			if f.ok(st, b, 200); b["status"] != "failed" || b["failure_reason"] != c.reason+": nobody home" {
				t.Fatalf("%v", b)
			}
			if f.e.Count(`select count(*) from orders where id = $1 and status = 'cancelled' and cancel_reason = $2`, oid, "delivery_failed: "+c.reason) != 1 {
				t.Fatal("order not cancelled with reason")
			}
			if f.stock() != 10 {
				t.Fatalf("stock = %d", f.stock())
			}
			if n := f.e.Count(`select strikes from merchant_customers where user_id = $1`, f.custID); n != c.strikes {
				t.Fatalf("strikes = %d, want %d", n, c.strikes)
			}
			if !f.inBucket("done", oid) {
				t.Fatal("order should be done")
			}
		})
	}
}

func TestRiderFailed_ValidatesReasonAndNote(t *testing.T) {
	f := newShop(t)
	did := f.toArrived(f.order(1))
	st, b := f.rid("POST", "/deliveries/"+did+"/failed", map[string]any{"reason": "lazy"})
	wantErr(t, st, b, 422, "validation_failed")
	st, b = f.rid("POST", "/deliveries/"+did+"/failed", map[string]any{"reason": "other", "note": strings.Repeat("n", 201)})
	wantErr(t, st, b, 422, "validation_failed")
}

func TestRiderFailed_StrikesReachingTheLimitBlockTheCustomerAtThatShop(t *testing.T) {
	f := newShop(t)
	f.e.Svc.StrikeLimit = 2
	setTrust(f.e, f.m, f.custID, "trusted")
	for i := 0; i < 2; i++ {
		did := f.toArrived(f.order(1))
		st, b := f.rid("POST", "/deliveries/"+did+"/failed", map[string]any{"reason": "refused"})
		f.ok(st, b, 200)
	}
	var level string
	f.e.Scan(&level, `select trust_level from merchant_customers where user_id = $1`, f.custID)
	if level != "blocked" {
		t.Fatalf("trust_level = %s", level)
	}
	st, b := f.e.Do("POST", "/v1/orders", f.cust, orderBody("7a3b1c9e-0000-4000-8000-000000000001", line{f.p, 1}))
	wantErr(t, st, b, 403, "customer_blocked")
	// Another shop is unaffected.
	m2 := f.e.Merchant("Other")
	p2 := f.e.Product(m2, "X", "10", 5, true)
	body := orderBody("7a3b1c9e-0000-4000-8000-000000000002", line{p2, 1})
	body["merchant_id"] = m2
	if st, b := f.e.Do("POST", "/v1/orders", f.cust, body); st != 201 {
		t.Fatalf("%d %v", st, b)
	}
}

func TestRiderLocation_StoresOnePerFiveSecondsAndValidatesRange(t *testing.T) {
	f := newShop(t)
	st, b := f.rid("POST", "/location", map[string]any{"lat": 12.9, "lng": 80.2})
	if st != 204 {
		t.Fatalf("%d %v", st, b)
	}
	st, _ = f.rid("POST", "/location", map[string]any{"lat": 13.0, "lng": 80.3})
	if st != 204 {
		t.Fatalf("rate-limited call must still answer 204, got %d", st)
	}
	if n := f.e.Count(`select count(*) from rider_locations where rider_id = $1`, f.riderID); n != 1 {
		t.Fatalf("breadcrumbs = %d", n)
	}
	var lat float64
	f.e.Scan(&lat, `select last_lat from riders where id = $1`, f.riderID)
	if lat != 12.9 {
		t.Fatalf("last_lat = %v", lat)
	}
	_, _, tok2 := f.e.Rider("9000000009")
	st, b = f.ridAs(tok2, "POST", "/location", map[string]any{"lat": 91, "lng": 0})
	wantErr(t, st, b, 422, "validation_failed")
	st, b = f.ridAs(tok2, "POST", "/location", map[string]any{"lat": 1})
	wantErr(t, st, b, 422, "validation_failed")
}

func TestRiderAccept_TwoSimultaneousAcceptsHaveExactlyOneWinner(t *testing.T) {
	f := newShop(t)
	oid := f.order(1)
	f.ready(oid)
	did := f.assign(oid)
	codes := raceN(8, func() int {
		st, _ := f.e.Do("POST", "/v1/rider/deliveries/"+did+"/accept", f.rtok, nil)
		return st
	})
	if codes[200] != 1 || codes[409] != 7 {
		t.Fatalf("outcomes %v", codes)
	}
}

func TestRiderAcceptVersusMerchantReassign_ExactlyOneWins(t *testing.T) {
	for range 5 {
		f := newShop(t)
		rider2, _, _ := f.e.Rider("9000000008")
		oid := f.order(1)
		f.ready(oid)
		did := f.assign(oid)
		var accept, reassign int
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			accept, _ = f.e.Do("POST", "/v1/rider/deliveries/"+did+"/accept", f.rtok, nil)
		}()
		go func() {
			defer wg.Done()
			reassign, _ = f.e.Do("POST", "/v1/merchant/"+f.m+"/orders/"+oid+"/assign", f.owner, map[string]any{"rider_id": rider2})
		}()
		wg.Wait()
		okAccept, okReassign := accept == 200, reassign == 200
		if okAccept == okReassign {
			t.Fatalf("accept=%d reassign=%d: exactly one must win", accept, reassign)
		}
		if okAccept && reassign != 409 || okReassign && accept != 404 {
			t.Fatalf("loser codes accept=%d reassign=%d", accept, reassign)
		}
	}
}

func TestRiderDelivered_TwoSimultaneousCallsHaveExactlyOneSuccess(t *testing.T) {
	f := newShop(t)
	oid := f.order(1)
	did := f.toArrived(oid)
	code := f.code(oid)
	codes := raceN(6, func() int {
		st, _ := f.e.DoRaw("POST", "/v1/rider/deliveries/"+did+"/delivered", f.rtok, map[string]any{"delivery_code": code, "cod_collected": true})
		return st
	})
	if codes[200] != 1 || codes[409] != 5 {
		t.Fatalf("outcomes %v", codes)
	}
}

func raceN(n int, fn func() int) map[int]int {
	out := map[int]int{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			st := fn()
			mu.Lock()
			out[st]++
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()
	return out
}

func TestDeliveryCodeNeverAppearsInMerchantOrRiderResponses(t *testing.T) {
	f := newShop(t)
	oid := f.order(1)
	f.e.Exec(`update orders set delivery_code = '7391' where id = $1`, oid)
	did := f.toArrived(oid)
	f.mer("GET", "/orders/"+oid, nil)
	f.list("/v1/merchant/"+f.m+"/orders", f.owner)
	f.list("/v1/merchant/"+f.m+"/customers", f.owner)
	f.rid("GET", "/deliveries/"+did, nil)
	f.list("/v1/rider/deliveries?scope=today", f.rtok)
	f.rid("POST", "/deliveries/"+did+"/delivered", map[string]any{"delivery_code": "1111", "cod_collected": true})
	f.rid("POST", "/deliveries/"+did+"/delivered", map[string]any{"delivery_code": "7391", "cod_collected": true})
	f.rid("POST", "/deliveries/"+did+"/delivered", map[string]any{"delivery_code": "7391", "cod_collected": true}) // 409
	f.mer("POST", "/orders/"+oid+"/override-delivery", map[string]any{"reason": "already done"})
	all := f.body.String()
	if strings.Contains(all, "delivery_code") {
		t.Fatal("a response has a delivery_code field")
	}
	if regexp.MustCompile(`(^|[^0-9A-Za-z.:+-])7391([^0-9A-Za-z.:+-]|$)`).MatchString(all) {
		t.Fatal("the delivery code value leaked")
	}
	if !strings.Contains(all, "delivered") {
		t.Fatal("test collected no responses")
	}
}

func TestEndToEnd_CustomerOrderThroughDeliveryShowsDeliveredToCustomer(t *testing.T) {
	f := newShop(t)
	oid := f.order(2)
	f.act(oid, "accept", nil)
	f.act(oid, "status", map[string]any{"status": "packing"})
	f.act(oid, "status", map[string]any{"status": "ready"})
	did := f.assign(oid)
	for _, step := range []string{"accept", "picked-up", "arrived"} {
		st, b := f.rid("POST", "/deliveries/"+did+"/"+step, nil)
		f.ok(st, b, 200)
	}
	// The customer sees the code only once the order is accepted, and uses it with the rider.
	_, d := f.e.Do("GET", "/v1/orders/"+oid, f.cust, nil)
	code, _ := d["delivery_code"].(string)
	if code == "" || d["delivery_status"] != "arrived" {
		t.Fatalf("customer view: %v", d)
	}
	st, b := f.rid("POST", "/deliveries/"+did+"/delivered", map[string]any{"delivery_code": code, "cod_collected": true})
	f.ok(st, b, 200)
	_, d = f.e.Do("GET", "/v1/orders/"+oid, f.cust, nil)
	if d["delivery_status"] != "delivered" {
		t.Fatalf("customer view after delivery: %v", d)
	}
}

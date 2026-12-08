package httpapi_test

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/service"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/testkit"
)

const addr = "12 Gandhi Road, Chennai"

type line struct {
	id  string
	qty int
}

func orderBody(key string, lines ...line) map[string]any {
	items := []map[string]any{}
	for _, l := range lines {
		items = append(items, map[string]any{"product_id": l.id, "quantity": l.qty})
	}
	return map[string]any{"idempotency_key": key, "address": addr, "items": items}
}

func place(e *testkit.Env, token string, lines ...line) (int, map[string]any) {
	return e.Do("POST", "/v1/orders", token, orderBody(uuid.NewString(), lines...))
}

func stock(e *testkit.Env, product string) int {
	return e.Count(`select stock_qty from products where id = $1`, product)
}

func setTrust(e *testkit.Env, merchant, user, level string) {
	e.Exec(`insert into merchant_customers (merchant_id, user_id, trust_level) values ($1, $2, $3)
		on conflict (merchant_id, user_id) do update set trust_level = excluded.trust_level`, merchant, user, level)
}

func TestPlaceOrder_HappyPath_DecrementsStockAndComputesExactTotal(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("S")
	a, b := e.Product(m, "A", "49.50", 10, true), e.Product(m, "B", "99.00", 5, true)
	_, tok := e.User("9876543210")
	st, raw := e.DoRaw("POST", "/v1/orders", tok, orderBody(uuid.NewString(), line{a, 2}, line{b, 1}))
	if st != 201 || !strings.Contains(raw, `"total":198.00`) || !strings.Contains(raw, `"unit_price":49.50`) ||
		!strings.Contains(raw, `"status":"placed"`) || !strings.Contains(raw, `"eta_minutes":30`) || !strings.Contains(raw, `"idempotent_replay":false`) {
		t.Fatalf("%d %s", st, raw)
	}
	if stock(e, a) != 8 || stock(e, b) != 4 {
		t.Fatalf("stock = %d, %d", stock(e, a), stock(e, b))
	}
	if n := e.Count(`select count(*) from orders where customer_phone = '9876543210' and delivery_code ~ '^[0-9]{4}$'`); n != 1 {
		t.Fatal("order snapshot / delivery code missing")
	}
}

func TestPlaceOrder_PhoneComesFromAccountNotBody(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("S")
	p := e.Product(m, "A", "10", 10, true)
	_, tok := e.User("9876543210")
	body := orderBody(uuid.NewString(), line{p, 1})
	body["customer_phone"] = "6111111111"
	st, b := e.Do("POST", "/v1/orders", tok, body)
	wantErr(t, st, b, 400, "invalid_json")
}

func TestPlaceOrder_StatusIsPlacedForUnknownAndAcceptedForTrusted(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("S")
	p := e.Product(m, "A", "10", 10, true)
	_, unknown := e.User("9876543210")
	trustedID, trusted := e.User("9876543211")
	setTrust(e, m, trustedID, "trusted")
	if _, b := place(e, unknown, line{p, 1}); b["status"] != "placed" {
		t.Fatalf("unknown: %v", b)
	}
	if _, b := place(e, trusted, line{p, 1}); b["status"] != "accepted" {
		t.Fatalf("trusted: %v", b)
	}
}

func TestPlaceOrder_OrderNumbersIncrementPerMerchant(t *testing.T) {
	e := testkit.New(t)
	m1, m2 := e.Merchant("A"), e.Merchant("B")
	p1, p2 := e.Product(m1, "A", "10", 10, true), e.Product(m2, "B", "10", 10, true)
	_, u1 := e.User("9876543210")
	_, u2 := e.User("9876543211")
	num := func(tok, merchant, product string) float64 {
		body := orderBody(uuid.NewString(), line{product, 1})
		body["merchant_id"] = merchant
		st, b := e.Do("POST", "/v1/orders", tok, body)
		if st != 201 {
			t.Fatalf("%d %v", st, b)
		}
		return b["order_number"].(float64)
	}
	if n := num(u1, m1, p1); n != 1 {
		t.Fatalf("first at m1 = %v", n)
	}
	if n := num(u2, m1, p1); n != 2 {
		t.Fatalf("second at m1 = %v", n)
	}
	if n := num(u1, m2, p2); n != 1 {
		t.Fatalf("first at m2 = %v (must be independent)", n)
	}
}

func TestPlaceOrder_IdempotentReplay_ReturnsSameOrderWithoutSecondDecrement(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("S")
	p := e.Product(m, "A", "10", 10, true)
	_, tok := e.User("9876543210")
	body := orderBody(uuid.NewString(), line{p, 3})
	_, first := e.Do("POST", "/v1/orders", tok, body)
	st, again := e.Do("POST", "/v1/orders", tok, body)
	if st != 201 || again["order_id"] != first["order_id"] || again["idempotent_replay"] != true || again["order_number"] != first["order_number"] {
		t.Fatalf("replay: %d %v vs %v", st, again, first)
	}
	if stock(e, p) != 7 || e.Count(`select count(*) from orders`) != 1 {
		t.Fatalf("replay changed state: stock=%d", stock(e, p))
	}
}

func TestPlaceOrder_SameKeyFromAnotherUser_Returns409(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("S")
	p := e.Product(m, "A", "10", 10, true)
	_, u1 := e.User("9876543210")
	_, u2 := e.User("9876543211")
	body := orderBody(uuid.NewString(), line{p, 1})
	e.Do("POST", "/v1/orders", u1, body)
	st, b := e.Do("POST", "/v1/orders", u2, body)
	wantErr(t, st, b, 409, "idempotency_conflict")
	if stock(e, p) != 9 {
		t.Fatal("stock changed by rejected order")
	}
}

func TestPlaceOrder_OutOfStockOnSecondItem_RollsBackEverything(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("S")
	a, b := e.Product(m, "A", "10", 5, true), e.Product(m, "B", "10", 1, true)
	_, tok := e.User("9876543210")
	st, body := place(e, tok, line{a, 2}, line{b, 2})
	wantErr(t, st, body, 409, "out_of_stock")
	if stock(e, a) != 5 || stock(e, b) != 1 {
		t.Fatalf("stock leaked: %d %d", stock(e, a), stock(e, b))
	}
	if e.Count(`select count(*) from orders`) != 0 || e.Count(`select count(*) from order_items`) != 0 {
		t.Fatal("rows left behind")
	}
	if n := e.Count(`select next_order_number from merchants where id = $1`, m); n != 1 {
		t.Fatalf("order number consumed: next = %d", n)
	}
	// Customer trust row is also rolled back; and the next order still gets number 1.
	if _, ok := place(e, tok, line{a, 1}); ok["order_number"] != float64(1) {
		t.Fatalf("next order: %v", ok)
	}
}

func TestPlaceOrder_ConcurrentOrdersForLastUnit_ExactlyOneSucceeds(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("S")
	p := e.Product(m, "Last", "10", 1, true)
	const n = 8
	users := make([]string, n)
	for i := range users {
		users[i], _ = e.User("98765432" + string(rune('0'+i/10)) + string(rune('0'+i%10)))
	}
	var ok, outOfStock atomic.Int32
	var wg sync.WaitGroup
	for _, u := range users {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := e.Svc.PlaceOrder(context.Background(), service.PlaceInput{UserID: u, IdempotencyKey: uuid.New(), Address: addr,
				Items: []service.PlaceItem{{ProductID: uuid.MustParse(p), Quantity: 1}}})
			if err == nil {
				ok.Add(1)
			} else if se, _ := err.(*service.Error); se != nil && se.Code == "out_of_stock" {
				outOfStock.Add(1)
			} else {
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 1 || outOfStock.Load() != n-1 {
		t.Fatalf("ok=%d out_of_stock=%d", ok.Load(), outOfStock.Load())
	}
	if stock(e, p) != 0 || e.Count(`select count(*) from orders`) != 1 {
		t.Fatalf("stock=%d orders=%d", stock(e, p), e.Count(`select count(*) from orders`))
	}
}

func TestPlaceOrder_ConcurrentSameIdempotencyKey_CreatesOneOrder(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("S")
	p := e.Product(m, "A", "10", 10, true)
	uid, _ := e.User("9876543210")
	key := uuid.New()
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := e.Svc.PlaceOrder(context.Background(), service.PlaceInput{UserID: uid, IdempotencyKey: key, Address: addr,
				Items: []service.PlaceItem{{ProductID: uuid.MustParse(p), Quantity: 1}}})
			if err != nil {
				t.Errorf("unexpected: %v", err)
			}
		}()
	}
	wg.Wait()
	if e.Count(`select count(*) from orders`) != 1 || stock(e, p) != 9 {
		t.Fatalf("orders=%d stock=%d", e.Count(`select count(*) from orders`), stock(e, p))
	}
}

func TestPlaceOrder_ProductOfAnotherMerchantOrInactive_Returns404(t *testing.T) {
	e := testkit.New(t)
	m1, m2 := e.Merchant("A"), e.Merchant("B") // m1 is the default (earliest)
	own := e.Product(m1, "Own", "10", 10, true)
	foreign := e.Product(m2, "Foreign", "10", 10, true)
	inactive := e.Product(m1, "Off", "10", 10, false)
	_, tok := e.User("9876543210")
	for name, bad := range map[string]string{"other merchant": foreign, "inactive": inactive, "unknown id": uuid.NewString()} {
		st, b := place(e, tok, line{own, 1}, line{bad, 1})
		if st != 404 || errCode(t, b) != "product_not_found" {
			t.Errorf("%s: %d %v", name, st, b)
		}
	}
	if stock(e, own) != 10 {
		t.Fatal("stock changed")
	}
}

func TestPlaceOrder_ShopClosed_Returns409(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("S")
	p := e.Product(m, "A", "10", 10, true)
	e.Exec(`update merchants set is_open = false`)
	_, tok := e.User("9876543210")
	st, b := place(e, tok, line{p, 1})
	wantErr(t, st, b, 409, "shop_closed")
}

func TestPlaceOrder_CashCap_RejectsUnknownButAllowsTrusted(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("S") // default cap 500
	p := e.Product(m, "Pricey", "300", 10, true)
	_, unknown := e.User("9876543210")
	tid, trusted := e.User("9876543211")
	setTrust(e, m, tid, "trusted")
	st, b := place(e, unknown, line{p, 2})
	wantErr(t, st, b, 422, "cod_cap_exceeded")
	if stock(e, p) != 10 {
		t.Fatal("stock changed by rejected order")
	}
	if st, b := place(e, trusted, line{p, 2}); st != 201 || b["status"] != "accepted" {
		t.Fatalf("trusted: %d %v", st, b)
	}
	if st, _ := place(e, unknown, line{p, 1}); st != 201 { // under the cap
		t.Fatalf("under cap: %d", st)
	}
}

func TestPlaceOrder_SecondPlacedOrderByUnknownCustomer_Returns409(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("S")
	p := e.Product(m, "A", "10", 10, true)
	_, tok := e.User("9876543210")
	place(e, tok, line{p, 1})
	st, b := place(e, tok, line{p, 1})
	wantErr(t, st, b, 409, "open_order_exists")
}

func TestPlaceOrder_BlockedAtShop_Returns403(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("S")
	p := e.Product(m, "A", "10", 10, true)
	id, tok := e.User("9876543210")
	setTrust(e, m, id, "blocked")
	st, b := place(e, tok, line{p, 1})
	wantErr(t, st, b, 403, "customer_blocked")
}

func TestPlaceOrder_ValidationErrors_Return422(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("S")
	p := e.Product(m, "A", "10", 100, true)
	_, tok := e.User("9876543210")
	for name, tc := range map[string]struct {
		mut  func(map[string]any)
		code string
	}{
		"quantity 0":  {func(b map[string]any) { b["items"] = []map[string]any{{"product_id": p, "quantity": 0}} }, "invalid_quantity"},
		"quantity 51": {func(b map[string]any) { b["items"] = []map[string]any{{"product_id": p, "quantity": 51}} }, "invalid_quantity"},
		"merged over 50": {func(b map[string]any) {
			b["items"] = []map[string]any{{"product_id": p, "quantity": 30}, {"product_id": p, "quantity": 30}}
		}, "invalid_quantity"},
		"short address": {func(b map[string]any) { b["address"] = "  short   " }, "invalid_address"},
		"no items":      {func(b map[string]any) { b["items"] = []map[string]any{} }, "empty_items"},
		"lat only":      {func(b map[string]any) { b["lat"] = 12.9 }, "invalid_location"},
		"lat out":       {func(b map[string]any) { b["lat"], b["lng"] = 91.0, 10.0 }, "invalid_location"},
	} {
		body := orderBody(uuid.NewString(), line{p, 1})
		tc.mut(body)
		st, b := e.Do("POST", "/v1/orders", tok, body)
		if st != 422 || errCode(t, b) != tc.code {
			t.Errorf("%s: %d %v", name, st, b)
		}
	}
	if stock(e, p) != 100 || e.Count(`select count(*) from orders`) != 0 {
		t.Fatal("rejected orders changed state")
	}
}

func TestPlaceOrder_DuplicateProductLinesAreMerged(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("S")
	p := e.Product(m, "A", "10.00", 20, true)
	_, tok := e.User("9876543210")
	st, b := place(e, tok, line{p, 2}, line{p, 3})
	items := b["items"].([]any)
	if st != 201 || len(items) != 1 || items[0].(map[string]any)["quantity"] != float64(5) || b["total"] != float64(50) {
		t.Fatalf("%d %v", st, b)
	}
	if stock(e, p) != 15 || e.Count(`select count(*) from order_items`) != 1 {
		t.Fatal("not merged in DB")
	}
}

func TestPlaceOrder_StoresDeliveryLocation(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("S")
	p := e.Product(m, "A", "10", 5, true)
	_, tok := e.User("9876543210")
	body := orderBody(uuid.NewString(), line{p, 1})
	body["lat"], body["lng"] = 13.08, 80.27
	_, b := e.Do("POST", "/v1/orders", tok, body)
	_, d := e.Do("GET", "/v1/orders/"+b["order_id"].(string), tok, nil)
	if d["lat"] != 13.08 || d["lng"] != 80.27 {
		t.Fatalf("%v", d)
	}
}

func TestPlaceOrder_RateLimitedPerUser(t *testing.T) {
	e := testkit.New(t)
	_, tok := e.User("9876543210")
	for i := 0; i < 10; i++ {
		if st, _ := e.Do("POST", "/v1/orders", tok, orderBody(uuid.NewString())); st != 422 {
			t.Fatalf("attempt %d: %d", i, st)
		}
	}
	st, b := e.Do("POST", "/v1/orders", tok, orderBody(uuid.NewString()))
	wantErr(t, st, b, 429, "rate_limited")
}

func TestOrdersRequireAuth(t *testing.T) {
	e := testkit.New(t)
	for _, r := range [][2]string{{"GET", "/v1/orders"}, {"POST", "/v1/orders"}, {"GET", "/v1/orders/" + uuid.NewString()},
		{"POST", "/v1/orders/" + uuid.NewString() + "/cancel"}, {"GET", "/v1/addresses"}, {"POST", "/v1/addresses"}} {
		st, b := e.Do(r[0], r[1], "", nil)
		wantErr(t, st, b, 401, "unauthorized")
	}
}

// --- reads ---

func TestOrderReads_UserCannotSeeAnotherUsersOrder(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("S")
	p := e.Product(m, "A", "10", 10, true)
	_, owner := e.User("9876543210")
	_, other := e.User("9876543211")
	_, b := place(e, owner, line{p, 1})
	id := b["order_id"].(string)
	st, body := e.Do("GET", "/v1/orders/"+id, other, nil)
	wantErr(t, st, body, 404, "order_not_found")
	st, body = e.Do("GET", "/v1/orders/"+uuid.NewString(), owner, nil)
	wantErr(t, st, body, 404, "order_not_found")
	st, body = e.Do("GET", "/v1/orders/not-a-uuid", owner, nil)
	wantErr(t, st, body, 404, "order_not_found")
	_, list := e.DoRaw("GET", "/v1/orders", other, nil)
	if strings.TrimSpace(list) != "[]" {
		t.Fatalf("other user's list: %s", list)
	}
	_, list = e.DoRaw("GET", "/v1/orders", owner, nil)
	if !strings.Contains(list, id) || !strings.Contains(list, `"delivery_status":null`) || !strings.Contains(list, `"item_count":1`) {
		t.Fatalf("owner list: %s", list)
	}
}

func TestOrderDetail_DeliveryCodeHiddenWhenPlacedOrCancelledShownOtherwise(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("S")
	p := e.Product(m, "A", "10", 10, true)
	_, tok := e.User("9876543210")
	_, b := place(e, tok, line{p, 1})
	id := b["order_id"].(string)
	code := func() (any, bool) {
		st, d := e.Do("GET", "/v1/orders/"+id, tok, nil)
		if st != 200 {
			t.Fatalf("%d %v", st, d)
		}
		c, ok := d["delivery_code"]
		return c, ok
	}
	if _, ok := code(); ok {
		t.Fatal("code visible while placed")
	}
	e.Exec(`update orders set status = 'accepted'`)
	if c, ok := code(); !ok || len(c.(string)) != 4 {
		t.Fatalf("code missing once accepted: %v", c)
	}
	e.Exec(`update orders set status = 'cancelled'`)
	if _, ok := code(); ok {
		t.Fatal("code visible when cancelled")
	}
	st, d := e.Do("GET", "/v1/orders/"+id, tok, nil)
	items := d["items"].([]any)
	if st != 200 || d["customer_phone"] != "9876543210" || len(items) != 1 || items[0].(map[string]any)["name"] != "A" {
		t.Fatalf("detail: %v", d)
	}
}

// --- cancel ---

func TestCancel_CustomerCancelsPlacedOrder_RestoresStock(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("S")
	a, b := e.Product(m, "A", "10", 10, true), e.Product(m, "B", "10", 7, true)
	_, tok := e.User("9876543210")
	_, o := place(e, tok, line{a, 3}, line{b, 2})
	id := o["order_id"].(string)
	if st, _ := e.Do("POST", "/v1/orders/"+id+"/cancel", tok, nil); st != 204 {
		t.Fatalf("cancel = %d", st)
	}
	if stock(e, a) != 10 || stock(e, b) != 7 {
		t.Fatalf("stock = %d, %d", stock(e, a), stock(e, b))
	}
	var status, reason string
	e.Scan(&status, `select status from orders where id = $1`, id)
	e.Scan(&reason, `select cancel_reason from orders where id = $1`, id)
	if status != "cancelled" || reason != "customer" {
		t.Fatalf("%s %s", status, reason)
	}
	st, body := e.Do("POST", "/v1/orders/"+id+"/cancel", tok, nil) // twice
	wantErr(t, st, body, 409, "not_cancellable")
	if stock(e, a) != 10 {
		t.Fatal("stock restored twice")
	}
}

func TestCancel_AcceptedOrder_Returns409AndOtherUsersOrder_Returns404(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("S")
	p := e.Product(m, "A", "10", 10, true)
	_, tok := e.User("9876543210")
	_, other := e.User("9876543211")
	_, o := place(e, tok, line{p, 2})
	id := o["order_id"].(string)
	st, body := e.Do("POST", "/v1/orders/"+id+"/cancel", other, nil)
	wantErr(t, st, body, 404, "order_not_found")
	e.Exec(`update orders set status = 'accepted'`)
	st, body = e.Do("POST", "/v1/orders/"+id+"/cancel", tok, nil)
	wantErr(t, st, body, 409, "not_cancellable")
	if stock(e, p) != 8 {
		t.Fatalf("stock = %d", stock(e, p))
	}
}

func TestAcceptTimeout_CancelsOnlyOrdersOlderThanCutoffAndRestoresStock(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("S")
	p := e.Product(m, "A", "10", 10, true)
	_, u1 := e.User("9876543210")
	_, u2 := e.User("9876543211")
	_, u3 := e.User("9876543212")
	_, old := place(e, u1, line{p, 2})
	_, fresh := place(e, u2, line{p, 3})
	_, acceptedOld := place(e, u3, line{p, 1})
	e.Exec(`update orders set created_at = now() - interval '2 hours' where id in ($1, $2)`, old["order_id"], acceptedOld["order_id"])
	e.Exec(`update orders set status = 'accepted' where id = $1`, acceptedOld["order_id"])

	n, err := e.Svc.CancelTimedOut(context.Background(), time.Now().Add(-time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("cancelled %d, err %v", n, err)
	}
	var reason string
	e.Scan(&reason, `select cancel_reason from orders where id = $1`, old["order_id"])
	if reason != "accept_timeout" {
		t.Fatalf("reason = %q", reason)
	}
	if got := e.Count(`select count(*) from orders where status = 'cancelled'`); got != 1 {
		t.Fatalf("cancelled orders = %d", got)
	}
	if stock(e, p) != 10-3-1 { // old order's 2 restored
		t.Fatalf("stock = %d", stock(e, p))
	}
	_ = fresh
}

// --- catalog ---

func TestCatalog_OnlyActiveProductsOfRequestedMerchant_DefaultsToEarliest(t *testing.T) {
	e := testkit.New(t)
	m1 := e.Merchant("First")
	m2 := e.Merchant("Second")
	e.Product(m1, "Zed", "10.50", 5, true)
	e.Product(m1, "Alpha", "20", 5, true)
	e.Product(m1, "Hidden", "5", 5, false)
	e.Product(m2, "Other", "5", 5, true)

	names := func(b map[string]any) string {
		var out []string
		for _, p := range b["products"].([]any) {
			out = append(out, p.(map[string]any)["name"].(string))
		}
		return strings.Join(out, ",")
	}
	st, b := e.Do("GET", "/v1/catalog", "", nil)
	if st != 200 || b["merchant"].(map[string]any)["id"] != m1 || names(b) != "Alpha,Zed" {
		t.Fatalf("default: %d %v", st, b)
	}
	st, b = e.Do("GET", "/v1/catalog?merchant_id="+m2, "", nil)
	if st != 200 || names(b) != "Other" || b["merchant"].(map[string]any)["is_open"] != true {
		t.Fatalf("m2: %d %v", st, b)
	}
	_, raw := e.DoRaw("GET", "/v1/catalog", "", nil)
	if !strings.Contains(raw, `"price":10.50`) {
		t.Fatalf("price format: %s", raw)
	}
	st, b = e.Do("GET", "/v1/catalog?merchant_id=bogus", "", nil)
	wantErr(t, st, b, 400, "invalid_merchant_id")
	st, b = e.Do("GET", "/v1/catalog?merchant_id="+uuid.NewString(), "", nil)
	wantErr(t, st, b, 404, "merchant_not_found")
}

// --- addresses & diagnostics ---

func TestAddresses_ScopedToCallerAndLimitedToTen(t *testing.T) {
	e := testkit.New(t)
	_, a := e.User("9876543210")
	_, b := e.User("9876543211")
	mk := func(tok, detail string) (int, map[string]any) {
		return e.Do("POST", "/v1/addresses", tok, map[string]any{"label": "home", "lat": 13.0, "lng": 80.2, "detail": detail})
	}
	for i := 0; i < 10; i++ {
		if st, body := mk(a, "Flat "+string(rune('A'+i))); st != 201 {
			t.Fatalf("create %d: %d %v", i, st, body)
		}
	}
	st, body := mk(a, "Flat K")
	wantErr(t, st, body, 409, "address_limit")
	if st, _ := mk(b, "Mine"); st != 201 {
		t.Fatal("limit leaked across users")
	}
	_, la := e.DoRaw("GET", "/v1/addresses", a, nil)
	if strings.Count(la, `"label":"home"`) != 10 || strings.Contains(la, "Mine") {
		t.Fatalf("a's list: %s", la)
	}
	_, lb := e.DoRaw("GET", "/v1/addresses", b, nil)
	if strings.Count(lb, `"label"`) != 1 {
		t.Fatalf("b's list: %s", lb)
	}
	for name, body := range map[string]map[string]any{
		"short detail": {"label": "home", "lat": 1.0, "lng": 1.0, "detail": " ab "},
		"bad label":    {"label": "vacation", "lat": 1.0, "lng": 1.0, "detail": "abcd"},
		"bad lat":      {"label": "home", "lat": 100.0, "lng": 1.0, "detail": "abcd"},
	} {
		if st, bd := e.Do("POST", "/v1/addresses", b, body); st != 422 {
			t.Errorf("%s: %d %v", name, st, bd)
		}
	}
}

func TestAddresses_ListedMostRecentlyUsedFirst(t *testing.T) {
	e := testkit.New(t)
	id, tok := e.User("9876543210")
	e.Exec(`insert into addresses (user_id, label, lat, lng, detail, last_used_at) values
		($1,'home',1,1,'old',now() - interval '2 days'), ($1,'work',1,1,'recent',now()), ($1,'other',1,1,'never',null)`, id)
	_, raw := e.DoRaw("GET", "/v1/addresses", tok, nil)
	if !(strings.Index(raw, "recent") < strings.Index(raw, "old") && strings.Index(raw, "old") < strings.Index(raw, "never")) {
		t.Fatalf("order: %s", raw)
	}
}

func TestAppErrors_Always204AndCapsLengths(t *testing.T) {
	e := testkit.New(t)
	st, _ := e.Do("POST", "/v1/app-errors", "", map[string]any{"error_type": strings.Repeat("x", 100), "context": strings.Repeat("y", 5000), "idempotency_key": "not-a-uuid"})
	if st != 204 {
		t.Fatalf("status %d", st)
	}
	if st, _ := e.Do("POST", "/v1/app-errors", "", `not json`); st != 204 {
		t.Fatalf("malformed status %d", st)
	}
	var et, cx int
	e.Scan(&et, `select length(error_type) from app_errors`)
	e.Scan(&cx, `select length(context) from app_errors`)
	if et != 64 || cx != 2000 {
		t.Fatalf("lengths %d %d", et, cx)
	}
}

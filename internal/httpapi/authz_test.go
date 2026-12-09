package httpapi_test

import (
	"strings"
	"testing"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/testkit"
)

type route struct {
	method, path string // {m} shop, {o} order, {p} product, {u} customer, {d} delivery, {r} rider
	body         any
	byID         bool // addressed by an object id: another shop's object must be 404
}

var merchantRoutes = []route{
	{"PATCH", "/shop", map[string]any{"is_open": true}, false},
	{"GET", "/orders", nil, false},
	{"GET", "/orders/{o}", nil, true},
	{"POST", "/orders/{o}/accept", map[string]any{}, true},
	{"POST", "/orders/{o}/reject", map[string]any{"reason": "valid reason"}, true},
	{"POST", "/orders/{o}/status", map[string]any{"status": "packing"}, true},
	{"POST", "/orders/{o}/assign", map[string]any{"rider_id": "{r}"}, true},
	{"POST", "/orders/{o}/override-delivery", map[string]any{"reason": "valid reason"}, true},
	{"GET", "/riders", nil, false},
	{"GET", "/products", nil, false},
	{"GET", "/products/page", nil, false},
	{"GET", "/products/summary", nil, false},
	{"GET", "/products/{p}", nil, true},
	{"POST", "/products", map[string]any{"category": "c", "name": "n", "price": 1, "unit": "u", "stock_qty": 1}, false},
	{"PATCH", "/products/{p}", map[string]any{"name": "hacked"}, true},
	{"POST", "/products/{p}/stock", map[string]any{"delta": 5}, true},
	{"GET", "/customers", nil, false},
	{"POST", "/customers/{u}/trust", map[string]any{"trust_level": "trusted"}, true},
	{"GET", "/events", nil, false},
}

var riderRoutes = []route{
	{"GET", "/me", nil, false},
	{"POST", "/status", map[string]any{"is_online": true}, false},
	{"POST", "/location", map[string]any{"lat": 1, "lng": 1}, false},
	{"GET", "/deliveries", nil, false},
	{"GET", "/deliveries/{d}", nil, true},
	{"POST", "/deliveries/{d}/accept", nil, true},
	{"POST", "/deliveries/{d}/decline", nil, true},
	{"POST", "/deliveries/{d}/picked-up", nil, true},
	{"POST", "/deliveries/{d}/arrived", nil, true},
	{"POST", "/deliveries/{d}/delivered", map[string]any{"delivery_code": "1234", "cod_collected": true}, true},
	{"POST", "/deliveries/{d}/failed", map[string]any{"reason": "other"}, true},
	{"GET", "/events", nil, false},
}

func TestAuthorization_EveryMerchantAndRiderRouteEnforcesItsBoundary(t *testing.T) {
	e := testkit.New(t)
	a, b := e.Merchant("A"), e.Merchant("B")
	pB := e.Product(b, "B product", "100.00", 10, true)
	_, staffA := e.Member(a, "9000000011", "staff")
	custB, custBTok := e.User("9000000012")
	_, customerOnly := e.User("9000000013")
	riderX, _, tokX := e.Rider("9000000014")
	riderY, _, tokY := e.Rider("9000000015")
	_ = tokY
	// Shop B has an order handed to rider Y.
	_, b1 := e.Do("POST", "/v1/orders", custBTok, map[string]any{"idempotency_key": "7a3b1c9e-0000-4000-8000-0000000000aa", "merchant_id": b, "address": addr,
		"items": []map[string]any{{"product_id": pB, "quantity": 1}}})
	oB := b1["order_id"].(string)
	var dY string
	e.Scan(&dY, `insert into deliveries (order_id, rider_id, cod_amount) values ($1, $2, 100) returning id`, oB, riderY)

	fill := func(s string, mShop string) string {
		return strings.NewReplacer("{m}", mShop, "{o}", oB, "{p}", pB, "{u}", custB, "{d}", dY, "{r}", riderX).Replace(s)
	}
	body := func(v any) any {
		if m, ok := v.(map[string]any); ok {
			if _, has := m["rider_id"]; has {
				return map[string]any{"rider_id": riderX}
			}
		}
		return v
	}
	call := func(tok, method, path string, v any) (int, map[string]any) {
		st, raw := e.DoRaw(method, path, tok, body(v))
		out := map[string]any{}
		_ = jsonUnmarshal(raw, &out)
		return st, out
	}

	for _, r := range merchantRoutes {
		name := r.method + " " + r.path
		// staff of shop A on shop B's routes
		st, out := call(staffA, r.method, fill("/v1/merchant/{m}"+r.path, b), r.body)
		wantErr(t, st, out, 403, "forbidden")
		// shop B's object addressed through shop A
		if r.byID {
			st, out = call(staffA, r.method, fill("/v1/merchant/{m}"+r.path, a), r.body)
			if st != 404 || errCode(t, out) != "not_found" {
				t.Fatalf("%s via other shop: %d %v", name, st, out)
			}
		}
		// customer-only user
		st, out = call(customerOnly, r.method, fill("/v1/merchant/{m}"+r.path, a), r.body)
		wantErr(t, st, out, 403, "forbidden")
		// no token
		st, out = call("", r.method, fill("/v1/merchant/{m}"+r.path, a), r.body)
		wantErr(t, st, out, 401, "unauthorized")
	}
	if st, raw := e.DoRaw("GET", "/v1/merchant/shops", customerOnly, nil); st != 200 || strings.TrimSpace(raw) != "[]" {
		t.Fatalf("shops for customer: %d %s", st, raw)
	}
	if st, out := call("", "GET", "/v1/merchant/shops", nil); st != 401 {
		t.Fatalf("shops unauthenticated: %d %v", st, out)
	}

	for _, r := range riderRoutes {
		name := r.method + " " + r.path
		st, out := call(customerOnly, r.method, fill("/v1/rider"+r.path, a), r.body)
		if st != 403 || errCode(t, out) != "forbidden" {
			t.Fatalf("%s as customer: %d %v", name, st, out)
		}
		st, out = call("", r.method, fill("/v1/rider"+r.path, a), r.body)
		if st != 401 {
			t.Fatalf("%s unauthenticated: %d %v", name, st, out)
		}
		if r.byID { // rider X on rider Y's delivery
			st, out = call(tokX, r.method, fill("/v1/rider"+r.path, a), r.body)
			if st != 404 || errCode(t, out) != "not_found" {
				t.Fatalf("%s as other rider: %d %v", name, st, out)
			}
		}
	}

	// None of the forbidden calls changed shop B.
	if e.Count(`select count(*) from orders where id = $1 and status = 'placed'`, oB) != 1 ||
		e.Count(`select count(*) from products where id = $1 and name = 'B product' and stock_qty = 9`, pB) != 1 ||
		e.Count(`select count(*) from deliveries where id = $1 and status = 'assigned' and rider_id = $2`, dY, riderY) != 1 ||
		e.Count(`select count(*) from products where merchant_id in ($1, $2)`, a, b) != 1 ||
		e.Count(`select count(*) from merchant_customers where user_id = $1 and trust_level = 'unknown'`, custB) != 1 {
		t.Fatal("a rejected request changed data")
	}
}

package httpapi_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/testkit"
)

// fx is one shop with an owner, a customer, a rider and a product costing 100.00 (stock 10).
type fx struct {
	t                  *testing.T
	e                  *testkit.Env
	m, p               string
	owner, cust, rtok  string
	ownerID, custID    string
	riderID, riderUser string
	body               strings.Builder // every merchant/rider response, for the code-leak check
}

func newShop(t *testing.T) *fx {
	e := testkit.New(t)
	f := &fx{t: t, e: e, m: e.Merchant("Shop")}
	f.p = e.Product(f.m, "Rice", "100.00", 10, true)
	f.ownerID, f.owner = e.Member(f.m, "9000000001", "owner")
	f.custID, f.cust = e.User("9000000002")
	f.riderID, f.riderUser, f.rtok = e.Rider("9000000003")
	return f
}

func (f *fx) record(raw string) { f.body.WriteString(raw + "\n") }

// mer calls a merchant route as the owner and returns status and decoded object.
func (f *fx) mer(method, suffix string, body any) (int, map[string]any) {
	f.t.Helper()
	st, raw := f.e.DoRaw(method, "/v1/merchant/"+f.m+suffix, f.owner, body)
	f.record(raw)
	var out map[string]any
	_ = json.Unmarshal([]byte(raw), &out)
	return st, out
}

// rid calls a rider route as the fixture rider.
func (f *fx) rid(method, path string, body any) (int, map[string]any) {
	f.t.Helper()
	return f.ridAs(f.rtok, method, path, body)
}

func (f *fx) ridAs(tok, method, path string, body any) (int, map[string]any) {
	f.t.Helper()
	st, raw := f.e.DoRaw(method, "/v1/rider"+path, tok, body)
	f.record(raw)
	var out map[string]any
	_ = json.Unmarshal([]byte(raw), &out)
	return st, out
}

func (f *fx) list(path, tok string) []map[string]any {
	f.t.Helper()
	st, raw := f.e.DoRaw("GET", path, tok, nil)
	f.record(raw)
	var out []map[string]any
	if st != 200 || json.Unmarshal([]byte(raw), &out) != nil {
		f.t.Fatalf("GET %s: %d %s", path, st, raw)
	}
	return out
}

func (f *fx) bucket(name string) []map[string]any {
	return f.list("/v1/merchant/"+f.m+"/orders?bucket="+name, f.owner)
}

func (f *fx) inBucket(name, oid string) bool {
	for _, o := range f.bucket(name) {
		if o["order_id"] == oid {
			return true
		}
	}
	return false
}

// order places an order of qty units as the fixture customer (it must have no other 'placed' order).
func (f *fx) order(qty int) string { return f.orderBy(f.cust, f.p, qty) }

func (f *fx) orderBy(tok, product string, qty int) string {
	f.t.Helper()
	st, b := f.e.Do("POST", "/v1/orders", tok, orderBody(uuid.NewString(), line{product, qty}))
	if st != 201 {
		f.t.Fatalf("place order: %d %v", st, b)
	}
	return b["order_id"].(string)
}

func (f *fx) ok(st int, b map[string]any, want int) map[string]any {
	f.t.Helper()
	if st != want {
		f.t.Fatalf("status %d, want %d: %v", st, want, b)
	}
	return b
}

func (f *fx) act(oid, action string, body any) map[string]any {
	f.t.Helper()
	st, b := f.mer("POST", "/orders/"+oid+"/"+action, body)
	return f.ok(st, b, 200)
}

// ready accepts the order and marks it ready.
func (f *fx) ready(oid string) {
	if f.e.Count(`select count(*) from orders where id = $1 and status = 'placed'`, oid) == 1 { // trusted customers' orders start accepted
		f.act(oid, "accept", map[string]any{})
	}
	f.act(oid, "status", map[string]any{"status": "ready"})
}

// assign assigns the order to the fixture rider and returns the delivery id.
func (f *fx) assign(oid string) string {
	o := f.act(oid, "assign", map[string]any{"rider_id": f.riderID})
	return o["delivery"].(map[string]any)["delivery_id"].(string)
}

// toArrived takes a fresh order all the way to a delivery in 'arrived'.
func (f *fx) toArrived(oid string) string {
	f.t.Helper()
	f.ready(oid)
	did := f.assign(oid)
	for _, step := range []string{"accept", "picked-up", "arrived"} {
		st, b := f.rid("POST", "/deliveries/"+did+"/"+step, nil)
		f.ok(st, b, 200)
	}
	return did
}

func (f *fx) code(oid string) string {
	var c string
	f.e.Scan(&c, `select delivery_code from orders where id = $1`, oid)
	return c
}

func (f *fx) dstatus(did string) string {
	var s string
	f.e.Scan(&s, `select status from deliveries where id = $1`, did)
	return s
}

func (f *fx) stock() int { return stock(f.e, f.p) }

func str(m map[string]any, path ...string) any {
	var cur any = m
	for _, k := range path {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[k]
	}
	return cur
}

func jsonUnmarshal(raw string, v any) error { return json.Unmarshal([]byte(raw), v) }

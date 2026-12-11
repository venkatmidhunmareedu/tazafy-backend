package httpapi_test

import (
	"testing"

	"github.com/google/uuid"
)

func TestOrderNote_ShopAddsPricedLinesBeforeAccepting(t *testing.T) {
	f := newShop(t) // Rice ₹100, stock 10
	f.e.Exec(`insert into merchant_customers (merchant_id, user_id, trust_level) values ($1, $2, 'trusted')`, f.m, f.custID)
	body := orderBody(uuid.NewString(), line{f.p, 1})
	body["note"] = "1 kg jaggery"
	st, b := f.e.Do("POST", "/v1/orders", f.cust, body)
	if st != 201 || b["status"] != "placed" { // trusted, but the note needs the shop
		t.Fatalf("%d %v", st, b)
	}
	oid := b["order_id"].(string)

	add := map[string]any{"name": "Jaggery, 1 kg", "quantity": 1, "unit_price": 70}
	if st, b := f.mer("POST", "/orders/"+oid+"/items", map[string]any{"name": "x", "quantity": 1, "unit_price": 0}); st != 422 {
		t.Fatalf("free line: %d %v", st, b)
	}
	st, o := f.mer("POST", "/orders/"+oid+"/items", add)
	if st != 200 || o["total"] != 170.0 || o["note"] != "1 kg jaggery" || o["item_count"] != 2.0 {
		t.Fatalf("%d %v", st, o)
	}
	items := o["items"].([]any)
	added := items[1].(map[string]any)
	if added["added"] != true || added["name"] != "Jaggery, 1 kg" || added["product_id"] != added["line_id"] {
		t.Fatalf("%v", added)
	}
	lid := added["line_id"].(string)
	st, o = f.mer("PATCH", "/orders/"+oid+"/items/"+lid, map[string]any{"name": "Jaggery, 1 kg", "quantity": 2, "unit_price": "65.50"})
	if st != 200 || o["total"] != 231.0 {
		t.Fatalf("%d %v", st, o)
	}
	// catalog lines cannot be edited or removed
	rice := items[0].(map[string]any)["line_id"].(string)
	if st, _ := f.mer("DELETE", "/orders/"+oid+"/items/"+rice, nil); st != 404 {
		t.Fatalf("removed a product line: %d", st)
	}
	// the customer sees it; a replay of the same checkout still works with added lines present
	if st, c := f.e.Do("GET", "/v1/orders/"+oid, f.cust, nil); st != 200 || c["total"] != 231.0 || len(c["items"].([]any)) != 2 || c["note"] != "1 kg jaggery" {
		t.Fatalf("%d %v", st, c)
	}
	if st, r := f.e.Do("POST", "/v1/orders", f.cust, body); st != 201 || r["idempotent_replay"] != true {
		t.Fatalf("replay: %d %v", st, r)
	}
	if st, o = f.mer("DELETE", "/orders/"+oid+"/items/"+lid, nil); st != 200 || o["total"] != 100.0 {
		t.Fatalf("%d %v", st, o)
	}
	f.mer("POST", "/orders/"+oid+"/items", add)
	f.act(oid, "accept", map[string]any{})
	// still open while the shop packs, closed once the order is ready
	for _, status := range []string{"accepted", "packing"} {
		if status == "packing" {
			f.act(oid, "status", map[string]any{"status": status})
		}
		if st, o = f.mer("POST", "/orders/"+oid+"/items", add); st != 200 {
			t.Fatalf("%s: %d %v", status, st, o)
		}
	}
	f.act(oid, "status", map[string]any{"status": "ready"})
	st, o = f.mer("POST", "/orders/"+oid+"/items", add)
	wantErr(t, st, o, 409, "invalid_transition")

	// cancelling puts back product stock and ignores added lines
	f.act(oid, "reject", map[string]any{"reason": "test"})
	if got := stock(f.e, f.p); got != 10 {
		t.Fatalf("stock %d", got)
	}
}

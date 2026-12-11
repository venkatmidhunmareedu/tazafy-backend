package httpapi_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func TestDeliveryFee(t *testing.T) {
	metres := 4000
	osrm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"code":"Ok","routes":[{"distance":%d}],"waypoints":[{"distance":0},{"distance":%d}]}`, metres-200, 200)
	}))
	defer osrm.Close()
	f := newShop(t) // Rice ₹100, stock 10
	f.e.Svc.OSRMURL = osrm.URL
	pin := map[string]any{"lat": 17.36, "lng": 80.96}
	quote := func() (int, map[string]any) { return f.e.Do("POST", "/v1/delivery-quote", "", pin) }
	order := func(fee any) map[string]any {
		b := orderBody(uuid.NewString(), line{f.p, 1})
		b["lat"], b["lng"], b["expected_delivery_fee"] = 17.36, 80.96, fee
		return b
	}

	if st, q := quote(); st != 200 || q["enabled"] != false || q["fee"] != 0.0 {
		t.Fatalf("off by default: %d %v", st, q)
	}
	f.e.Exec(`update merchants set lat = 17.346338, lng = 80.961141, delivery_per_km = 10, delivery_base_fee = 5,
		delivery_free_km = 1, delivery_max_km = 8 where id = $1`, f.m)
	if st, q := quote(); st != 200 || q["fee"] != 35.0 || q["distance_km"] != 4.0 { // 5 + 10 x (4 - 1)
		t.Fatalf("%d %v", st, q)
	}
	st, b := f.e.Do("POST", "/v1/orders", f.cust, orderBody(uuid.NewString(), line{f.p, 1}))
	wantErr(t, st, b, 422, "location_required")
	st, b = f.e.Do("POST", "/v1/orders", f.cust, order(20))
	wantErr(t, st, b, 422, "delivery_fee_changed")
	if got := stock(f.e, f.p); got != 10 {
		t.Fatalf("stock %d after refused orders", got)
	}

	body := order(35)
	st, b = f.e.Do("POST", "/v1/orders", f.cust, body)
	if st != 201 || b["total"] != 135.0 || b["delivery_fee"] != 35.0 {
		t.Fatalf("%d %v", st, b)
	}
	// the shop adding a line keeps the fee
	st, o := f.mer("POST", "/orders/"+b["order_id"].(string)+"/items", map[string]any{"name": "Jaggery", "quantity": 1, "unit_price": 70})
	if st != 200 || o["total"] != 205.0 || o["delivery_fee"] != 35.0 {
		t.Fatalf("%d %v", st, o)
	}

	metres = 9000
	st, b = quote()
	wantErr(t, st, b, 422, "out_of_delivery_area")
	if st, r := f.e.Do("POST", "/v1/orders", f.cust, body); st != 201 || r["idempotent_replay"] != true {
		t.Fatalf("replay must not reprice: %d %v", st, r)
	}

	osrm.Close() // straight line (about 1.1 km) x 1.3
	if st, q := quote(); st != 200 || q["distance_km"].(float64) < 1 || q["distance_km"].(float64) > 2.5 {
		t.Fatalf("fallback: %d %v", st, q)
	}
}

func TestShopSetsLocationAndAdminSetsFee(t *testing.T) {
	f := newShop(t)
	st, b := f.mer("PATCH", "/shop", map[string]any{"lat": 17.346338})
	wantErr(t, st, b, 422, "invalid_location")
	st, b = f.mer("PATCH", "/shop", map[string]any{"lat": 17.346338, "lng": 80.961141})
	if st != 200 || b["lat"] != 17.346338 {
		t.Fatalf("%d %v", st, b)
	}
	_, admin := f.e.Admin("9000000009", "admin")
	set := func(maxKm any) (int, map[string]any) {
		return f.e.Do("PATCH", "/v1/admin/shops/"+f.m, admin, map[string]any{"reason": "new rate", "delivery": map[string]any{
			"delivery_per_km": 10, "delivery_base_fee": 5, "delivery_free_km": 2, "delivery_max_km": maxKm, "road_factor": 1.3}})
	}
	st, b = set(1)
	wantErr(t, st, b, 422, "validation_failed")
	if st, b = set(nil); st != 200 || b["delivery_per_km"] != 10.0 || b["delivery_max_km"] != nil || b["lng"] != 80.961141 {
		t.Fatalf("%d %v", st, b)
	}
}

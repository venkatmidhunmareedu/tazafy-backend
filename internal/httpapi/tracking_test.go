package httpapi_test

import "testing"

func TestTracking_OnlyOwnCustomerAndOnlyOnTheWay(t *testing.T) {
	f := newShop(t)
	oid := f.order(1)
	path := "/v1/orders/" + oid + "/tracking"
	active := func(want bool) {
		t.Helper()
		if st, b := f.e.Do("GET", path, f.cust, nil); st != 200 || b["active"] != want {
			t.Fatalf("want active=%v: %d %v", want, st, b)
		}
	}
	f.e.Exec(`update riders set last_lat = 17.35, last_lng = 80.96, last_seen_at = now() where id = $1`, f.riderID)
	f.e.Exec(`insert into deliveries (order_id, rider_id, status) values ($1, $2, 'accepted')`, oid, f.riderID)
	active(false) // not picked up yet
	f.e.Exec(`update deliveries set status = 'picked_up' where order_id = $1`, oid)
	active(true)
	if st, b := f.e.Do("GET", path, f.owner, nil); st != 404 {
		t.Fatalf("another user saw the rider: %d %v", st, b)
	}
	f.e.Exec(`update riders set last_seen_at = now() - interval '10 minutes' where id = $1`, f.riderID)
	active(false) // stale position
	f.e.Exec(`update riders set last_seen_at = now() where id = $1`, f.riderID)
	f.e.Exec(`update deliveries set status = 'delivered' where order_id = $1`, oid)
	active(false)
}

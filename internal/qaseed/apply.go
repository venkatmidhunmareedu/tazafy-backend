package qaseed

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/admin"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/service"
)

type orderSpec struct {
	Num                      int
	Cust                     Account
	Status                   string
	Items                    []item
	Age                      time.Duration // created this long ago
	Accepted, Packing, Ready time.Duration // offsets after creation; 0 = not set
	Cancelled                time.Duration
	Delivery                 *deliverySpec
}

// deliverySpec offsets are measured from the order's creation. 0 = not set.
type deliverySpec struct {
	Rider                                 Account
	Status                                string
	Assigned, Accepted, PickedUp, Arrived time.Duration
	Delivered, Failed                     time.Duration
	FailureReason                         string
}

func m(n int) time.Duration { return time.Duration(n) * time.Minute }

// apply inserts every fixture. tx is already tagged app 'cli', role 'system'.
func apply(ctx context.Context, tx pgx.Tx, now time.Time) error {
	if err := admin.MakeAdmin(ctx, tx, PlatformOwner.Phone, PlatformOwner.Name, "owner", PlatformOwner.Password); err != nil {
		return err
	}
	if err := admin.MakeAdmin(ctx, tx, PlatformAdmin.Phone, PlatformAdmin.Name, "admin", PlatformAdmin.Password); err != nil {
		return err
	}
	main, err := admin.CreateMerchant(ctx, tx, ShopMain)
	if err != nil {
		return err
	}
	two, err := admin.CreateMerchant(ctx, tx, ShopTwo)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update merchants set is_open = true, cod_cap_unknown = 500, min_order_amount = 0, next_order_number = 11 where id = $1`, main); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update merchants set is_open = false, cod_cap_unknown = 500, min_order_amount = 0 where id = $1`, two); err != nil {
		return err
	}
	for _, id := range []string{main, two} {
		if err := admin.CreateStaff(ctx, tx, ShopOwner.Phone, ShopOwner.Name, id, "owner", ShopOwner.Password); err != nil {
			return err
		}
	}
	if err := admin.CreateStaff(ctx, tx, ShopStaff.Phone, ShopStaff.Name, main, "staff", ShopStaff.Password); err != nil {
		return err
	}
	for _, r := range []Account{RiderOne, RiderTwo, RiderOff} {
		if err := admin.CreateRider(ctx, tx, r.Phone, r.Name, r.Password); err != nil {
			return err
		}
		online := r != RiderOff
		if _, err := tx.Exec(ctx, `update riders set is_online = $2, last_lat = case when $2 then 12.9716::float8 end, last_lng = case when $2 then 77.5946::float8 end,
			last_seen_at = case when $2 then $3::timestamptz end where user_id = (select id from users where phone = $1)`, r.Phone, online, now); err != nil {
			return err
		}
	}

	// Customers, one address each, trust state at Tazafy Store.
	custID := map[string]string{}
	for _, c := range []struct {
		a       Account
		addr    address
		trust   string
		strikes int
	}{{CustAsha, ashaAddr, "unknown", 1}, {CustRavi, raviAddr, "blocked", 0}} {
		var id string
		if err := tx.QueryRow(ctx, `insert into users (phone, name) values ($1, $2) returning id`, c.a.Phone, c.a.Name).Scan(&id); err != nil {
			return err
		}
		custID[c.a.Phone] = id
		if _, err := tx.Exec(ctx, `insert into addresses (user_id, label, lat, lng, detail) values ($1, $2, $3, $4, $5)`, id, c.addr.Label, c.addr.Lat, c.addr.Lng, c.addr.Detail); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into merchant_customers (merchant_id, user_id, trust_level, strikes) values ($1, $2, $3, $4)`, main, id, c.trust, c.strikes); err != nil {
			return err
		}
	}

	prodID := make([]string, len(products))
	for i, p := range products {
		if err := tx.QueryRow(ctx, `insert into products (merchant_id, category, name, price, unit, stock_qty) values ($1, $2, $3, $4, $5, $6) returning id`,
			main, p.Category, p.Name, p.Price, p.Unit, p.Stock).Scan(&prodID[i]); err != nil {
			return err
		}
	}

	// "Delivered today" must stay inside today (IST) even early in the day, so scale the chain to the time elapsed.
	n := now.In(service.IST)
	dayStart := time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, service.IST)
	u := now.Sub(dayStart) / 12
	if u > 30*time.Minute {
		u = 30 * time.Minute
	}
	todayAge := 4 * u
	yesterdayAge := now.Sub(dayStart.Add(-6 * time.Hour)) // yesterday 18:00 IST

	specs := []orderSpec{
		{Num: 1, Cust: CustAsha, Status: "ready", Items: []item{{0, 2}, {1, 1}}, Age: todayAge,
			Accepted: u / 5, Packing: u / 2, Ready: u,
			Delivery: &deliverySpec{Rider: RiderOne, Status: "delivered", Assigned: u, Accepted: u + u/4, PickedUp: u * 3 / 2, Arrived: 2 * u, Delivered: 2*u + u/2}},
		{Num: 2, Cust: CustRavi, Status: "ready", Items: []item{{4, 1}, {5, 2}}, Age: yesterdayAge,
			Accepted: m(2), Packing: m(10), Ready: m(20),
			Delivery: &deliverySpec{Rider: RiderTwo, Status: "delivered", Assigned: m(20), Accepted: m(22), PickedUp: m(30), Arrived: m(45), Delivered: m(50)}},
		{Num: 3, Cust: CustAsha, Status: "cancelled", Items: []item{{2, 1}}, Age: m(300), Cancelled: m(4)},
		{Num: 4, Cust: CustAsha, Status: "ready", Items: []item{{0, 1}, {4, 1}}, Age: m(200),
			Accepted: m(2), Packing: m(8), Ready: m(15),
			Delivery: &deliverySpec{Rider: RiderOne, Status: "failed", Assigned: m(15), Accepted: m(17), PickedUp: m(25), Arrived: m(40), Failed: m(45), FailureReason: "refused"}},
		{Num: 5, Cust: CustRavi, Status: "ready", Items: []item{{1, 2}}, Age: m(25),
			Accepted: m(2), Packing: m(6), Ready: m(15),
			Delivery: &deliverySpec{Rider: RiderOne, Status: "assigned", Assigned: m(17)}},
		{Num: 6, Cust: CustAsha, Status: "ready", Items: []item{{0, 3}, {5, 1}}, Age: m(40),
			Accepted: m(2), Packing: m(8), Ready: m(15),
			Delivery: &deliverySpec{Rider: RiderOne, Status: "picked_up", Assigned: m(16), Accepted: m(18), PickedUp: m(28)}},
		{Num: 7, Cust: CustRavi, Status: "ready", Items: []item{{4, 1}}, Age: m(60),
			Accepted: m(2), Packing: m(5), Ready: m(15),
			Delivery: &deliverySpec{Rider: RiderTwo, Status: "arrived", Assigned: m(16), Accepted: m(20), PickedUp: m(25), Arrived: m(38)}},
		{Num: 8, Cust: CustAsha, Status: "placed", Items: []item{{0, 1}, {1, 1}}, Age: m(30)},
		{Num: 9, Cust: CustRavi, Status: "ready", Items: []item{{5, 3}}, Age: m(15), Accepted: m(1), Packing: m(3), Ready: m(9)},
		{Num: 10, Cust: CustAsha, Status: "packing", Items: []item{{0, 1}, {2, 1}}, Age: m(12), Accepted: m(2), Packing: m(7)},
	}
	for _, o := range specs {
		if err := insertOrder(ctx, tx, now, main, custID[o.Cust.Phone], prodID, o); err != nil {
			return fmt.Errorf("order #%d: %w", o.Num, err)
		}
	}
	return insertEvents(ctx, tx, now, main)
}

func insertOrder(ctx context.Context, tx pgx.Tx, now time.Time, merchant, cust string, prodID []string, o orderSpec) error {
	addr := ashaAddr
	if o.Cust.Phone == CustRavi.Phone {
		addr = raviAddr
	}
	total := 0
	for _, it := range o.Items {
		total += products[it.Product].Price * it.Qty
	}
	created := now.Add(-o.Age)
	at := func(d time.Duration) *time.Time {
		if d == 0 {
			return nil
		}
		t := created.Add(d)
		return &t
	}
	var cancelReason *string
	if o.Status == "cancelled" {
		r := "customer_request"
		cancelReason = &r
	}
	var id string
	err := tx.QueryRow(ctx, `insert into orders (merchant_id, order_number, customer_id, idempotency_key, customer_name, customer_phone, address,
		status, delivery_code, total_amount, cancel_reason, delivery_lat, delivery_lng, created_at, accepted_at, packing_at, ready_at, cancelled_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18) returning id`,
		merchant, o.Num, cust, fmt.Sprintf("00000000-0000-4000-8000-%012d", o.Num), o.Cust.Name, o.Cust.Phone, addr.Detail,
		o.Status, fmt.Sprintf("%04d", 1000+o.Num*7), total, cancelReason, addr.Lat, addr.Lng,
		created, at(o.Accepted), at(o.Packing), at(o.Ready), at(o.Cancelled)).Scan(&id)
	if err != nil {
		return err
	}
	for _, it := range o.Items {
		if _, err := tx.Exec(ctx, `insert into order_items (order_id, product_id, quantity, unit_price) values ($1, $2, $3, $4)`,
			id, prodID[it.Product], it.Qty, products[it.Product].Price); err != nil {
			return err
		}
	}
	d := o.Delivery
	if d == nil {
		return nil
	}
	var reason *string
	if d.FailureReason != "" {
		reason = &d.FailureReason
	}
	var verified, collected *time.Time
	if d.Status == "delivered" {
		verified, collected = at(d.Delivered), at(d.Delivered)
	}
	_, err = tx.Exec(ctx, `insert into deliveries (order_id, rider_id, status, failure_reason, cod_amount, assigned_at, accepted_at, picked_up_at, arrived_at,
		code_verified_at, delivered_at, cod_collected_at, failed_at)
		values ($1, (select r.id from riders r join users u on u.id = r.user_id where u.phone = $2), $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		id, d.Rider.Phone, d.Status, reason, total, created.Add(d.Assigned), at(d.Accepted), at(d.PickedUp), at(d.Arrived),
		verified, at(d.Delivered), collected, at(d.Failed))
	return err
}

// insertEvents adds a few named activity events (the change rows come from the triggers) so the feed is not empty.
func insertEvents(ctx context.Context, tx pgx.Tx, now time.Time, merchant string) error {
	id := func(phone string) (string, error) {
		var s string
		err := tx.QueryRow(ctx, `select id from users where phone = $1`, phone).Scan(&s)
		return s, err
	}
	ownerID, err := id(ShopOwner.Phone)
	if err != nil {
		return err
	}
	adminID, err := id(PlatformOwner.Phone)
	if err != nil {
		return err
	}
	ev := func(ago time.Duration, action, role, app, actor, mid, etype, eid, summary, meta string) error {
		_, err := tx.Exec(ctx, `insert into activity_log (kind, action, at, actor_user_id, actor_role, app, merchant_id, entity_type, entity_id, summary, meta)
			values ('event', $1, $2, nullif($3, '')::uuid, nullif($4, ''), $5, nullif($6, '')::uuid, $7, nullif($8, ''), $9, $10::jsonb)`,
			action, now.Add(-ago), actor, role, app, mid, etype, eid, summary, meta)
		return err
	}
	if err := ev(m(90), "auth.login_succeeded", "shop_owner", "merchant", ownerID, "", "user", ownerID,
		fmt.Sprintf("%s signed in (%s)", ShopOwner.Name, service.MaskPhone(ShopOwner.Phone)),
		fmt.Sprintf(`{"phone":%q,"app":"merchant","method":"password"}`, ShopOwner.Phone)); err != nil {
		return err
	}
	if err := ev(m(45), "auth.login_failed", "", "admin", "", "", "user", "",
		fmt.Sprintf("Failed sign-in for %s", service.MaskPhone(PlatformOwner.Phone)),
		fmt.Sprintf(`{"phone":%q,"app":"admin","reason":"invalid_credentials"}`, PlatformOwner.Phone)); err != nil {
		return err
	}
	if err := ev(m(20), "auth.login_succeeded", "platform_owner", "admin", adminID, "", "user", adminID,
		fmt.Sprintf("%s signed in (%s)", PlatformOwner.Name, service.MaskPhone(PlatformOwner.Phone)),
		fmt.Sprintf(`{"phone":%q,"app":"admin","method":"password"}`, PlatformOwner.Phone)); err != nil {
		return err
	}
	return ev(m(8), "delivery.assigned", "shop_staff", "merchant", "", merchant, "order", "5",
		"Order #5 assigned to "+RiderOne.Name, `{"order_number":5}`)
}

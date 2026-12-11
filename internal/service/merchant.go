package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/realtime"
)

var (
	errForbidden  = fail(http.StatusForbidden, "forbidden", "You do not have access to this.")
	errTransition = fail(http.StatusConflict, "invalid_transition", "This action is not allowed in the current state.")
	moneyRe       = regexp.MustCompile(`^[0-9]{1,8}(\.[0-9]{1,2})?$`)
)

func invalid(msg string) *Error {
	return fail(http.StatusUnprocessableEntity, "validation_failed", msg)
}

// reasonOf validates a 3-200 character free-text reason.
func reasonOf(s string) (string, error) {
	s, n := trimLen(s)
	if n < 3 || n > 200 {
		return "", invalid("reason must be 3 to 200 characters.")
	}
	return s, nil
}

type Shop struct {
	MerchantID     string      `json:"merchant_id"`
	Name           string      `json:"name"`
	IsOpen         bool        `json:"is_open"`
	CODCapUnknown  json.Number `json:"cod_cap_unknown"`
	MinOrderAmount json.Number `json:"min_order_amount"`
	Role           string      `json:"role"`
	Lat            *float64    `json:"lat"` // where deliveries are measured from
	Lng            *float64    `json:"lng"`
}

const shopSQL = `select m.id, m.name, m.is_open, m.cod_cap_unknown::text, m.min_order_amount::text, mm.role, m.lat, m.lng
	from merchant_members mm join merchants m on m.id = mm.merchant_id where mm.user_id = $1`

func (s *Service) Shops(ctx context.Context, user string) ([]Shop, error) {
	rows, err := s.Pool.Query(ctx, shopSQL+` order by m.created_at, m.id`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Shop{}
	for rows.Next() {
		var sh Shop
		if err := rows.Scan(&sh.MerchantID, &sh.Name, &sh.IsOpen, &sh.CODCapUnknown, &sh.MinOrderAmount, &sh.Role, &sh.Lat, &sh.Lng); err != nil {
			return nil, err
		}
		out = append(out, sh)
	}
	return out, rows.Err()
}

// RequireMember returns the user's role in merchant ("owner" or "staff"), or errForbidden for non-members.
func (s *Service) RequireMember(ctx context.Context, user, merchant string) (string, error) {
	var role string
	err := s.Pool.QueryRow(ctx, `select role from merchant_members where user_id = $1 and merchant_id = $2`, user, merchant).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errForbidden
	}
	return role, err
}

type ShopPatch struct {
	IsOpen         *bool        `json:"is_open"`
	CODCapUnknown  *json.Number `json:"cod_cap_unknown"`
	MinOrderAmount *json.Number `json:"min_order_amount"`
	Lat            *float64     `json:"lat"`
	Lng            *float64     `json:"lng"`
}

// money validates an optional amount and returns it as text (nil when absent).
func money(field string, n *json.Number) (*string, error) {
	if n == nil {
		return nil, nil
	}
	if !moneyRe.MatchString(n.String()) {
		return nil, invalid(field + " must be a non-negative amount with at most 2 decimals.")
	}
	v := n.String()
	return &v, nil
}

func (s *Service) PatchShop(ctx context.Context, user, merchant string, in ShopPatch) (*Shop, error) {
	if in.IsOpen == nil && in.CODCapUnknown == nil && in.MinOrderAmount == nil && in.Lat == nil && in.Lng == nil {
		return nil, invalid("Nothing to update.")
	}
	if !validPoint(in.Lat, in.Lng) {
		return nil, errInvalidPoint
	}
	cap, err := money("cod_cap_unknown", in.CODCapUnknown)
	if err != nil {
		return nil, err
	}
	minOrder, err := money("min_order_amount", in.MinOrderAmount)
	if err != nil {
		return nil, err
	}
	err = s.tx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update merchants set is_open = coalesce($2, is_open), cod_cap_unknown = coalesce($3::text::numeric, cod_cap_unknown),
			min_order_amount = coalesce($4::text::numeric, min_order_amount), lat = coalesce($5, lat), lng = coalesce($6, lng) where id = $1`,
			merchant, in.IsOpen, cap, minOrder, in.Lat, in.Lng)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.catalogChangedNow(ctx, merchant)
	var sh Shop
	err = s.Pool.QueryRow(ctx, shopSQL+` and m.id = $2`, user, merchant).Scan(&sh.MerchantID, &sh.Name, &sh.IsOpen, &sh.CODCapUnknown, &sh.MinOrderAmount, &sh.Role, &sh.Lat, &sh.Lng)
	return &sh, err
}

type RiderRef struct {
	RiderID  string `json:"rider_id"`
	Name     string `json:"name"`
	Phone    string `json:"phone"`
	IsOnline bool   `json:"is_online"`
}

func (s *Service) MerchantRiders(ctx context.Context) ([]RiderRef, error) {
	rows, err := s.Pool.Query(ctx, `select r.id, u.name, u.phone, r.is_online from riders r join users u on u.id = r.user_id
		where u.blocked_at is null and r.disabled_at is null order by u.name, r.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RiderRef{}
	for rows.Next() {
		var r RiderRef
		if err := rows.Scan(&r.RiderID, &r.Name, &r.Phone, &r.IsOnline); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type MerchantCustomer struct {
	UserID     string `json:"user_id"`
	Name       string `json:"name"`
	Phone      string `json:"phone"`
	TrustLevel string `json:"trust_level"`
	Strikes    int    `json:"strikes"`
}

type MerchantDelivery struct {
	DeliveryID    string      `json:"delivery_id"`
	Status        string      `json:"status"`
	Rider         *RiderRef   `json:"rider"`
	FailureReason *string     `json:"failure_reason"`
	CODAmountJSON json.Number `json:"cod_amount"`
	CODCollected  bool        `json:"cod_collected"`
	AssignedAt    time.Time   `json:"assigned_at"`
	PickedUpAt    *time.Time  `json:"picked_up_at"`
	DeliveredAt   *time.Time  `json:"delivered_at"`
}

type MerchantOrder struct {
	OrderID      string            `json:"order_id"`
	OrderNumber  int               `json:"order_number"`
	Status       string            `json:"status"`
	CreatedAt    time.Time         `json:"created_at"`
	Total        json.Number       `json:"total"`
	ItemCount    int               `json:"item_count"`
	Items        []OrderLine       `json:"items"`
	Customer     MerchantCustomer  `json:"customer"`
	Address      string            `json:"address"`
	Lat          *float64          `json:"lat"`
	Lng          *float64          `json:"lng"`
	CancelReason *string           `json:"cancel_reason"`
	Note         *string           `json:"note"`
	Delivery     *MerchantDelivery `json:"delivery"`
	DeliveryFee  json.Number       `json:"delivery_fee"`
	DistanceKm   *float64          `json:"delivery_distance_km"`
}

const moSQL = `select o.id, o.order_number, o.status, o.created_at, o.total_amount::text, o.customer_id, o.customer_name, o.customer_phone,
		o.address, o.delivery_lat, o.delivery_lng, o.cancel_reason, coalesce(mc.trust_level, 'unknown'), coalesce(mc.strikes, 0),
		d.id, d.status, r.id, ru.name, ru.phone, r.is_online, d.failure_reason, d.cod_amount::text, coalesce(d.cod_collected_at is not null, false),
		d.assigned_at, d.picked_up_at, d.delivered_at, o.note, o.delivery_fee::text, o.delivery_distance_km
	from orders o
	left join merchant_customers mc on mc.merchant_id = o.merchant_id and mc.user_id = o.customer_id
	left join deliveries d on d.order_id = o.id
	left join riders r on r.id = d.rider_id
	left join users ru on ru.id = r.user_id `

// queryMerchantOrders runs moSQL + tail (where/order/limit) and attaches items.
func (s *Service) queryMerchantOrders(ctx context.Context, tail string, args ...any) ([]MerchantOrder, error) {
	rows, err := s.Pool.Query(ctx, moSQL+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MerchantOrder{}
	var ids []string
	for rows.Next() {
		var o MerchantOrder
		var did, dstatus, rid, rname, rphone, cod *string
		var online *bool
		var assigned *time.Time
		var d MerchantDelivery
		if err := rows.Scan(&o.OrderID, &o.OrderNumber, &o.Status, &o.CreatedAt, &o.Total, &o.Customer.UserID, &o.Customer.Name, &o.Customer.Phone,
			&o.Address, &o.Lat, &o.Lng, &o.CancelReason, &o.Customer.TrustLevel, &o.Customer.Strikes,
			&did, &dstatus, &rid, &rname, &rphone, &online, &d.FailureReason, &cod, &d.CODCollected,
			&assigned, &d.PickedUpAt, &d.DeliveredAt, &o.Note, &o.DeliveryFee, &o.DistanceKm); err != nil {
			return nil, err
		}
		if did != nil {
			d.DeliveryID, d.Status, d.CODAmountJSON, d.AssignedAt = *did, *dstatus, json.Number(*cod), *assigned
			if rid != nil {
				d.Rider = &RiderRef{RiderID: *rid, Name: *rname, Phone: *rphone, IsOnline: *online}
			}
			o.Delivery = &d
		}
		out = append(out, o)
		ids = append(ids, o.OrderID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	items, err := s.loadItems(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Items = items[out[i].OrderID]
		if out[i].Items == nil {
			out[i].Items = []OrderLine{}
		}
		for _, l := range out[i].Items {
			out[i].ItemCount += l.Quantity
		}
	}
	return out, nil
}

// loadItems returns the lines of each order id.
func (s *Service) loadItems(ctx context.Context, orderIDs []string) (map[string][]OrderLine, error) {
	rows, err := s.Pool.Query(ctx, `select oi.order_id, coalesce(oi.product_id, oi.id), oi.id, oi.product_id is null, coalesce(p.name, oi.name), coalesce(p.unit, ''),
		oi.quantity, oi.unit_price::text
		from order_items oi left join products p on p.id = oi.product_id where oi.order_id = any($1::uuid[]) order by (p.id is null), p.name, oi.id`, orderIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string][]OrderLine{}
	for rows.Next() {
		var oid string
		var l OrderLine
		if err := rows.Scan(&oid, &l.ProductID, &l.LineID, &l.Added, &l.Name, &l.Unit, &l.Quantity, &l.UnitPrice); err != nil {
			return nil, err
		}
		m[oid] = append(m[oid], l)
	}
	return m, rows.Err()
}

var buckets = map[string]string{
	"new":       `o.status = 'placed'`,
	"preparing": `o.status in ('accepted', 'packing')`,
	"ready":     `o.status = 'ready' and (d.id is null or d.status = 'declined')`,
	"out":       `d.status in ('assigned', 'accepted', 'picked_up', 'arrived')`,
	"done":      `(d.status in ('delivered', 'failed', 'cancelled') or o.status = 'cancelled')`,
}

// ListMerchantOrders lists a shop's orders newest first. bucket "" means all.
func (s *Service) ListMerchantOrders(ctx context.Context, merchant, bucket string, limit int, before *time.Time) ([]MerchantOrder, error) {
	cond := "true"
	if bucket != "" {
		var ok bool
		if cond, ok = buckets[bucket]; !ok {
			return nil, invalid("bucket must be one of new, preparing, ready, out, done.")
		}
	}
	return s.queryMerchantOrders(ctx, `where o.merchant_id = $1 and `+cond+` and ($2::timestamptz is null or o.created_at < $2)
		order by o.created_at desc, o.id desc limit $3`, merchant, before, limit)
}

func (s *Service) GetMerchantOrder(ctx context.Context, merchant, orderID string) (*MerchantOrder, error) {
	os, err := s.queryMerchantOrders(ctx, `where o.merchant_id = $1 and o.id = $2`, merchant, orderID)
	if err != nil {
		return nil, err
	}
	if len(os) == 0 {
		return nil, errMissing
	}
	return &os[0], nil
}

// merchantAction locks the shop's order (and delivery), runs fn, commits and returns the fresh order.
func (s *Service) merchantAction(ctx context.Context, merchant, orderID string, fn func(tx pgx.Tx, o *orderLock) error) (*MerchantOrder, error) {
	err := s.tx(ctx, func(tx pgx.Tx) error {
		o, err := lockOrder(ctx, tx, orderID, merchant)
		if err != nil {
			return err
		}
		return fn(tx, o)
	})
	if err != nil {
		return nil, err
	}
	return s.GetMerchantOrder(ctx, merchant, orderID)
}

func (s *Service) orderEvent(ctx context.Context, tx pgx.Tx, o *orderLock) error {
	return s.notify(ctx, tx, realtime.Event{Event: "order_updated", MerchantID: o.merchant, OrderID: o.id, OrderNumber: o.number, CustomerID: o.customer})
}

type AcceptInput struct {
	TrustCustomer bool `json:"trust_customer"`
}

func (s *Service) AcceptOrder(ctx context.Context, _, merchant, orderID string, in AcceptInput) (*MerchantOrder, error) {
	return s.merchantAction(ctx, merchant, orderID, func(tx pgx.Tx, o *orderLock) error {
		if o.status != "placed" {
			return errTransition
		}
		if _, err := tx.Exec(ctx, `update orders set status = 'accepted', accepted_at = now() where id = $1`, o.id); err != nil {
			return err
		}
		if in.TrustCustomer {
			if _, err := tx.Exec(ctx, `update merchant_customers set trust_level = 'trusted', trusted_at = now()
				where merchant_id = $1 and user_id = $2 and trust_level <> 'blocked'`, o.merchant, o.customer); err != nil {
				return err
			}
		}
		return s.orderEvent(ctx, tx, o)
	})
}

type ReasonInput struct {
	Reason string `json:"reason"`
}

func (s *Service) RejectOrder(ctx context.Context, _, merchant, orderID string, in ReasonInput) (*MerchantOrder, error) {
	reason, err := reasonOf(in.Reason)
	if err != nil {
		return nil, err
	}
	return s.merchantAction(ctx, merchant, orderID, func(tx pgx.Tx, o *orderLock) error {
		err := s.cancelLocked(ctx, tx, o, "merchant: "+reason, "placed", "accepted", "packing", "ready")
		if errors.Is(err, errNotCancelable) {
			return errTransition
		}
		return err
	})
}

type StatusInput struct {
	Status string `json:"status"`
}

func (s *Service) SetOrderStatus(ctx context.Context, _, merchant, orderID string, in StatusInput) (*MerchantOrder, error) {
	from := map[string][]string{"packing": {"accepted"}, "ready": {"accepted", "packing"}}[in.Status]
	if from == nil {
		return nil, invalid("status must be packing or ready.")
	}
	return s.merchantAction(ctx, merchant, orderID, func(tx pgx.Tx, o *orderLock) error {
		if !slices.Contains(from, o.status) {
			return errTransition
		}
		if _, err := tx.Exec(ctx, `update orders set status = $2::text,
			packing_at = case when $2::text = 'packing' then now() else packing_at end,
			ready_at = case when $2::text = 'ready' then now() else ready_at end where id = $1`, o.id, in.Status); err != nil {
			return err
		}
		return s.orderEvent(ctx, tx, o)
	})
}

type AssignInput struct {
	RiderID string `json:"rider_id"`
}

func (s *Service) AssignOrder(ctx context.Context, _, merchant, orderID string, in AssignInput) (*MerchantOrder, error) {
	if _, err := uuid.Parse(in.RiderID); err != nil {
		return nil, errMissing
	}
	return s.merchantAction(ctx, merchant, orderID, func(tx pgx.Tx, o *orderLock) error {
		_, err := s.assignLocked(ctx, tx, o, in.RiderID, false)
		return err
	})
}

// assignLocked puts a locked 'ready' order on a rider: it updates the order's one delivery row (or inserts it) and
// notifies the new rider, the shop and the rider who lost it. A delivery may be reassigned while 'assigned' or
// 'declined' (and 'accepted' when allowAccepted: admins). Returns the delivery id.
func (s *Service) assignLocked(ctx context.Context, tx pgx.Tx, o *orderLock, riderID string, allowAccepted bool) (string, error) {
	if o.status != "ready" || (o.d != nil && o.d.status != "assigned" && o.d.status != "declined" && !(allowAccepted && o.d.status == "accepted")) {
		return "", errTransition
	}
	var newUser string
	err := tx.QueryRow(ctx, `select r.user_id from riders r join users u on u.id = r.user_id where r.id = $1 and u.blocked_at is null and r.disabled_at is null`, riderID).Scan(&newUser)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errMissing
	}
	if err != nil {
		return "", err
	}
	var oldUser string
	var did string
	if o.d == nil {
		err = tx.QueryRow(ctx, `insert into deliveries (order_id, rider_id, cod_amount) select id, $2, total_amount from orders where id = $1 returning id`, o.id, riderID).Scan(&did)
	} else {
		did = o.d.id
		if o.d.riderID != nil && *o.d.riderID != riderID {
			if err := tx.QueryRow(ctx, `select user_id from riders where id = $1`, *o.d.riderID).Scan(&oldUser); err != nil {
				return "", err
			}
		}
		_, err = tx.Exec(ctx, `update deliveries set rider_id = $2, status = 'assigned', assigned_at = now(), accepted_at = null, declined_at = null where id = $1`, did, riderID)
	}
	if err != nil {
		return "", err
	}
	evs := []realtime.Event{{Event: "delivery_assigned", RiderUserID: newUser}, {Event: "delivery_updated"}} // rider, then merchant devices
	if oldUser != "" {
		evs = append(evs, realtime.Event{Event: "delivery_updated", RiderUserID: oldUser}) // the rider who lost it
	}
	for _, e := range evs {
		e.MerchantID, e.OrderID, e.OrderNumber, e.DeliveryID = o.merchant, o.id, o.number, did
		// The customer gets one copy, from the shop's event; not a second one with the rider who lost the delivery.
		if oldUser == "" || e.RiderUserID != oldUser {
			e.CustomerID = o.customer
		}
		if err := s.notify(ctx, tx, e); err != nil {
			return "", err
		}
	}
	return did, nil
}

func (s *Service) OverrideDelivery(ctx context.Context, actor, merchant, orderID string, in ReasonInput) (*MerchantOrder, error) {
	reason, err := reasonOf(in.Reason)
	if err != nil {
		return nil, err
	}
	return s.merchantAction(ctx, merchant, orderID, func(tx pgx.Tx, o *orderLock) error {
		if o.d == nil || (o.d.status != "picked_up" && o.d.status != "arrived") {
			return errTransition
		}
		return s.overrideLocked(ctx, tx, o, actor, reason)
	})
}

// overrideLocked completes a locked delivery without the customer's code (cash confirmed) and notifies the rider.
func (s *Service) overrideLocked(ctx context.Context, tx pgx.Tx, o *orderLock, actor, reason string) error {
	if _, err := tx.Exec(ctx, `update deliveries set status = 'delivered', delivered_at = now(), cod_collected_at = now(),
		override_reason = $2, overridden_by = $3 where id = $1`, o.d.id, reason, actor); err != nil {
		return err
	}
	var user string
	if err := tx.QueryRow(ctx, `select user_id from riders where id = $1`, *o.d.riderID).Scan(&user); err != nil {
		return err
	}
	return s.notify(ctx, tx, realtime.Event{Event: "delivery_updated", MerchantID: o.merchant, OrderID: o.id, OrderNumber: o.number, DeliveryID: o.d.id, RiderUserID: user, CustomerID: o.customer})
}

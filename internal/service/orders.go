package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/realtime"
)

type PlaceItem struct {
	ProductID uuid.UUID
	Quantity  int
}

type PlaceInput struct {
	UserID         string
	IdempotencyKey uuid.UUID
	MerchantID     string // empty: earliest merchant
	CustomerName   string // empty: the user's name
	Address        string
	Lat, Lng       *float64
	Items          []PlaceItem
	Note           string   // extras the shop should price by phone
	ExpectedFee    *float64 // the delivery fee the customer was shown

	quote    *DeliveryQuote // set by PlaceOrder
	quoteErr error          // reported only if this is not a replay
}

type ResultItem struct {
	ProductID string      `json:"product_id"`
	Quantity  int         `json:"quantity"`
	UnitPrice json.Number `json:"unit_price"`
}

type PlaceResult struct {
	OrderID          string       `json:"order_id"`
	OrderNumber      int          `json:"order_number"`
	Status           string       `json:"status"`
	Items            []ResultItem `json:"items"`
	Total            json.Number  `json:"total"`
	ETAMinutes       int          `json:"eta_minutes"`
	DeliveryFee      json.Number  `json:"delivery_fee"`
	DistanceKm       *float64     `json:"delivery_distance_km"`
	IdempotentReplay bool         `json:"idempotent_replay"`
}

var (
	errIdemConflict  = fail(http.StatusConflict, "idempotency_conflict", "This idempotency key belongs to another account.")
	errInvalidAddr   = fail(http.StatusUnprocessableEntity, "invalid_address", "Address must be at least 10 characters.")
	errEmptyItems    = fail(http.StatusUnprocessableEntity, "empty_items", "Add at least one item.")
	errTooManyItems  = fail(http.StatusUnprocessableEntity, "too_many_items", "Too many items in one order.")
	errInvalidQty    = fail(http.StatusUnprocessableEntity, "invalid_quantity", "Quantity must be between 1 and 50.")
	errInvalidPoint  = fail(http.StatusUnprocessableEntity, "invalid_location", "lat and lng must both be given and in range.")
	errShopClosed    = fail(http.StatusConflict, "shop_closed", "The shop is closed right now.")
	errBlockedAtShop = fail(http.StatusForbidden, "customer_blocked", "This shop cannot take your orders.")
	errOpenOrder     = fail(http.StatusConflict, "open_order_exists", "You already have an order waiting for the shop to accept it.")
	errNoProduct     = fail(http.StatusNotFound, "product_not_found", "An item is not available.")
	errNoStock       = fail(http.StatusConflict, "out_of_stock", "An item is out of stock.")
	errNotCancelable = fail(http.StatusConflict, "not_cancellable", "This order can no longer be cancelled.")
)

// PlaceOrder runs the whole checkout in one transaction; any failure rolls everything back.
func (s *Service) PlaceOrder(ctx context.Context, in PlaceInput) (*PlaceResult, error) {
	var res *PlaceResult
	var err error
	// Priced before the transaction: no HTTP call while rows are locked.
	in.quote, in.quoteErr = s.DeliveryQuote(ctx, in.MerchantID, in.Lat, in.Lng)
	for range 2 {
		err = s.tx(ctx, func(tx pgx.Tx) (e error) { res, e = s.placeTx(ctx, tx, in); return })
		// A concurrent retry with the same key won the insert race; the second pass sees it as a replay.
		if !isUnique(err, "orders_idempotency_key_key") {
			break
		}
	}
	if err != nil {
		return nil, err
	}
	return res, nil
}

func (s *Service) placeTx(ctx context.Context, tx pgx.Tx, in PlaceInput) (*PlaceResult, error) {
	key := in.IdempotencyKey.String()

	// 1. Idempotent replay.
	if res, err := replayOf(ctx, tx, in); res != nil || err != nil {
		return res, err
	}
	var oid string

	// 2. Validate.
	var phone, name string
	if err := tx.QueryRow(ctx, `select phone, name from users where id = $1`, in.UserID).Scan(&phone, &name); err != nil {
		return nil, err
	}
	address, n := trimLen(in.Address)
	if n < 10 {
		return nil, errInvalidAddr
	}
	if n > 500 {
		return nil, fail(http.StatusUnprocessableEntity, "invalid_address", "Address is too long.")
	}
	if cn, n := trimLen(in.CustomerName); n > 100 {
		return nil, errInvalidName
	} else if n > 0 {
		name = cn
	}
	note, noteLen := trimLen(in.Note)
	if noteLen > 300 {
		return nil, fail(http.StatusUnprocessableEntity, "invalid_note", "The note must be 300 characters or fewer.")
	}
	if len(in.Items) == 0 {
		return nil, errEmptyItems
	}
	if len(in.Items) > 100 {
		return nil, errTooManyItems
	}
	qty := map[uuid.UUID]int{}
	for _, it := range in.Items {
		if it.Quantity < 1 || it.Quantity > 50 {
			return nil, errInvalidQty
		}
		qty[it.ProductID] += it.Quantity
	}
	ids := make([]uuid.UUID, 0, len(qty))
	for id, q := range qty {
		if q > 50 {
			return nil, errInvalidQty
		}
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) }) // same order as Postgres uuid
	idStrs := make([]string, len(ids))
	qtys := make([]int32, len(ids))
	for i, id := range ids {
		idStrs[i], qtys[i] = id.String(), int32(qty[id])
	}
	if !validPoint(in.Lat, in.Lng) {
		return nil, errInvalidPoint
	}

	// 3. Merchant.
	var merchantID string
	var open bool
	err := tx.QueryRow(ctx, `select id, is_open from merchants where $1::uuid is null or id = $1 order by created_at, id limit 1`,
		nullUUID(in.MerchantID)).Scan(&merchantID, &open)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errMerchantNotFound
	}
	if err != nil {
		return nil, err
	}
	if !open {
		return nil, errShopClosed
	}

	// 4. Trust row, locked: also serializes concurrent orders of one customer at one shop.
	if _, err := tx.Exec(ctx, `insert into merchant_customers (merchant_id, user_id) values ($1, $2) on conflict do nothing`, merchantID, in.UserID); err != nil {
		return nil, err
	}
	var trust string
	if err := tx.QueryRow(ctx, `select trust_level from merchant_customers where merchant_id = $1 and user_id = $2 for update`, merchantID, in.UserID).Scan(&trust); err != nil {
		return nil, err
	}
	if trust == "blocked" {
		return nil, errBlockedAtShop
	}

	// A concurrent request with the same key may have committed while we waited for the lock.
	if res, err := replayOf(ctx, tx, in); res != nil || err != nil {
		return res, err
	}

	// 5. One unaccepted order at a time while unknown.
	if trust == "unknown" {
		var exists bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from orders where merchant_id = $1 and customer_id = $2 and status = 'placed')`, merchantID, in.UserID).Scan(&exists); err != nil {
			return nil, err
		}
		if exists {
			return nil, errOpenOrder
		}
	}

	// 6. Lock products in id order, validate, decrement.
	rows, err := tx.Query(ctx, `select id, merchant_id, is_active, stock_qty from products where id = any($1::uuid[]) order by id for update`, idStrs)
	if err != nil {
		return nil, err
	}
	type prod struct {
		merchant string
		active   bool
		stock    int
	}
	prods := map[string]prod{}
	for rows.Next() {
		var id string
		var p prod
		if err := rows.Scan(&id, &p.merchant, &p.active, &p.stock); err != nil {
			rows.Close()
			return nil, err
		}
		prods[id] = p
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, id := range idStrs {
		if p, ok := prods[id]; !ok || p.merchant != merchantID || !p.active {
			return nil, errNoProduct
		}
	}
	for i, id := range idStrs {
		if prods[id].stock < int(qtys[i]) {
			return nil, errNoStock
		}
	}
	if _, err := tx.Exec(ctx, `update products p set stock_qty = p.stock_qty - x.qty
		from unnest($1::uuid[], $2::int[]) as x(id, qty) where p.id = x.id`, idStrs, qtys); err != nil {
		return nil, err
	}
	var total, minOrder, codCap string
	var overCap, belowMin bool
	if err := tx.QueryRow(ctx, `select sum(p.price * x.qty)::text, sum(p.price * x.qty) > m.cod_cap_unknown,
			sum(p.price * x.qty) < m.min_order_amount, m.min_order_amount::text, m.cod_cap_unknown::text
		from products p join unnest($1::uuid[], $2::int[]) as x(id, qty) on x.id = p.id, merchants m
		where m.id = $3 group by m.cod_cap_unknown, m.min_order_amount`, idStrs, qtys, merchantID).Scan(&total, &overCap, &belowMin, &minOrder, &codCap); err != nil {
		return nil, err
	}
	if belowMin {
		return nil, fail(http.StatusUnprocessableEntity, "below_min_order", "The minimum order at this shop is ₹"+minOrder+".")
	}

	// 7. Cash cap.
	if trust == "unknown" && overCap {
		return nil, fail(http.StatusUnprocessableEntity, "cod_cap_exceeded", "New customers can order up to ₹"+strings.TrimSuffix(codCap, ".00")+" on cash on delivery.")
	}

	// 7b. Delivery fee. The minimum order and the cash limit above are on items only.
	if in.quoteErr != nil {
		return nil, in.quoteErr
	}
	if in.quote.Enabled && (in.ExpectedFee == nil || *in.ExpectedFee != in.quote.Fee) {
		return nil, errFeeChanged
	}

	// 8. Order number.
	var number int
	if err := tx.QueryRow(ctx, `update merchants set next_order_number = next_order_number + 1 where id = $1 returning next_order_number - 1`, merchantID).Scan(&number); err != nil {
		return nil, err
	}

	// 9. Order and items.
	status := "placed"
	// An order with a note waits for the shop even from a trusted customer: lines can only be added before accepting.
	if trust == "trusted" && note == "" {
		status = "accepted"
	}
	code, err := rand.Int(rand.Reader, big.NewInt(10000))
	if err != nil {
		return nil, err
	}
	if err := tx.QueryRow(ctx, `insert into orders (merchant_id, order_number, customer_id, idempotency_key, customer_name, customer_phone,
			address, status, delivery_code, total_amount, delivery_lat, delivery_lng, note, delivery_fee, delivery_distance_km)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::text::numeric + $14::numeric, $11, $12, nullif($13, ''), $14, $15) returning id`,
		merchantID, number, in.UserID, key, name, phone, address, status, fmt.Sprintf("%04d", code.Int64()), total, in.Lat, in.Lng, note, in.quote.Fee, in.quote.DistanceKm).Scan(&oid); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `insert into order_items (order_id, product_id, quantity, unit_price)
		select $1, p.id, x.qty, p.price from unnest($2::uuid[], $3::int[]) as x(id, qty) join products p on p.id = x.id`, oid, idStrs, qtys); err != nil {
		return nil, err
	}

	// 10. Tell listeners.
	if err := s.notify(ctx, tx, realtime.Event{Event: "order_placed", MerchantID: merchantID, OrderID: oid, OrderNumber: number, CustomerID: in.UserID}); err != nil {
		return nil, err
	}
	if err := s.catalogChanged(ctx, tx, merchantID); err != nil { // stock went down
		return nil, err
	}
	return loadResult(ctx, tx, oid, false)
}

// replayOf returns the stored result when the key was already used by this user (nil, nil when it is new).
func replayOf(ctx context.Context, tx pgx.Tx, in PlaceInput) (*PlaceResult, error) {
	var oid, owner string
	err := tx.QueryRow(ctx, `select id, customer_id from orders where idempotency_key = $1`, in.IdempotencyKey.String()).Scan(&oid, &owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if owner != in.UserID {
		return nil, errIdemConflict
	}
	return loadResult(ctx, tx, oid, true)
}

// execer is a transaction or the pool.
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// notify publishes e on the events channel. Inside a transaction listeners only hear about committed changes.
func (s *Service) notify(ctx context.Context, q execer, e realtime.Event) error {
	payload, _ := json.Marshal(e)
	_, err := q.Exec(ctx, `select pg_notify($1, $2)`, s.channel(), string(payload))
	return err
}

// catalogChanged tells customer and merchant apps that the shop, its products or its stock changed.
func (s *Service) catalogChanged(ctx context.Context, q execer, merchant string) error {
	return s.notify(ctx, q, realtime.Event{Event: "catalog_updated", MerchantID: merchant})
}

func loadResult(ctx context.Context, tx pgx.Tx, oid string, replay bool) (*PlaceResult, error) {
	r := PlaceResult{OrderID: oid, ETAMinutes: 30, IdempotentReplay: replay, Items: []ResultItem{}}
	if err := tx.QueryRow(ctx, `select order_number, status, total_amount::text, delivery_fee::text, delivery_distance_km from orders where id = $1`, oid).Scan(&r.OrderNumber, &r.Status, &r.Total, &r.DeliveryFee, &r.DistanceKm); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select coalesce(product_id, id), quantity, unit_price::text from order_items where order_id = $1 order by product_id nulls last, id`, oid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var it ResultItem
		if err := rows.Scan(&it.ProductID, &it.Quantity, &it.UnitPrice); err != nil {
			return nil, err
		}
		r.Items = append(r.Items, it)
	}
	return &r, rows.Err()
}

// orderLock is an order (and its delivery, if any) locked FOR UPDATE inside a transaction.
type orderLock struct {
	id, merchant, customer, status string
	number                         int
	d                              *deliveryLock
}

type deliveryLock struct {
	id, status string
	riderID    *string
}

// lockOrder locks the order, then its delivery (always in this order, so concurrent actions cannot deadlock).
// A non-empty merchantID restricts it to that merchant's orders.
func lockOrder(ctx context.Context, tx pgx.Tx, orderID, merchantID string) (*orderLock, error) {
	o := orderLock{id: orderID}
	err := tx.QueryRow(ctx, `select merchant_id, customer_id, status, order_number from orders
		where id = $1 and ($2::uuid is null or merchant_id = $2) for update`, orderID, nullUUID(merchantID)).
		Scan(&o.merchant, &o.customer, &o.status, &o.number)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errMissing
	}
	if err != nil {
		return nil, err
	}
	var d deliveryLock
	err = tx.QueryRow(ctx, `select id, status, rider_id from deliveries where order_id = $1 for update`, orderID).Scan(&d.id, &d.status, &d.riderID)
	if err == nil {
		o.d = &d
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	return &o, nil
}

// cancelLocked cancels a locked order that is in one of the from states and has no delivery past 'assigned':
// restores stock, marks a merely-assigned delivery 'cancelled', records the reason and notifies.
func (s *Service) cancelLocked(ctx context.Context, tx pgx.Tx, o *orderLock, reason string, from ...string) error {
	return s.cancelOrder(ctx, tx, o, reason, false, from...)
}

// cancelOrder is cancelLocked; admins (allowAccepted) may also cancel an 'accepted' delivery, which is closed as
// 'cancelled' and its rider notified, exactly like an 'assigned' one.
func (s *Service) cancelOrder(ctx context.Context, tx pgx.Tx, o *orderLock, reason string, allowAccepted bool, from ...string) error {
	if !slices.Contains(from, o.status) {
		return errNotCancelable
	}
	if o.d != nil {
		switch o.d.status {
		case "picked_up", "arrived", "delivered":
			return errNotCancelable
		case "accepted":
			if !allowAccepted {
				return errNotCancelable
			}
			fallthrough
		case "assigned":
			var user string
			if err := tx.QueryRow(ctx, `update deliveries set status = 'cancelled' where id = $1
				returning (select user_id from riders where id = rider_id)`, o.d.id).Scan(&user); err != nil {
				return err
			}
			if err := s.notify(ctx, tx, realtime.Event{Event: "delivery_updated", MerchantID: o.merchant, OrderID: o.id, OrderNumber: o.number, DeliveryID: o.d.id, RiderUserID: user, CustomerID: o.customer}); err != nil {
				return err
			}
		}
	}
	// Lock products in id order (as checkout does) before touching them.
	if _, err := tx.Exec(ctx, `select 1 from (select id from products where id in (select product_id from order_items where order_id = $1) order by id for update) l`, o.id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update products p set stock_qty = p.stock_qty + q.qty
		from (select product_id, sum(quantity)::int as qty from order_items where order_id = $1 group by product_id) q
		where p.id = q.product_id`, o.id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update orders set status = 'cancelled', cancel_reason = $2, cancelled_at = now() where id = $1`, o.id, reason); err != nil {
		return err
	}
	o.status = "cancelled"
	if err := s.catalogChanged(ctx, tx, o.merchant); err != nil { // stock came back
		return err
	}
	return s.notify(ctx, tx, realtime.Event{Event: "order_updated", MerchantID: o.merchant, OrderID: o.id, OrderNumber: o.number, CustomerID: o.customer})
}

// cancelPlaced cancels a 'placed' order inside tx. A non-empty owner restricts it to that customer (others get order_not_found).
func (s *Service) cancelPlaced(ctx context.Context, tx pgx.Tx, orderID, reason, owner string) error {
	o, err := lockOrder(ctx, tx, orderID, "")
	if errors.Is(err, errMissing) || (err == nil && owner != "" && o.customer != owner) {
		return errNotFound
	}
	if err != nil {
		return err
	}
	return s.cancelLocked(ctx, tx, o, reason, "placed")
}

// CancelByCustomer is the customer-facing cancel.
func (s *Service) CancelByCustomer(ctx context.Context, userID, orderID string) error {
	return s.tx(ctx, func(tx pgx.Tx) error { return s.cancelPlaced(ctx, tx, orderID, "customer", userID) })
}

// CancelTimedOut cancels orders still 'placed' that were created before cutoff and returns how many it cancelled.
func (s *Service) CancelTimedOut(ctx context.Context, cutoff time.Time) (int, error) {
	rows, err := s.Pool.Query(ctx, `select id from orders where status = 'placed' and created_at < $1`, cutoff)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	n := 0
	for _, id := range ids {
		err := s.tx(ctx, func(tx pgx.Tx) error { return s.cancelPlaced(ctx, tx, id, "accept_timeout", "") })
		var se *Error
		if errors.As(err, &se) { // accepted or cancelled meanwhile: skip
			continue
		}
		if err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// RunAcceptTimeout cancels stale unaccepted orders every interval until ctx ends. timeout <= 0 disables it.
func (s *Service) RunAcceptTimeout(ctx context.Context, timeout, interval time.Duration, logf func(string, ...any)) {
	if timeout <= 0 {
		return
	}
	ctx = WithSystem(ctx)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if n, err := s.CancelTimedOut(ctx, time.Now().Add(-timeout)); err != nil {
				logf("accept-timeout job: %v", err)
			} else if n > 0 {
				logf("accept-timeout job: cancelled %d orders", n)
			}
		}
	}
}

type OrderSummary struct {
	OrderID        string      `json:"order_id"`
	OrderNumber    int         `json:"order_number"`
	Status         string      `json:"status"`
	DeliveryStatus *string     `json:"delivery_status"`
	Total          json.Number `json:"total"`
	ItemCount      int         `json:"item_count"`
	CreatedAt      time.Time   `json:"created_at"`
}

type OrderLine struct {
	ProductID string      `json:"product_id"` // for an added line: the line id, so clients still have a unique key
	LineID    string      `json:"line_id"`
	Added     bool        `json:"added"` // typed by the shop; no product, and unit is ""
	Name      string      `json:"name"`
	Unit      string      `json:"unit"`
	Quantity  int         `json:"quantity"`
	UnitPrice json.Number `json:"unit_price"`
}

type OrderDetail struct {
	OrderSummary
	CustomerName  string      `json:"customer_name"`
	CustomerPhone string      `json:"customer_phone"`
	Address       string      `json:"address"`
	Lat           *float64    `json:"lat"`
	Lng           *float64    `json:"lng"`
	DeliveryCode  *string     `json:"delivery_code,omitempty"`
	Note          *string     `json:"note"`
	DeliveryFee   json.Number `json:"delivery_fee"`
	DistanceKm    *float64    `json:"delivery_distance_km"`
	CancelReason  *string     `json:"cancel_reason"` // see docs/API.md for the formats
	Items         []OrderLine `json:"items"`
}

const summaryCols = `o.id, o.order_number, o.status, d.status, o.total_amount::text,
	(select coalesce(sum(quantity), 0) from order_items where order_id = o.id)::int, o.created_at`

func (o *OrderSummary) dest() []any {
	return []any{&o.OrderID, &o.OrderNumber, &o.Status, &o.DeliveryStatus, &o.Total, &o.ItemCount, &o.CreatedAt}
}

func (s *Service) ListOrders(ctx context.Context, userID string) ([]OrderSummary, error) {
	rows, err := s.Pool.Query(ctx, `select `+summaryCols+` from orders o left join deliveries d on d.order_id = o.id
		where o.customer_id = $1 order by o.created_at desc, o.id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OrderSummary{}
	for rows.Next() {
		var o OrderSummary
		if err := rows.Scan(o.dest()...); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func (s *Service) GetOrder(ctx context.Context, userID, orderID string) (*OrderDetail, error) {
	var o OrderDetail
	var code *string
	err := s.Pool.QueryRow(ctx, `select `+summaryCols+`, o.customer_name, o.customer_phone, o.address, o.delivery_lat, o.delivery_lng, o.delivery_code, o.cancel_reason, o.note, o.delivery_fee::text, o.delivery_distance_km
		from orders o left join deliveries d on d.order_id = o.id where o.id = $1 and o.customer_id = $2`, orderID, userID).
		Scan(append(o.dest(), &o.CustomerName, &o.CustomerPhone, &o.Address, &o.Lat, &o.Lng, &code, &o.CancelReason, &o.Note, &o.DeliveryFee, &o.DistanceKm)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	if o.Status != "placed" && o.Status != "cancelled" {
		o.DeliveryCode = code
	}
	items, err := s.loadItems(ctx, []string{orderID})
	if err != nil {
		return nil, err
	}
	if o.Items = items[orderID]; o.Items == nil {
		o.Items = []OrderLine{}
	}
	return &o, nil
}

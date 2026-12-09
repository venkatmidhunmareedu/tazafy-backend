package service

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/realtime"
)

var (
	errWrongCode     = fail(http.StatusUnprocessableEntity, "wrong_code", "That delivery code is not correct.")
	errCodeAttempts  = fail(http.StatusTooManyRequests, "code_attempts_exceeded", "Too many wrong codes. Ask the shop to complete this delivery.")
	failureReasons   = map[string]bool{"refused": true, "not_found": true, "other": true}
	strikeableReason = map[string]bool{"refused": true, "not_found": true}
)

type RiderState struct {
	RiderID  string `json:"rider_id"`
	Name     string `json:"name"`
	IsOnline bool   `json:"is_online"`
	UserID   string `json:"-"`
}

var errRiderDisabled = fail(http.StatusForbidden, "rider_disabled", "Rider access has been turned off for this account.")

// RiderFor returns the caller's rider profile, errForbidden when there is none, or errRiderDisabled.
func (s *Service) RiderFor(ctx context.Context, user string) (*RiderState, error) {
	var r RiderState
	var off bool
	err := s.Pool.QueryRow(ctx, `select r.id, u.name, r.is_online, u.id, r.disabled_at is not null from riders r join users u on u.id = r.user_id where r.user_id = $1`, user).
		Scan(&r.RiderID, &r.Name, &r.IsOnline, &r.UserID, &off)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errForbidden
	}
	if err == nil && off {
		return nil, errRiderDisabled
	}
	return &r, err
}

func (s *Service) SetOnline(ctx context.Context, r *RiderState, online bool) (*RiderState, error) {
	err := s.tx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update riders set is_online = $2 where id = $1`, r.RiderID, online)
		return err
	})
	if err != nil {
		return nil, err
	}
	r.IsOnline = online
	return r, nil
}

func (s *Service) RecordLocation(ctx context.Context, r *RiderState, lat, lng float64) error {
	if lat < -90 || lat > 90 || lng < -180 || lng > 180 {
		return invalid("lat and lng must be in range.")
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `with u as (update riders set last_lat = $2, last_lng = $3, last_seen_at = now() where id = $1)
			insert into rider_locations (rider_id, lat, lng) values ($1, $2, $3)`, r.RiderID, lat, lng)
		return err
	})
}

type RiderDelivery struct {
	DeliveryID  string `json:"delivery_id"`
	Status      string `json:"status"`
	OrderID     string `json:"order_id"`
	OrderNumber int    `json:"order_number"`
	Shop        struct {
		MerchantID string `json:"merchant_id"`
		Name       string `json:"name"`
	} `json:"shop"`
	Customer struct {
		Name  string `json:"name"`
		Phone string `json:"phone"`
	} `json:"customer"`
	Address       string      `json:"address"`
	Lat           *float64    `json:"lat"`
	Lng           *float64    `json:"lng"`
	Items         []OrderLine `json:"items"`
	ItemCount     int         `json:"item_count"`
	CODAmount     json.Number `json:"cod_amount"`
	AssignedAt    time.Time   `json:"assigned_at"`
	PickedUpAt    *time.Time  `json:"picked_up_at"`
	DeliveredAt   *time.Time  `json:"delivered_at"`
	FailureReason *string     `json:"failure_reason"`
}

const rdSQL = `select d.id, d.status, o.id, o.order_number, m.id, m.name, o.customer_name, o.customer_phone, o.address, o.delivery_lat, o.delivery_lng,
		coalesce(d.cod_amount, 0)::numeric(10, 2)::text, d.assigned_at, d.picked_up_at, d.delivered_at, d.failure_reason
	from deliveries d join orders o on o.id = d.order_id join merchants m on m.id = o.merchant_id `

func (s *Service) queryRiderDeliveries(ctx context.Context, tail string, args ...any) ([]RiderDelivery, error) {
	rows, err := s.Pool.Query(ctx, rdSQL+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RiderDelivery{}
	var ids []string
	for rows.Next() {
		var d RiderDelivery
		if err := rows.Scan(&d.DeliveryID, &d.Status, &d.OrderID, &d.OrderNumber, &d.Shop.MerchantID, &d.Shop.Name, &d.Customer.Name, &d.Customer.Phone,
			&d.Address, &d.Lat, &d.Lng, &d.CODAmount, &d.AssignedAt, &d.PickedUpAt, &d.DeliveredAt, &d.FailureReason); err != nil {
			return nil, err
		}
		out = append(out, d)
		ids = append(ids, d.OrderID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	items, err := s.loadItems(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Items = items[out[i].OrderID]; out[i].Items == nil {
			out[i].Items = []OrderLine{}
		}
		for _, l := range out[i].Items {
			out[i].ItemCount += l.Quantity
		}
	}
	return out, nil
}

// RiderDeliveries lists the rider's deliveries: scope "active" (default) or "today" (assigned since local midnight).
func (s *Service) RiderDeliveries(ctx context.Context, r *RiderState, scope string) ([]RiderDelivery, error) {
	switch scope {
	case "", "active":
		return s.queryRiderDeliveries(ctx, `where d.rider_id = $1 and d.status in ('assigned', 'accepted', 'picked_up', 'arrived') order by d.assigned_at desc, d.id`, r.RiderID)
	case "today":
		n := time.Now()
		return s.queryRiderDeliveries(ctx, `where d.rider_id = $1 and d.assigned_at >= $2 order by d.assigned_at desc, d.id`,
			r.RiderID, time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, n.Location()))
	}
	return nil, invalid("scope must be active or today.")
}

func (s *Service) RiderDelivery(ctx context.Context, r *RiderState, id string) (*RiderDelivery, error) {
	ds, err := s.queryRiderDeliveries(ctx, `where d.rider_id = $1 and d.id = $2`, r.RiderID, id)
	if err != nil {
		return nil, err
	}
	if len(ds) == 0 {
		return nil, errMissing
	}
	return &ds[0], nil
}

// riderAction locks the rider's own delivery (order first, like every other path) and runs fn in one transaction.
func (s *Service) riderAction(ctx context.Context, r *RiderState, id string, fn func(tx pgx.Tx, o *orderLock) error) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		var oid string
		err := tx.QueryRow(ctx, `select order_id from deliveries where id = $1 and rider_id = $2`, id, r.RiderID).Scan(&oid)
		if errors.Is(err, pgx.ErrNoRows) {
			return errMissing
		}
		if err != nil {
			return err
		}
		o, err := lockOrder(ctx, tx, oid, "")
		if err != nil {
			return err
		}
		if o.d == nil || o.d.id != id || o.d.riderID == nil || *o.d.riderID != r.RiderID { // reassigned while we waited
			return errMissing
		}
		return fn(tx, o)
	})
}

func (s *Service) deliveryEvent(ctx context.Context, tx pgx.Tx, r *RiderState, o *orderLock) error {
	return s.notify(ctx, tx, realtime.Event{Event: "delivery_updated", MerchantID: o.merchant, OrderID: o.id, OrderNumber: o.number, DeliveryID: o.d.id, RiderUserID: r.UserID, CustomerID: o.customer})
}

// riderStep moves the delivery from one status to the next (set is extra SQL, e.g. ", picked_up_at = now()").
func (s *Service) riderStep(ctx context.Context, r *RiderState, id, from, to, set string) error {
	return s.riderAction(ctx, r, id, func(tx pgx.Tx, o *orderLock) error {
		if o.d.status != from {
			return errTransition
		}
		if _, err := tx.Exec(ctx, `update deliveries set status = $2`+set+` where id = $1`, id, to); err != nil {
			return err
		}
		return s.deliveryEvent(ctx, tx, r, o)
	})
}

func (s *Service) stepAndLoad(ctx context.Context, r *RiderState, id, from, to, set string) (*RiderDelivery, error) {
	if err := s.riderStep(ctx, r, id, from, to, set); err != nil {
		return nil, err
	}
	return s.RiderDelivery(ctx, r, id)
}

func (s *Service) AcceptDelivery(ctx context.Context, r *RiderState, id string) (*RiderDelivery, error) {
	return s.stepAndLoad(ctx, r, id, "assigned", "accepted", ", accepted_at = now()")
}

func (s *Service) DeclineDelivery(ctx context.Context, r *RiderState, id string) error {
	return s.riderStep(ctx, r, id, "assigned", "declined", ", declined_at = now()")
}

func (s *Service) PickUpDelivery(ctx context.Context, r *RiderState, id string) (*RiderDelivery, error) {
	return s.stepAndLoad(ctx, r, id, "accepted", "picked_up", ", picked_up_at = now()")
}

func (s *Service) ArriveDelivery(ctx context.Context, r *RiderState, id string) (*RiderDelivery, error) {
	return s.stepAndLoad(ctx, r, id, "picked_up", "arrived", ", arrived_at = now()")
}

type DeliveredInput struct {
	DeliveryCode string `json:"delivery_code"`
	CODCollected bool   `json:"cod_collected"`
}

func (s *Service) CompleteDelivery(ctx context.Context, r *RiderState, id string, in DeliveredInput) (*RiderDelivery, error) {
	var wrong error
	err := s.riderAction(ctx, r, id, func(tx pgx.Tx, o *orderLock) error {
		if o.d.status != "arrived" {
			return errTransition
		}
		var code string
		var owed bool
		var attempts int
		if err := tx.QueryRow(ctx, `select coalesce(o.delivery_code, ''), coalesce(d.cod_amount, 0) > 0, d.code_attempts
			from deliveries d join orders o on o.id = d.order_id where d.id = $1`, id).Scan(&code, &owed, &attempts); err != nil {
			return err
		}
		if attempts >= s.codeMaxAttempts() {
			return errCodeAttempts
		}
		if code == "" || subtle.ConstantTimeCompare([]byte(in.DeliveryCode), []byte(code)) != 1 {
			wrong = errWrongCode // commit the attempt count, then report 422
			_, err := tx.Exec(ctx, `update deliveries set code_attempts = code_attempts + 1 where id = $1`, id)
			return err
		}
		if owed && !in.CODCollected {
			return invalid("Confirm the cash was collected.")
		}
		if _, err := tx.Exec(ctx, `update deliveries set status = 'delivered', code_verified_at = now(), delivered_at = now(), cod_collected_at = now() where id = $1`, id); err != nil {
			return err
		}
		return s.deliveryEvent(ctx, tx, r, o)
	})
	if err == nil {
		err = wrong
	}
	if err != nil {
		return nil, err
	}
	return s.RiderDelivery(ctx, r, id)
}

type FailedInput struct {
	Reason string `json:"reason"`
	Note   string `json:"note"`
}

func (s *Service) FailDelivery(ctx context.Context, r *RiderState, id string, in FailedInput) (*RiderDelivery, error) {
	if !failureReasons[in.Reason] {
		return nil, invalid("reason must be refused, not_found or other.")
	}
	note, n := trimLen(in.Note)
	if n > 200 {
		return nil, invalid("note must be at most 200 characters.")
	}
	failure := in.Reason
	if note != "" {
		failure += ": " + note
	}
	err := s.riderAction(ctx, r, id, func(tx pgx.Tx, o *orderLock) error {
		if err := s.failLocked(ctx, tx, o, in.Reason, failure); err != nil {
			return err
		}
		return s.deliveryEvent(ctx, tx, r, o)
	})
	if err != nil {
		return nil, err
	}
	return s.RiderDelivery(ctx, r, id)
}

// failLocked fails a locked 'picked_up'/'arrived' delivery: reason is the code (refused, not_found, other), failure the
// text stored on the delivery. Strikes the customer for refused/not_found and cancels the order; stock is not restored.
func (s *Service) failLocked(ctx context.Context, tx pgx.Tx, o *orderLock, reason, failure string) error {
	if o.d.status != "picked_up" && o.d.status != "arrived" {
		return errTransition
	}
	if _, err := tx.Exec(ctx, `update deliveries set status = 'failed', failure_reason = $2, failed_at = now() where id = $1`, o.d.id, failure); err != nil {
		return err
	}
	o.d.status = "failed"
	if strikeableReason[reason] {
		if _, err := tx.Exec(ctx, `update merchant_customers set strikes = strikes + 1,
				trust_level = case when strikes + 1 >= $3 then 'blocked' else trust_level end
			where merchant_id = $1 and user_id = $2`, o.merchant, o.customer, s.strikeLimit()); err != nil {
			return err
		}
	}
	return s.cancelLocked(ctx, tx, o, "delivery_failed: "+reason, "ready")
}

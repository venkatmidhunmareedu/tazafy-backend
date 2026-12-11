// Admin orders: admin order fixes (T6). Every mutating method runs in s.tx, validates a reason (requireReason) and writes s.event.
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/realtime"
)

const lowStockMax = 5 // products with 1..lowStockMax left are "low"

// adminStateSQL is the order's state for the Orders screen: the delivery's outcome once it exists, else the order status.
const adminStateSQL = `(case when d.status in ('delivered', 'failed') then d.status
	when o.status = 'cancelled' then 'cancelled'
	when d.id is not null and d.status <> 'cancelled' then d.status
	else o.status end)`

// adminSinceSQL is when the order entered that state; null for orders from before the status-time columns.
const adminSinceSQL = `(case ` + adminStateSQL + `
	when 'placed' then o.created_at when 'accepted' then coalesce(d.accepted_at, o.accepted_at) when 'packing' then o.packing_at
	when 'ready' then o.ready_at when 'cancelled' then o.cancelled_at when 'assigned' then d.assigned_at
	when 'declined' then d.declined_at when 'picked_up' then d.picked_up_at when 'arrived' then d.arrived_at
	when 'delivered' then d.delivered_at when 'failed' then d.failed_at end)`

// adminStuckSQL: placed too long, ready too long without an accepted delivery, or arrived too long. Thresholds come
// from Service.Stuck (one source, see StuckThresholds).
func (s *Service) adminStuckSQL() string {
	st := s.stuck()
	return fmt.Sprintf(`coalesce((o.status = 'placed' and o.created_at < now() - interval '%d seconds')
	or (o.status = 'ready' and o.ready_at < now() - interval '%d seconds' and (d.id is null or d.status in ('assigned', 'declined')))
	or (d.status = 'arrived' and d.arrived_at < now() - interval '%d seconds'), false)`,
		int(st.Placed.Seconds()), int(st.Ready.Seconds()), int(st.Arrived.Seconds()))
}

var adminStatusFilters = map[string]string{
	"new":       `o.status = 'placed'`,
	"out":       `(d.status in ('assigned', 'accepted', 'picked_up', 'arrived') and o.status <> 'cancelled')`,
	"failed":    `d.status = 'failed'`,
	"delivered": `d.status = 'delivered'`,
	"cancelled": `(o.status = 'cancelled' and coalesce(d.status, '') <> 'failed')`,
	"placed":    `o.status = 'placed'`,
	"accepted":  `(o.status = 'accepted')`,
	"packing":   `o.status = 'packing'`,
	"ready":     `(o.status = 'ready' and (d.id is null or d.status in ('declined', 'cancelled')))`,
}

type AdminOrderRow struct {
	OrderID        string      `json:"order_id"`
	OrderNumber    int         `json:"order_number"`
	MerchantID     string      `json:"merchant_id"`
	Shop           string      `json:"shop"`
	CustomerName   string      `json:"customer_name"`
	CustomerPhone  string      `json:"customer_phone"` // masked
	Total          json.Number `json:"total"`
	Payment        string      `json:"payment"`
	CODCollected   bool        `json:"cod_collected"`
	ItemCount      int         `json:"item_count"`
	Status         string      `json:"status"`
	DeliveryStatus *string     `json:"delivery_status"`
	State          string      `json:"state"`
	StateSince     *time.Time  `json:"state_since"` // null: "time unknown"
	TimeUnknown    bool        `json:"time_unknown"`
	Stuck          bool        `json:"stuck"`
	RiderName      *string     `json:"rider_name"`
	CreatedAt      time.Time   `json:"created_at"`
}

type AdminOrderList struct {
	Items      []AdminOrderRow `json:"items"`
	NextCursor string          `json:"next_cursor,omitempty"`
}

type AdminOrderFilter struct {
	Status, MerchantID, Q, From, To string
	Stuck                           bool
	Cursor                          string
	Limit                           int
}

var orderQueryRe = regexp.MustCompile(`(?i)^(#)?\s*(tz\s*-?\s*)?(\d{1,9})$`)

// parseOrderQuery reads an order number out of "9", "#9", "TZ-9", "#TZ-9", "tz9", "tz-9" (any case, optional spaces).
// strict means the text can only be an order number: it had a # or TZ, or is short enough (at most 4 digits) that it
// is not a phone fragment, so names and phones are not searched.
func parseOrderQuery(q string) (n int64, strict, ok bool) {
	m := orderQueryRe.FindStringSubmatch(strings.TrimSpace(q))
	if m == nil {
		return 0, false, false
	}
	n, _ = strconv.ParseInt(m[3], 10, 64)
	return n, m[1] != "" || m[2] != "" || len(m[3]) <= 4, true
}

var ist = time.FixedZone("IST", 5*3600+1800)

func parseAdminTime(field, v string, end bool) (*time.Time, error) {
	if v == "" {
		return nil, nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return &t, nil
	}
	t, err := time.ParseInLocation("2006-01-02", v, ist)
	if err != nil {
		return nil, invalid(field + " must be a date (YYYY-MM-DD) or an RFC 3339 time.")
	}
	if end {
		t = t.AddDate(0, 0, 1) // a date-only "to" includes that whole day
	}
	return &t, nil
}

func (s *Service) AdminListOrders(ctx context.Context, f AdminOrderFilter) (*AdminOrderList, error) {
	where := []string{"true"}
	var args []any
	arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
	if f.Status != "" && f.Status != "all" {
		cond, ok := adminStatusFilters[f.Status]
		if !ok {
			return nil, invalid("status must be one of all, new, out, failed, delivered, cancelled, accepted, packing, ready.")
		}
		where = append(where, cond)
	}
	if f.Stuck {
		where = append(where, s.adminStuckSQL())
	}
	if f.MerchantID != "" {
		if _, err := uuid.Parse(f.MerchantID); err != nil {
			return nil, invalid("merchant_id must be a UUID.")
		}
		where = append(where, "o.merchant_id = "+arg(f.MerchantID)+"::uuid")
	}
	if q := strings.TrimSpace(f.Q); q != "" {
		if n, strict, ok := parseOrderQuery(q); ok && strict {
			where = append(where, "o.order_number = "+arg(n))
		} else {
			p := arg("%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q) + "%")
			c := fmt.Sprintf(`(o.customer_name ilike %s or o.customer_phone like %s or m.name ilike %s`, p, p, p)
			if ok {
				c += " or o.order_number = " + arg(n)
			}
			where = append(where, c+")")
		}
	}
	from, err := parseAdminTime("from", f.From, false)
	if err != nil {
		return nil, err
	}
	to, err := parseAdminTime("to", f.To, true)
	if err != nil {
		return nil, err
	}
	if from != nil {
		where = append(where, "o.created_at >= "+arg(*from))
	}
	if to != nil {
		where = append(where, "o.created_at < "+arg(*to))
	}
	if f.Cursor != "" {
		var c struct {
			At time.Time
			ID string
		}
		if err := DecodeCursor(f.Cursor, &c); err != nil {
			return nil, err
		}
		where = append(where, fmt.Sprintf("(o.created_at, o.id) < (%s, %s::uuid)", arg(c.At), arg(c.ID)))
	}
	limit := f.Limit
	if limit < 1 || limit > 200 {
		limit = 50
	}
	rows, err := s.Pool.Query(ctx, `select o.id, o.order_number, o.merchant_id, m.name, o.customer_name, o.customer_phone, o.total_amount::text,
			coalesce(d.cod_collected_at is not null, false), (select coalesce(sum(quantity), 0) from order_items where order_id = o.id)::int,
			o.status, d.status, `+adminStateSQL+`, `+adminSinceSQL+`, `+s.adminStuckSQL()+`, ru.name, o.created_at
		from orders o join merchants m on m.id = o.merchant_id
		left join deliveries d on d.order_id = o.id left join riders r on r.id = d.rider_id left join users ru on ru.id = r.user_id
		where `+strings.Join(where, " and ")+` order by o.created_at desc, o.id desc limit `+strconv.Itoa(limit+1), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := &AdminOrderList{Items: []AdminOrderRow{}}
	for rows.Next() {
		var o AdminOrderRow
		var phone string
		if err := rows.Scan(&o.OrderID, &o.OrderNumber, &o.MerchantID, &o.Shop, &o.CustomerName, &phone, &o.Total, &o.CODCollected, &o.ItemCount,
			&o.Status, &o.DeliveryStatus, &o.State, &o.StateSince, &o.Stuck, &o.RiderName, &o.CreatedAt); err != nil {
			return nil, err
		}
		o.CustomerPhone, o.Payment, o.TimeUnknown = MaskPhone(phone), "COD", o.StateSince == nil
		out.Items = append(out.Items, o)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out.Items) > limit {
		out.Items = out.Items[:limit]
		last := out.Items[limit-1]
		out.NextCursor = EncodeCursor(struct {
			At time.Time
			ID string
		}{last.CreatedAt, last.OrderID})
	}
	return out, nil
}

type AdminDelivery struct {
	DeliveryID     string      `json:"delivery_id"`
	Status         string      `json:"status"`
	Rider          *RiderRef   `json:"rider"`
	FailureReason  *string     `json:"failure_reason"`
	OverrideReason *string     `json:"override_reason"`
	CODAmount      json.Number `json:"cod_amount"`
	CODCollected   bool        `json:"cod_collected"`
	AssignedAt     time.Time   `json:"assigned_at"`
	AcceptedAt     *time.Time  `json:"accepted_at"`
	DeclinedAt     *time.Time  `json:"declined_at"`
	PickedUpAt     *time.Time  `json:"picked_up_at"`
	ArrivedAt      *time.Time  `json:"arrived_at"`
	DeliveredAt    *time.Time  `json:"delivered_at"`
	FailedAt       *time.Time  `json:"failed_at"`
}

type AdminOrderActions struct {
	Assign   bool `json:"assign"`
	Fail     bool `json:"fail_delivery"`
	Override bool `json:"override_delivery"`
	Cancel   bool `json:"cancel"`
}

type TimelineEntry struct {
	ID             int64           `json:"id"`
	At             time.Time       `json:"at"`
	Kind           string          `json:"kind"`
	Action         string          `json:"action"`
	ActorID        *string         `json:"actor_id"`
	ActorName      *string         `json:"actor_name"`
	ActorRole      *string         `json:"actor_role"`
	ActorRoleLabel string          `json:"actor_role_label"`
	App            *string         `json:"app"`
	Summary        *string         `json:"summary"`
	Changes        []FieldChange   `json:"changes"` // change rows: the fields that really changed; null for events
	Before         json.RawMessage `json:"before"`
	After          json.RawMessage `json:"after"`
	Meta           json.RawMessage `json:"meta"`
}

type AdminOrder struct {
	AdminOrderRow
	CustomerID    string            `json:"customer_id"`
	CustomerPhone string            `json:"customer_phone"` // full, detail screen only
	Address       string            `json:"address"`
	Lat           *float64          `json:"lat"`
	Lng           *float64          `json:"lng"`
	CancelReason  *string           `json:"cancel_reason"`
	AcceptedAt    *time.Time        `json:"accepted_at"`
	PackingAt     *time.Time        `json:"packing_at"`
	ReadyAt       *time.Time        `json:"ready_at"`
	CancelledAt   *time.Time        `json:"cancelled_at"`
	Items         []OrderLine       `json:"items"`
	DeliveryFee   json.Number       `json:"delivery_fee"`
	DistanceKm    *float64          `json:"delivery_distance_km"`
	Delivery      *AdminDelivery    `json:"delivery"`
	Actions       AdminOrderActions `json:"actions"`
	Timeline      []TimelineEntry   `json:"timeline"`
}

func (s *Service) AdminGetOrder(ctx context.Context, orderID string) (*AdminOrder, error) {
	if _, err := uuid.Parse(orderID); err != nil {
		return nil, errMissing
	}
	var o AdminOrder
	var did, dstatus, rid, rname, rphone, cod *string
	var online *bool
	var d AdminDelivery
	var assigned *time.Time
	err := s.Pool.QueryRow(ctx, `select o.id, o.order_number, o.merchant_id, m.name, o.customer_id, o.customer_name, o.customer_phone, o.total_amount::text,
			coalesce(d.cod_collected_at is not null, false), o.status, d.status, `+adminStateSQL+`, `+adminSinceSQL+`, `+s.adminStuckSQL()+`, ru.name, o.created_at,
			o.address, o.delivery_lat, o.delivery_lng, o.cancel_reason, o.accepted_at, o.packing_at, o.ready_at, o.cancelled_at,
			d.id, d.status, r.id, ru.name, ru.phone, r.is_online, d.failure_reason, d.override_reason, d.cod_amount::text, d.assigned_at,
			d.accepted_at, d.declined_at, d.picked_up_at, d.arrived_at, d.delivered_at, d.failed_at, o.delivery_fee::text, o.delivery_distance_km
		from orders o join merchants m on m.id = o.merchant_id
		left join deliveries d on d.order_id = o.id left join riders r on r.id = d.rider_id left join users ru on ru.id = r.user_id
		where o.id = $1`, orderID).Scan(&o.OrderID, &o.OrderNumber, &o.MerchantID, &o.Shop, &o.CustomerID, &o.CustomerName, &o.CustomerPhone, &o.Total,
		&o.CODCollected, &o.Status, &o.DeliveryStatus, &o.State, &o.StateSince, &o.Stuck, &o.RiderName, &o.CreatedAt,
		&o.Address, &o.Lat, &o.Lng, &o.CancelReason, &o.AcceptedAt, &o.PackingAt, &o.ReadyAt, &o.CancelledAt,
		&did, &dstatus, &rid, &rname, &rphone, &online, &d.FailureReason, &d.OverrideReason, &cod, &assigned,
		&d.AcceptedAt, &d.DeclinedAt, &d.PickedUpAt, &d.ArrivedAt, &d.DeliveredAt, &d.FailedAt, &o.DeliveryFee, &o.DistanceKm)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errMissing
	}
	if err != nil {
		return nil, err
	}
	o.Payment, o.TimeUnknown, o.ItemCount = "COD", o.StateSince == nil, 0
	if did != nil {
		d.DeliveryID, d.Status, d.CODAmount, d.AssignedAt, d.CODCollected = *did, *dstatus, json.Number(*cod), *assigned, o.CODCollected
		if rid != nil {
			d.Rider = &RiderRef{RiderID: *rid, Name: *rname, Phone: *rphone, IsOnline: *online}
		}
		o.Delivery = &d
	}
	items, err := s.loadItems(ctx, []string{orderID})
	if err != nil {
		return nil, err
	}
	if o.Items = items[orderID]; o.Items == nil {
		o.Items = []OrderLine{}
	}
	for _, l := range o.Items {
		o.ItemCount += l.Quantity
	}
	ds := ""
	if o.Delivery != nil {
		ds = o.Delivery.Status
	}
	o.Actions = AdminOrderActions{
		Assign:   o.Status == "ready" && (o.Delivery == nil || ds == "assigned" || ds == "accepted" || ds == "declined"),
		Fail:     ds == "picked_up" || ds == "arrived",
		Override: ds == "arrived",
		Cancel:   (o.Status == "placed" || o.Status == "accepted" || o.Status == "packing" || o.Status == "ready") && (o.Delivery == nil || ds == "assigned" || ds == "accepted" || ds == "declined"),
	}
	if o.Timeline, err = s.orderTimeline(ctx, orderID); err != nil {
		return nil, err
	}
	return &o, nil
}

// orderTimeline is the order's and its delivery's activity_log rows (events and change rows), oldest first.
func (s *Service) orderTimeline(ctx context.Context, orderID string) ([]TimelineEntry, error) {
	rows, err := s.Pool.Query(ctx, `select l.id, l.at, l.kind, l.action, l.actor_user_id::text, u.name, l.actor_role, l.app, l.summary, l.before, l.after, l.meta, l.entity_type, l.entity_id
		from activity_log l left join users u on u.id = l.actor_user_id
		where (l.entity_type = 'order' and l.entity_id = $1)
		   or (l.entity_type = 'delivery' and l.entity_id in (select id::text from deliveries where order_id::text = $1))
		order by l.at, l.id`, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TimelineEntry{}
	var es []*ActivityEntry
	for rows.Next() {
		var t TimelineEntry
		var before, after, meta []byte
		e := &ActivityEntry{}
		if err := rows.Scan(&t.ID, &t.At, &t.Kind, &t.Action, &t.ActorID, &t.ActorName, &t.ActorRole, &t.App, &t.Summary, &before, &after, &meta, &e.EntityType, &e.EntityID); err != nil {
			return nil, err
		}
		t.Before, t.After, t.Meta = before, after, meta
		e.Kind, e.Action, e.ActorRole, e.App = t.Kind, t.Action, t.ActorRole, t.App
		if before != nil {
			_ = json.Unmarshal(before, &e.Before)
		}
		if after != nil {
			_ = json.Unmarshal(after, &e.After)
		}
		out, es = append(out, t), append(es, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.decorate(ctx, es, true); err != nil {
		return nil, err
	}
	for i, e := range es {
		out[i].ActorRoleLabel, out[i].Changes = e.ActorRoleLabel, e.Changes
		if e.Kind == "change" && out[i].Summary == nil {
			sm := e.Summary
			out[i].Summary = &sm
		}
	}
	return out, nil
}

// adminOrderAction locks the order and its delivery, runs fn, commits and returns the fresh order.
func (s *Service) adminOrderAction(ctx context.Context, orderID string, fn func(tx pgx.Tx, o *orderLock) error) (*AdminOrder, error) {
	if _, err := uuid.Parse(orderID); err != nil {
		return nil, errMissing
	}
	err := s.tx(ctx, func(tx pgx.Tx) error {
		o, err := lockOrder(ctx, tx, orderID, "")
		if err != nil {
			return err
		}
		return fn(tx, o)
	})
	if err != nil {
		return nil, err
	}
	return s.AdminGetOrder(ctx, orderID)
}

func (s *Service) riderUser(ctx context.Context, tx pgx.Tx, riderID string) (string, error) {
	var u string
	err := tx.QueryRow(ctx, `select user_id from riders where id = $1`, riderID).Scan(&u)
	return u, err
}

type AdminAssignInput struct {
	RiderID string `json:"rider_id"`
	Reason  string `json:"reason"`
}

// orderRef is how an order number is always written.
func orderRef(n int) string { return fmt.Sprintf("#TZ-%d", n) }

// AdminAssignOrder assigns or reassigns the order's one delivery row to a rider (order 'ready'; delivery assigned,
// accepted or declined). Event delivery.assigned; a reassign also has meta reassigned, reassigned_from (rider id),
// from_name and to_name, and its summary says "reassigned ... from X to Y".
func (s *Service) AdminAssignOrder(ctx context.Context, orderID string, in AdminAssignInput) (*AdminOrder, error) {
	if _, err := uuid.Parse(in.RiderID); err != nil {
		return nil, errMissing
	}
	reason, err := RequireReason(in.Reason)
	if err != nil {
		return nil, err
	}
	return s.adminOrderAction(ctx, orderID, func(tx pgx.Tx, o *orderLock) error {
		var off bool
		if err := tx.QueryRow(ctx, `select disabled_at is not null from riders where id = $1`, in.RiderID).Scan(&off); errors.Is(err, pgx.ErrNoRows) {
			return errMissing
		} else if err != nil {
			return err
		}
		if off {
			return errMissing
		}
		var from any
		var fromName string
		if o.d != nil && o.d.riderID != nil && *o.d.riderID != in.RiderID {
			from = *o.d.riderID
			if err := tx.QueryRow(ctx, `select u.name from riders r join users u on u.id = r.user_id where r.id = $1`, from).Scan(&fromName); err != nil {
				return err
			}
		}
		var toName string
		if err := tx.QueryRow(ctx, `select u.name from riders r join users u on u.id = r.user_id where r.id = $1`, in.RiderID).Scan(&toName); err != nil {
			return err
		}
		did, err := s.assignLocked(ctx, tx, o, in.RiderID, true)
		if errors.Is(err, errTransition) {
			return ErrInvalidTransition
		}
		if err != nil {
			return err
		}
		meta := map[string]any{"order_id": o.id, "order_number": o.number, "rider_id": in.RiderID, "reassigned_from": from, "by_admin": true, "to_name": toName}
		summary := fmt.Sprintf("{actor} assigned %s to %s", orderRef(o.number), toName)
		if from != nil {
			meta["reassigned"], meta["from_name"] = true, fromName
			summary = fmt.Sprintf("{actor} reassigned %s from %s to %s", orderRef(o.number), fromName, toName)
		}
		_, err = s.event(ctx, tx, Event{Action: "delivery.assigned", EntityType: "delivery", EntityID: did, MerchantID: o.merchant, Reason: reason, Summary: summary, Meta: meta})
		return err
	})
}

type AdminFailInput struct {
	Reason string `json:"reason"` // refused | not_found | other
	Note   string `json:"note"`   // required free text
}

// AdminFailDelivery marks a picked-up/arrived delivery failed like the rider path (strike for refused/not_found,
// no stock restore). Event delivery.failed, meta by_admin.
func (s *Service) AdminFailDelivery(ctx context.Context, orderID string, in AdminFailInput) (*AdminOrder, error) {
	if !failureReasons[in.Reason] {
		return nil, invalid("reason must be refused, not_found or other.")
	}
	note, err := RequireReason(in.Note)
	if err != nil {
		return nil, err
	}
	return s.adminOrderAction(ctx, orderID, func(tx pgx.Tx, o *orderLock) error {
		if o.d == nil {
			return ErrInvalidTransition
		}
		did, rider := o.d.id, o.d.riderID
		if err := s.failLocked(ctx, tx, o, in.Reason, in.Reason+": "+note); errors.Is(err, errTransition) {
			return ErrInvalidTransition
		} else if err != nil {
			return err
		}
		if err := s.notifyRider(ctx, tx, o, did, rider); err != nil {
			return err
		}
		_, err := s.event(ctx, tx, Event{Action: "delivery.failed", EntityType: "delivery", EntityID: did, MerchantID: o.merchant, Reason: note,
			Summary: fmt.Sprintf("{actor} marked %s failed (%s)", orderRef(o.number), strings.ReplaceAll(in.Reason, "_", " ")),
			Meta:    map[string]any{"order_id": o.id, "order_number": o.number, "failure_reason": in.Reason, "by_admin": true, "strike": strikeableReason[in.Reason]}})
		return err
	})
}

// notifyRider sends the delivery_updated notification to the delivery's rider (and the shop and customer).
func (s *Service) notifyRider(ctx context.Context, tx pgx.Tx, o *orderLock, did string, rider *string) error {
	var user string
	if rider != nil {
		u, err := s.riderUser(ctx, tx, *rider)
		if err != nil {
			return err
		}
		user = u
	}
	return s.notify(ctx, tx, realtime.Event{Event: "delivery_updated", MerchantID: o.merchant, OrderID: o.id, OrderNumber: o.number, DeliveryID: did, RiderUserID: user, CustomerID: o.customer})
}

type AdminOverrideInput struct {
	Reason       string `json:"reason"`
	CODCollected bool   `json:"cod_collected"`
}

// AdminOverrideDelivery completes an 'arrived' delivery without the customer's code. Event delivery.overridden.
func (s *Service) AdminOverrideDelivery(ctx context.Context, orderID string, in AdminOverrideInput) (*AdminOrder, error) {
	reason, err := RequireReason(in.Reason)
	if err != nil {
		return nil, err
	}
	return s.adminOrderAction(ctx, orderID, func(tx pgx.Tx, o *orderLock) error {
		if o.d == nil || o.d.status != "arrived" {
			return ErrInvalidTransition
		}
		var owed bool
		var cod string
		if err := tx.QueryRow(ctx, `select coalesce(cod_amount, 0) > 0, coalesce(cod_amount, 0)::text from deliveries where id = $1`, o.d.id).Scan(&owed, &cod); err != nil {
			return err
		}
		if owed && !in.CODCollected {
			return invalid("Confirm the cash was collected.")
		}
		if err := s.overrideLocked(ctx, tx, o, actorOf(ctx).id, reason); err != nil {
			return err
		}
		summary := fmt.Sprintf("{actor} completed %s without the code", orderRef(o.number))
		if owed && in.CODCollected {
			summary += " · ₹" + strings.TrimSuffix(cod, ".00") + " collected"
		}
		_, err := s.event(ctx, tx, Event{Action: "delivery.overridden", EntityType: "delivery", EntityID: o.d.id, MerchantID: o.merchant, Reason: reason,
			Summary: summary, Meta: map[string]any{"order_id": o.id, "order_number": o.number, "cod_collected": in.CODCollected, "cod_amount": cod, "by_admin": true}})
		return err
	})
}

// AdminCancelOrder cancels a placed/accepted/packing/ready order whose delivery is not picked up. Event order.cancelled.
func (s *Service) AdminCancelOrder(ctx context.Context, orderID string, in ReasonInput) (*AdminOrder, error) {
	reason, err := RequireReason(in.Reason)
	if err != nil {
		return nil, err
	}
	return s.adminOrderAction(ctx, orderID, func(tx pgx.Tx, o *orderLock) error {
		var did *string
		if o.d != nil {
			did = &o.d.id
		}
		if err := s.cancelOrder(ctx, tx, o, "admin: "+reason, true, "placed", "accepted", "packing", "ready"); errors.Is(err, errNotCancelable) {
			return ErrInvalidTransition
		} else if err != nil {
			return err
		}
		_, err := s.event(ctx, tx, Event{Action: "order.cancelled", EntityType: "order", EntityID: o.id, MerchantID: o.merchant, Reason: reason,
			Summary: fmt.Sprintf("{actor} cancelled %s", orderRef(o.number)),
			Meta:    map[string]any{"order_number": o.number, "delivery_id": did, "by_admin": true}})
		return err
	})
}

type AdminRider struct {
	RiderID       string      `json:"rider_id"`
	UserID        string      `json:"user_id"`
	Name          string      `json:"name"`
	Phone         string      `json:"phone"`  // masked
	Status        string      `json:"status"` // online | offline | disabled
	LastSeenAt    *time.Time  `json:"last_seen_at"`
	Delivered     int         `json:"delivered_today"`
	Failed        int         `json:"failed_today"`
	CashCollected json.Number `json:"cash_collected_today"`
}

// AdminRiders lists riders with today's (Asia/Kolkata) counts. onlineOnly drops offline and disabled riders (assign picker).
func (s *Service) AdminRiders(ctx context.Context, onlineOnly bool) ([]AdminRider, error) {
	rows, err := s.Pool.Query(ctx, `with t as (select (date_trunc('day', now() at time zone 'Asia/Kolkata') at time zone 'Asia/Kolkata') as day)
		select r.id, u.id, u.name, u.phone,
			case when r.disabled_at is not null or u.blocked_at is not null then 'disabled' when r.is_online then 'online' else 'offline' end st,
			r.last_seen_at,
			(select count(*) from deliveries d, t where d.rider_id = r.id and d.status = 'delivered' and d.delivered_at >= t.day)::int,
			(select count(*) from deliveries d, t where d.rider_id = r.id and d.status = 'failed' and d.failed_at >= t.day)::int,
			(select coalesce(sum(d.cod_amount), 0) from deliveries d, t where d.rider_id = r.id and d.status = 'delivered' and d.delivered_at >= t.day and d.cod_collected_at is not null)::numeric(12, 2)::text
		from riders r join users u on u.id = r.user_id order by u.name, r.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AdminRider{}
	for rows.Next() {
		var r AdminRider
		var phone string
		if err := rows.Scan(&r.RiderID, &r.UserID, &r.Name, &phone, &r.Status, &r.LastSeenAt, &r.Delivered, &r.Failed, &r.CashCollected); err != nil {
			return nil, err
		}
		if onlineOnly && r.Status != "online" {
			continue
		}
		r.Phone = MaskPhone(phone)
		out = append(out, r)
	}
	return out, rows.Err()
}

type AdminProduct struct {
	ProductID  string `json:"product_id"`
	Name       string `json:"name"`
	MerchantID string `json:"merchant_id"`
	Shop       string `json:"shop"`
	SoldToday  int    `json:"sold_today"`
	SoldWeek   int    `json:"sold_week"`
	StockQty   int    `json:"stock_qty"`
}

// AdminProducts is the read-only Products & stock list. filter: low (1..5 left), out, best (sold in the window, most first; items with no sales in it are left out; window=week (default) or today), slow (least first).
func (s *Service) AdminProducts(ctx context.Context, filter, merchant, window string, limit int) ([]AdminProduct, error) {
	cond, order := "true", "m.name, p.name, p.id"
	switch filter {
	case "":
	case "low":
		cond, order = fmt.Sprintf("p.stock_qty between 1 and %d", lowStockMax), "p.stock_qty, p.name, p.id"
	case "out":
		cond = "p.stock_qty = 0"
	case "best":
		switch window {
		case "", "week":
			cond, order = "w.qty > 0", "w.qty desc, p.name, p.id"
		case "today":
			cond, order = "w.today > 0", "w.today desc, w.qty desc, p.name, p.id"
		default:
			return nil, invalid("window must be today or week.")
		}
	case "slow":
		order = "coalesce(w.qty, 0), p.name, p.id"
	default:
		return nil, invalid("filter must be low, out, best or slow.")
	}
	if merchant != "" {
		if _, err := uuid.Parse(merchant); err != nil {
			return nil, invalid("merchant_id must be a UUID.")
		}
	}
	if limit < 1 || limit > 200 {
		limit = 50
	}
	rows, err := s.Pool.Query(ctx, `with sold as (
			select oi.product_id, oi.quantity, o.created_at from order_items oi join orders o on o.id = oi.order_id where o.status <> 'cancelled'
			and o.created_at >= now() - interval '7 days'),
		w as (select product_id, sum(quantity)::int qty, coalesce(sum(quantity) filter (where created_at >= date_trunc('day', now() at time zone 'Asia/Kolkata') at time zone 'Asia/Kolkata'), 0)::int today from sold group by product_id)
		select p.id, p.name, p.merchant_id, m.name, coalesce(w.today, 0), coalesce(w.qty, 0), p.stock_qty
		from products p join merchants m on m.id = p.merchant_id left join w on w.product_id = p.id
		where p.is_active and `+cond+` and ($1::uuid is null or p.merchant_id = $1) order by `+order+` limit $2`, nullUUID(merchant), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AdminProduct{}
	for rows.Next() {
		var p AdminProduct
		if err := rows.Scan(&p.ProductID, &p.Name, &p.MerchantID, &p.Shop, &p.SoldToday, &p.SoldWeek, &p.StockQty); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

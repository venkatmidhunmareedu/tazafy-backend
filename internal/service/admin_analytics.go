// Admin analytics: read-only queries (T7). Day/week/month boundaries are Asia/Kolkata; all orders are COD.
// Sales are bucketed by deliveries.delivered_at, failures by deliveries.failed_at, orders by orders.created_at.
// 'cancelled' deliveries never count as failures. No writes, so no events.
package service

import (
	"context"
	"net/http"
	"time"
)

// Thresholds holds every analytics cutoff in one place.
type Thresholds struct {
	FlagOrders    int           // distinct refused/not_found orders to flag a customer
	FlagWindow    time.Duration // look-back for flagging
	BurstFails    int           // failed logins from one phone ...
	BurstWindow   time.Duration // ... within this window
	BurstLookback time.Duration // bursts shown on Needs attention
}

var AnalyticsThresholds = Thresholds{FlagOrders: 2,
	FlagWindow: 30 * 24 * time.Hour, BurstFails: 5, BurstWindow: 10 * time.Minute, BurstLookback: 24 * time.Hour}

// IST has no DST, so a fixed zone is exact and needs no tzdata on the host.
var IST = time.FixedZone("Asia/Kolkata", 5*3600+1800)

var errBadPeriod = fail(http.StatusBadRequest, "invalid_period", "period must be today, week or month.")

// Range is a half-open [From, To) time range.
type Range struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

// PeriodRanges returns the current and previous calendar period (IST; week starts Monday) containing now.
func PeriodRanges(period string, now time.Time) (cur, prev Range, err error) {
	n := now.In(IST)
	d := time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, IST)
	switch period {
	case "", "today":
		cur = Range{d, d.AddDate(0, 0, 1)}
		prev = Range{d.AddDate(0, 0, -1), d}
	case "week":
		s := d.AddDate(0, 0, -((int(d.Weekday()) + 6) % 7))
		cur = Range{s, s.AddDate(0, 0, 7)}
		prev = Range{s.AddDate(0, 0, -7), s}
	case "month":
		s := time.Date(n.Year(), n.Month(), 1, 0, 0, 0, 0, IST)
		cur = Range{s, s.AddDate(0, 1, 0)}
		prev = Range{s.AddDate(0, -1, 0), s}
	default:
		err = errBadPeriod
	}
	return
}

type Pair[T any] struct {
	Current  T `json:"current"`
	Previous T `json:"previous"`
}

type Summary struct {
	Period           string       `json:"period"`
	Range            Range        `json:"range"`
	PreviousRange    Range        `json:"previous_range"`
	Sales            Pair[string] `json:"sales"`
	Delivered        Pair[int]    `json:"delivered"`
	AvgOrder         Pair[string] `json:"avg_order"`
	Orders           Pair[int]    `json:"orders"`
	FailedCOD        Pair[int]    `json:"failed_cod"`
	FailedCODAmount  Pair[string] `json:"failed_cod_amount"`
	NewCustomers     Pair[int]    `json:"new_customers"`
	TrustedCustomers Pair[int]    `json:"trusted_customers"`
	PendingOrders    int          `json:"pending_orders"` // right now: placed, accepted, packing, ready, minus orders whose delivery already ended
	FlaggedCustomers int          `json:"flagged_customers"`
}

// merchant filter: empty string means all shops.
const mf = `($1 = '' or o.merchant_id = nullif($1, '')::uuid)`

func (s *Service) AnalyticsSummary(ctx context.Context, period, merchantID string) (*Summary, error) {
	cur, prev, err := PeriodRanges(period, time.Now())
	if err != nil {
		return nil, err
	}
	if period == "" {
		period = "today"
	}
	out := &Summary{Period: period, Range: cur, PreviousRange: prev}
	p, c := &prev, &cur
	// Args: $1 merchant, $2 prev.From, $3 cur.From (= prev.To), $4 cur.To.
	args := []any{merchantID, p.From, c.From, c.To}

	// Sales + delivered, via deliveries_delivered_at_idx.
	var sc, sp, ac, ap string
	err = s.Pool.QueryRow(ctx, `select
		coalesce(sum(o.total_amount) filter (where d.delivered_at >= $3), 0)::text,
		coalesce(sum(o.total_amount) filter (where d.delivered_at < $3), 0)::text,
		count(*) filter (where d.delivered_at >= $3), count(*) filter (where d.delivered_at < $3)
		from deliveries d join orders o on o.id = d.order_id
		where d.status = 'delivered' and d.delivered_at >= $2 and d.delivered_at < $4 and `+mf, args...).
		Scan(&sc, &sp, &out.Delivered.Current, &out.Delivered.Previous)
	if err != nil {
		return nil, err
	}
	out.Sales = Pair[string]{sc, sp}
	if err = s.Pool.QueryRow(ctx, `select
		case when $1::int = 0 then '0.00' else round($2::numeric / $1::int, 2)::text end,
		case when $3::int = 0 then '0.00' else round($4::numeric / $3::int, 2)::text end`,
		out.Delivered.Current, sc, out.Delivered.Previous, sp).Scan(&ac, &ap); err != nil {
		return nil, err
	}
	out.AvgOrder = Pair[string]{ac, ap}

	// Orders by created_at, via orders_created_at_idx.
	if err = s.Pool.QueryRow(ctx, `select count(*) filter (where o.created_at >= $3), count(*) filter (where o.created_at < $3)
		from orders o where o.created_at >= $2 and o.created_at < $4 and `+mf, args...).
		Scan(&out.Orders.Current, &out.Orders.Previous); err != nil {
		return nil, err
	}

	// Failed COD (not cancelled), via deliveries_failed_at_idx.
	var fc, fp string
	if err = s.Pool.QueryRow(ctx, `select
		count(*) filter (where d.failed_at >= $3), count(*) filter (where d.failed_at < $3),
		coalesce(sum(o.total_amount) filter (where d.failed_at >= $3), 0)::text,
		coalesce(sum(o.total_amount) filter (where d.failed_at < $3), 0)::text
		from deliveries d join orders o on o.id = d.order_id
		where d.status = 'failed' and d.failed_at >= $2 and d.failed_at < $4 and `+mf, args...).
		Scan(&out.FailedCOD.Current, &out.FailedCOD.Previous, &fc, &fp); err != nil {
		return nil, err
	}
	out.FailedCODAmount = Pair[string]{fc, fp}

	// New customers: first order (at this shop when filtered, else anywhere) falls in the period.
	if err = s.Pool.QueryRow(ctx, `select count(*) filter (where f >= $3), count(*) filter (where f < $3) from (
		select min(o.created_at) f from orders o where `+mf+` group by o.customer_id) x
		where f >= $2 and f < $4`, args...).Scan(&out.NewCustomers.Current, &out.NewCustomers.Previous); err != nil {
		return nil, err
	}
	// Now trusted: merchant_customers.trusted_at in the period.
	if err = s.Pool.QueryRow(ctx, `select count(distinct user_id) filter (where trusted_at >= $3), count(distinct user_id) filter (where trusted_at < $3)
		from merchant_customers where trusted_at >= $2 and trusted_at < $4 and ($1 = '' or merchant_id = nullif($1, '')::uuid)`, args...).
		Scan(&out.TrustedCustomers.Current, &out.TrustedCustomers.Previous); err != nil {
		return nil, err
	}
	if err = s.Pool.QueryRow(ctx, `select count(*) from orders o left join deliveries d on d.order_id = o.id
		where o.status in ('placed','accepted','packing','ready') and (d.id is null or d.status not in ('delivered', 'failed', 'cancelled')) and `+mf, merchantID).Scan(&out.PendingOrders); err != nil {
		return nil, err
	}
	fl, err := s.flaggedCount(ctx)
	out.FlaggedCustomers = fl
	return out, err
}

type HourBucket struct {
	Hour   int    `json:"hour"` // 0-23 IST
	Orders int    `json:"orders"`
	Sales  string `json:"sales"`
}

// AnalyticsHourly returns 24 IST hour buckets for the period: orders by created_at, sales by delivered_at.
func (s *Service) AnalyticsHourly(ctx context.Context, period, merchantID string) ([]HourBucket, error) {
	cur, _, err := PeriodRanges(period, time.Now())
	if err != nil {
		return nil, err
	}
	out := make([]HourBucket, 24)
	for i := range out {
		out[i] = HourBucket{Hour: i, Sales: "0.00"}
	}
	rows, err := s.Pool.Query(ctx, `select extract(hour from o.created_at at time zone 'Asia/Kolkata')::int, count(*)
		from orders o where o.created_at >= $2 and o.created_at < $3 and `+mf+` group by 1`, merchantID, cur.From, cur.To)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var h, n int
		if err := rows.Scan(&h, &n); err != nil {
			rows.Close()
			return nil, err
		}
		out[h].Orders = n
	}
	rows.Close()
	if rows.Err() != nil {
		return nil, rows.Err()
	}
	rows, err = s.Pool.Query(ctx, `select extract(hour from d.delivered_at at time zone 'Asia/Kolkata')::int, sum(o.total_amount)::text
		from deliveries d join orders o on o.id = d.order_id
		where d.status = 'delivered' and d.delivered_at >= $2 and d.delivered_at < $3 and `+mf+` group by 1`, merchantID, cur.From, cur.To)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var h int
		var v string
		if err := rows.Scan(&h, &v); err != nil {
			return nil, err
		}
		out[h].Sales = v
	}
	return out, rows.Err()
}

type DayBucket struct {
	Date        string  `json:"date"` // IST yyyy-mm-dd
	Orders      int     `json:"orders"`
	Delivered   int     `json:"delivered"`
	Sales       string  `json:"sales"`
	Failed      int     `json:"failed"`
	FailureRate float64 `json:"failure_rate"` // failed / (delivered + failed); 0 when none
}

// AnalyticsSeries returns one bucket per IST day of the period (week or month; today gives one day).
func (s *Service) AnalyticsSeries(ctx context.Context, period, merchantID string) ([]DayBucket, error) {
	cur, _, err := PeriodRanges(period, time.Now())
	if err != nil {
		return nil, err
	}
	idx := map[string]*DayBucket{}
	var out []DayBucket
	for d := cur.From; d.Before(cur.To); d = d.AddDate(0, 0, 1) {
		out = append(out, DayBucket{Date: d.Format("2006-01-02"), Sales: "0.00"})
	}
	for i := range out {
		idx[out[i].Date] = &out[i]
	}
	day := func(col string) string { return `to_char(` + col + ` at time zone 'Asia/Kolkata', 'YYYY-MM-DD')` }
	q := func(sql string, each func(day string, r interface{ Scan(...any) error }) error) error {
		rows, err := s.Pool.Query(ctx, sql, merchantID, cur.From, cur.To)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := each("", rows); err != nil {
				return err
			}
		}
		return rows.Err()
	}
	err = q(`select `+day("o.created_at")+`, count(*) from orders o where o.created_at >= $2 and o.created_at < $3 and `+mf+` group by 1`,
		func(_ string, r interface{ Scan(...any) error }) error {
			var d string
			var n int
			if err := r.Scan(&d, &n); err != nil {
				return err
			}
			if b := idx[d]; b != nil {
				b.Orders = n
			}
			return nil
		})
	if err != nil {
		return nil, err
	}
	err = q(`select `+day("d.delivered_at")+`, count(*), sum(o.total_amount)::text from deliveries d join orders o on o.id = d.order_id
		where d.status = 'delivered' and d.delivered_at >= $2 and d.delivered_at < $3 and `+mf+` group by 1`,
		func(_ string, r interface{ Scan(...any) error }) error {
			var d, v string
			var n int
			if err := r.Scan(&d, &n, &v); err != nil {
				return err
			}
			if b := idx[d]; b != nil {
				b.Delivered, b.Sales = n, v
			}
			return nil
		})
	if err != nil {
		return nil, err
	}
	err = q(`select `+day("d.failed_at")+`, count(*) from deliveries d join orders o on o.id = d.order_id
		where d.status = 'failed' and d.failed_at >= $2 and d.failed_at < $3 and `+mf+` group by 1`,
		func(_ string, r interface{ Scan(...any) error }) error {
			var d string
			var n int
			if err := r.Scan(&d, &n); err != nil {
				return err
			}
			if b := idx[d]; b != nil {
				b.Failed = n
			}
			return nil
		})
	if err != nil {
		return nil, err
	}
	for i := range out {
		if t := out[i].Delivered + out[i].Failed; t > 0 {
			out[i].FailureRate = float64(out[i].Failed) / float64(t)
		}
	}
	return out, nil
}

type ShopStat struct {
	MerchantID  string  `json:"merchant_id"`
	Name        string  `json:"name"`
	Orders      int     `json:"orders"`
	Delivered   int     `json:"delivered"`
	Sales       string  `json:"sales"`
	Failed      int     `json:"failed"`
	FailureRate float64 `json:"failure_rate"`
}

// AnalyticsShops is the per-shop breakdown for the period (every shop, zeros included).
func (s *Service) AnalyticsShops(ctx context.Context, period string) ([]ShopStat, error) {
	cur, _, err := PeriodRanges(period, time.Now())
	if err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, `select m.id, m.name,
		(select count(*) from orders o where o.merchant_id = m.id and o.created_at >= $1 and o.created_at < $2),
		(select count(*) from deliveries d join orders o on o.id = d.order_id where o.merchant_id = m.id and d.status = 'delivered' and d.delivered_at >= $1 and d.delivered_at < $2),
		(select coalesce(sum(o.total_amount), 0)::text from deliveries d join orders o on o.id = d.order_id where o.merchant_id = m.id and d.status = 'delivered' and d.delivered_at >= $1 and d.delivered_at < $2),
		(select count(*) from deliveries d join orders o on o.id = d.order_id where o.merchant_id = m.id and d.status = 'failed' and d.failed_at >= $1 and d.failed_at < $2)
		from merchants m order by m.name, m.id`, cur.From, cur.To)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ShopStat{}
	for rows.Next() {
		var x ShopStat
		if err := rows.Scan(&x.MerchantID, &x.Name, &x.Orders, &x.Delivered, &x.Sales, &x.Failed); err != nil {
			return nil, err
		}
		if t := x.Delivered + x.Failed; t > 0 {
			x.FailureRate = float64(x.Failed) / float64(t)
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

type RiderStat struct {
	RiderID       string   `json:"rider_id"`
	Name          string   `json:"name"`
	IsOnline      bool     `json:"is_online"`
	Delivered     int      `json:"delivered"`
	Failed        int      `json:"failed"`
	FailureRate   float64  `json:"failure_rate"`    // failed / (delivered + failed), cancelled excluded
	AvgDeliverSec *float64 `json:"avg_deliver_sec"` // avg delivered_at - picked_up_at; null when unknown
}

// RiderOverall is the all-rider total for the period.
type RiderOverall struct {
	Delivered     int      `json:"delivered"`
	Failed        int      `json:"failed"`
	FailureRate   float64  `json:"failure_rate"`
	AvgDeliverSec *float64 `json:"avg_deliver_sec"`
}

// RiderStats is the GET /analytics/riders response.
type RiderStats struct {
	Items   []RiderStat  `json:"items"`
	Overall RiderOverall `json:"overall"`
}

// AnalyticsRiderStats returns the per-rider list plus the overall totals for the period.
func (s *Service) AnalyticsRiderStats(ctx context.Context, period string) (*RiderStats, error) {
	items, err := s.AnalyticsRiders(ctx, period)
	if err != nil {
		return nil, err
	}
	cur, _, _ := PeriodRanges(period, time.Now())
	o := RiderOverall{}
	err = s.Pool.QueryRow(ctx, `select count(*) filter (where d.status = 'delivered'), count(*) filter (where d.status = 'failed'),
		(avg(extract(epoch from d.delivered_at - d.picked_up_at)) filter (where d.status = 'delivered' and d.picked_up_at is not null))::float8
		from deliveries d where d.rider_id is not null and (
			(d.status = 'delivered' and d.delivered_at >= $1 and d.delivered_at < $2) or
			(d.status = 'failed' and d.failed_at >= $1 and d.failed_at < $2))`, cur.From, cur.To).Scan(&o.Delivered, &o.Failed, &o.AvgDeliverSec)
	if err != nil {
		return nil, err
	}
	if n := o.Delivered + o.Failed; n > 0 {
		o.FailureRate = float64(o.Failed) / float64(n)
	}
	return &RiderStats{Items: items, Overall: o}, nil
}

// AnalyticsRiders lists riders with activity in the period.
func (s *Service) AnalyticsRiders(ctx context.Context, period string) ([]RiderStat, error) {
	cur, _, err := PeriodRanges(period, time.Now())
	if err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, `select r.id, u.name, r.is_online, x.delivered, x.failed, x.avg_sec
		from (select d.rider_id,
			count(*) filter (where d.status = 'delivered') delivered, count(*) filter (where d.status = 'failed') failed,
			(avg(extract(epoch from d.delivered_at - d.picked_up_at)) filter (where d.status = 'delivered' and d.picked_up_at is not null))::float8 avg_sec
			from deliveries d where d.rider_id is not null and (
				(d.status = 'delivered' and d.delivered_at >= $1 and d.delivered_at < $2) or
				(d.status = 'failed' and d.failed_at >= $1 and d.failed_at < $2))
			group by d.rider_id) x
		join riders r on r.id = x.rider_id join users u on u.id = r.user_id order by x.delivered + x.failed desc, u.name, r.id`, cur.From, cur.To)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RiderStat{}
	for rows.Next() {
		var x RiderStat
		if err := rows.Scan(&x.RiderID, &x.Name, &x.IsOnline, &x.Delivered, &x.Failed, &x.AvgDeliverSec); err != nil {
			return nil, err
		}
		if t := x.Delivered + x.Failed; t > 0 {
			x.FailureRate = float64(x.Failed) / float64(t)
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

type StuckOrder struct {
	OrderID     string    `json:"order_id"`
	OrderNumber int       `json:"order_number"`
	MerchantID  string    `json:"merchant_id"`
	Shop        string    `json:"shop"`
	Kind        string    `json:"kind"`   // placed | ready | arrived
	Status      string    `json:"status"` // the order's current status, e.g. packing
	Since       time.Time `json:"since"`
	Minutes     int       `json:"minutes"`
}

type LoginBurst struct {
	Phone    string    `json:"phone"` // masked
	Failures int       `json:"failures"`
	LastAt   time.Time `json:"last_at"`
}

type Attention struct {
	Stuck        []StuckOrder      `json:"stuck_orders"`
	FlaggedCount int               `json:"flagged_count"`
	Flagged      []FlaggedCustomer `json:"flagged_customers"`
	LoginBursts  []LoginBurst      `json:"login_bursts"`
}

// stuckSQL: rows with null status times never match (null comparison is not true).
const stuckSQL = `select o.id, o.order_number, o.merchant_id, m.name, k.kind, o.status, k.since, floor(extract(epoch from now() - k.since) / 60)::int
	from (
		select o.id oid, 'placed' kind, o.created_at since from orders o
			where o.status = 'placed' and o.created_at < now() - make_interval(secs => $1)
		union all
		select o.id, 'ready', o.ready_at from orders o
			where o.status = 'ready' and o.ready_at < now() - make_interval(secs => $2)
			and not exists (select 1 from deliveries d where d.order_id = o.id and d.status in ('accepted', 'picked_up', 'arrived', 'delivered', 'failed'))
		union all
		select d.order_id, 'arrived', d.arrived_at from deliveries d
			where d.status = 'arrived' and d.arrived_at < now() - make_interval(secs => $3)
	) k join orders o on o.id = k.oid join merchants m on m.id = o.merchant_id
	order by k.since, o.id`

func (s *Service) StuckOrders(ctx context.Context) ([]StuckOrder, error) {
	st := s.stuck()
	rows, err := s.Pool.Query(ctx, stuckSQL, st.Placed.Seconds(), st.Ready.Seconds(), st.Arrived.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StuckOrder{}
	for rows.Next() {
		var x StuckOrder
		if err := rows.Scan(&x.OrderID, &x.OrderNumber, &x.MerchantID, &x.Shop, &x.Kind, &x.Status, &x.Since, &x.Minutes); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

type CustomerFailure struct {
	OrderID     string    `json:"order_id"`
	OrderNumber int       `json:"order_number"`
	MerchantID  string    `json:"merchant_id"`
	Shop        string    `json:"shop"`
	Reason      string    `json:"reason"` // refused | not_found | other
	Amount      string    `json:"amount"`
	FailedAt    time.Time `json:"failed_at"`
}

type FlaggedCustomer struct {
	UserID      string            `json:"user_id"`
	Name        string            `json:"name"`
	Phone       string            `json:"phone"`        // masked
	FailedCount int               `json:"failed_count"` // distinct refused/not_found orders
	LastFailed  time.Time         `json:"last_failed_at"`
	Failures    []CustomerFailure `json:"failures"` // every failed delivery in the window, any reason
}

// flaggedWhere: failed deliveries (cancelled excluded) in the flag window. $1 = window start, $2 = min distinct orders.
const flaggedIDs = `select o.customer_id from deliveries d join orders o on o.id = d.order_id
	where d.status = 'failed' and d.failed_at >= $1 and d.failure_reason in ('refused', 'not_found')
	group by o.customer_id having count(distinct o.id) >= $2`

func (s *Service) flaggedCount(ctx context.Context) (int, error) {
	t := AnalyticsThresholds
	var n int
	err := s.Pool.QueryRow(ctx, `select count(*) from (`+flaggedIDs+`) x`, time.Now().Add(-t.FlagWindow), t.FlagOrders).Scan(&n)
	return n, err
}

// FlaggedCustomers lists flagged customers (most failures first) with all their failures in the window.
func (s *Service) FlaggedCustomers(ctx context.Context) ([]FlaggedCustomer, error) {
	t := AnalyticsThresholds
	rows, err := s.Pool.Query(ctx, `select u.id, u.name, u.phone, o.id, o.order_number, o.merchant_id, m.name, d.failure_reason, o.total_amount::text, d.failed_at
		from deliveries d join orders o on o.id = d.order_id join users u on u.id = o.customer_id join merchants m on m.id = o.merchant_id
		where d.status = 'failed' and d.failed_at >= $1 and o.customer_id in (`+flaggedIDs+`)
		order by u.id, d.failed_at desc`, time.Now().Add(-t.FlagWindow), t.FlagOrders)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FlaggedCustomer{}
	for rows.Next() {
		var uid, name, phone string
		var f CustomerFailure
		var reason *string
		if err := rows.Scan(&uid, &name, &phone, &f.OrderID, &f.OrderNumber, &f.MerchantID, &f.Shop, &reason, &f.Amount, &f.FailedAt); err != nil {
			return nil, err
		}
		if reason != nil {
			f.Reason = *reason
		}
		if len(out) == 0 || out[len(out)-1].UserID != uid {
			out = append(out, FlaggedCustomer{UserID: uid, Name: name, Phone: MaskPhone(phone), LastFailed: f.FailedAt})
		}
		c := &out[len(out)-1]
		c.Failures = append(c.Failures, f)
		if f.Reason == "refused" || f.Reason == "not_found" {
			c.FailedCount++
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Order by count desc, then most recent failure.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && (out[j].FailedCount > out[j-1].FailedCount ||
			out[j].FailedCount == out[j-1].FailedCount && out[j].LastFailed.After(out[j-1].LastFailed)); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out, nil
}

// LoginBursts finds phones with >= BurstFails auth.login_failed rows inside any BurstWindow in the lookback.
func (s *Service) LoginBursts(ctx context.Context) ([]LoginBurst, error) {
	t := AnalyticsThresholds
	rows, err := s.Pool.Query(ctx, `select phone, max(c)::int, max(at) from (
		select meta ->> 'phone' phone, at, count(*) over (partition by meta ->> 'phone' order by at
			range between make_interval(secs => $2) preceding and current row) c
		from activity_log where action like 'auth.%' and action = 'auth.login_failed' and meta ->> 'phone' is not null and at > now() - make_interval(secs => $3)) x
		where c >= $1 group by phone order by max(at) desc`, t.BurstFails, t.BurstWindow.Seconds(), t.BurstLookback.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LoginBurst{}
	for rows.Next() {
		var b LoginBurst
		var phone string
		if err := rows.Scan(&phone, &b.Failures, &b.LastAt); err != nil {
			return nil, err
		}
		b.Phone = MaskPhone(phone)
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Service) AnalyticsAttention(ctx context.Context) (*Attention, error) {
	st, err := s.StuckOrders(ctx)
	if err != nil {
		return nil, err
	}
	fl, err := s.FlaggedCustomers(ctx)
	if err != nil {
		return nil, err
	}
	lb, err := s.LoginBursts(ctx)
	if err != nil {
		return nil, err
	}
	return &Attention{Stuck: st, FlaggedCount: len(fl), Flagged: fl, LoginBursts: lb}, nil
}

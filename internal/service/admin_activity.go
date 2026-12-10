// Admin activity: the activity feed (T5, T8 may extend). Read-only, so no events; every mutation elsewhere writes its own.
package service

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type ActivityEntry struct {
	ID             int64           `json:"id"`
	At             time.Time       `json:"at"`
	Kind           string          `json:"kind"`
	Action         string          `json:"action"`
	ActorID        *string         `json:"actor_id"`
	ActorName      *string         `json:"actor_name"`
	ActorRole      *string         `json:"actor_role"`
	ActorRoleLabel string          `json:"actor_role_label"` // "platform owner", "shop owner", "rider", "customer", "system"...
	App            *string         `json:"app"`
	MerchantID     *string         `json:"merchant_id"`
	EntityType     *string         `json:"entity_type"`
	EntityID       *string         `json:"entity_id"`
	EntityLabel    *string         `json:"entity_label"` // "#TZ-13", a person's or shop's name; null when the record is gone
	Summary        string          `json:"summary"`
	Reason         string          `json:"reason,omitempty"`
	Before         map[string]any  `json:"before,omitempty"`
	After          map[string]any  `json:"after,omitempty"`
	Meta           map[string]any  `json:"meta,omitempty"`
	Changes        []FieldChange   `json:"changes"`                 // change rows: only the fields that really changed; null for events
	DirectChange   bool            `json:"direct_change,omitempty"` // a change made outside the app ("Direct database change")
	Details        []ActivityEntry `json:"details,omitempty"`
	Txid           string          `json:"txid"` // entries of one transaction share it
	txid           int64
}

type ActivityFilter struct {
	Kind, ActorRole, ActorID, EntityType, EntityID, MerchantID, ActionPrefix, App, Q, From, To string
	SubjectID                                                                                  string // rows by OR about this person/shop
}

type ActivityPage struct {
	Items      []ActivityEntry `json:"items"`
	NextCursor string          `json:"next_cursor,omitempty"`
}

type activityCursor struct{ ID int64 }

var roleAliases = map[string][]string{"shop": {"shop_staff", "shop_owner"}, "admin": {"admin", "platform_owner"}}

func parseWhen(v string, endOfDay bool) (*time.Time, error) {
	if v == "" {
		return nil, nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return &t, nil
	}
	ist := time.FixedZone("IST", 5*3600+1800)
	t, err := time.ParseInLocation("2006-01-02", v, ist)
	if err != nil {
		return nil, invalid("from and to must be RFC 3339 times or YYYY-MM-DD dates.")
	}
	if endOfDay {
		t = t.AddDate(0, 0, 1)
	}
	return &t, nil
}

const activityCols = `a.id, a.at, a.txid, a.kind, a.action, a.actor_user_id::text, au.name, a.actor_role, a.app, a.merchant_id::text,
	a.entity_type, a.entity_id, coalesce(a.summary, ''), a.before, a.after, a.meta`

func scanEntry(row pgx.Row) (ActivityEntry, error) {
	var e ActivityEntry
	err := row.Scan(&e.ID, &e.At, &e.txid, &e.Kind, &e.Action, &e.ActorID, &e.ActorName, &e.ActorRole, &e.App, &e.MerchantID,
		&e.EntityType, &e.EntityID, &e.Summary, &e.Before, &e.After, &e.Meta)
	e.Txid = strconv.FormatInt(e.txid, 10)
	return e, err
}

// finish derives the display fields; mask hides phones and addresses (list responses).
func (e *ActivityEntry) finish(mask bool) {
	if r, ok := e.Meta["reason"].(string); ok {
		e.Reason = r
	}
	if mask {
		et := ""
		if e.EntityType != nil {
			et = *e.EntityType
		}
		maskValues(et, e.Before)
		maskValues(et, e.After)
		if p, ok := e.Meta["phone"].(string); ok {
			e.Meta["phone"] = MaskPhone(p)
		}
	}
}

func maskValues(entity string, m map[string]any) {
	for k, v := range m {
		str, ok := v.(string)
		switch {
		case !ok:
		case k == "phone" || k == "customer_phone" || (entity == "auth_identity" && k == "subject" && phoneRe.MatchString(str)):
			m[k] = MaskPhone(str)
		case (entity == "order" && k == "address") || (entity == "address" && (k == "detail" || k == "label")):
			m[k] = "address changed"
		}
	}
}

type argList []any

func (a *argList) add(v any) string {
	*a = append(*a, v)
	return fmt.Sprintf("$%d", len(*a))
}

// AdminActivity returns the feed: named events plus change rows whose txid has no named event; the change rows of an
// event's transaction come nested under it as details. Newest first, cursor paged.
func (s *Service) AdminActivity(ctx context.Context, f ActivityFilter, cursor string, limit int) (*ActivityPage, error) {
	var args argList
	where := []string{`(a.kind = 'event' or not exists (select 1 from activity_log e where e.txid = a.txid and e.kind = 'event'))`}
	eq := func(col, v string) {
		if v != "" {
			where = append(where, col+" = "+args.add(v))
		}
	}
	if f.Kind != "" && f.Kind != "event" && f.Kind != "change" {
		return nil, invalid("kind must be event or change.")
	}
	eq("a.kind", f.Kind)
	eq("a.actor_user_id::text", f.ActorID)
	eq("a.entity_type", f.EntityType)
	eq("a.entity_id", f.EntityID)
	eq("a.merchant_id::text", f.MerchantID)
	if f.App != "" {
		where = append(where, "a.app = any("+args.add(strings.Split(f.App, ","))+"::text[])")
	}
	if f.ActorRole != "" {
		var roles []string
		for _, r := range strings.Split(f.ActorRole, ",") {
			if al, ok := roleAliases[r]; ok {
				roles = append(roles, al...)
			} else {
				roles = append(roles, r)
			}
		}
		where = append(where, "a.actor_role = any("+args.add(roles)+"::text[])")
	}
	if f.ActionPrefix != "" {
		where = append(where, "starts_with(a.action, "+args.add(f.ActionPrefix)+")")
	}
	if f.SubjectID != "" {
		p := args.add(f.SubjectID)
		where = append(where, fmt.Sprintf(`(a.actor_user_id::text = %[1]s or a.entity_id = %[1]s or a.merchant_id::text = %[1]s
			or a.meta ->> 'user_id' = %[1]s or a.meta ->> 'target_user_id' = %[1]s or a.meta ->> 'customer_id' = %[1]s
			or a.meta ->> 'rider_id' = %[1]s or a.meta ->> 'order_id' = %[1]s
			or coalesce(a.after, a.before) ->> 'user_id' = %[1]s or coalesce(a.after, a.before) ->> 'customer_id' = %[1]s
			or a.entity_id in (select id::text from riders where user_id::text = %[1]s)
			or a.meta ->> 'rider_id' in (select id::text from riders where user_id::text = %[1]s)
			or coalesce(a.after, a.before) ->> 'rider_id' in (select id::text from riders where user_id::text = %[1]s))`, p))
	}
	if f.Q != "" {
		if n, strict, ok := parseOrderQuery(f.Q); ok && strict {
			// order number: stored summaries say #TZ-n (older ones "#n"), meta has order_number, order/delivery rows point at the order
			np := args.add(int32(n))
			where = append(where, fmt.Sprintf(`(a.meta ->> 'order_number' = %[1]s::int::text
				or (a.entity_type = 'order' and a.entity_id in (select id::text from orders where order_number = %[1]s::int))
				or (a.entity_type = 'delivery' and a.entity_id in (select d.id::text from deliveries d join orders o on o.id = d.order_id where o.order_number = %[1]s::int)))`, np))
		} else {
			p := args.add(f.Q)
			cond := fmt.Sprintf(`strpos(lower(coalesce(a.summary, '')), lower(%[1]s)) > 0 or a.meta ->> 'phone' = %[1]s or a.entity_id = %[1]s`, p)
			if ok {
				cond += fmt.Sprintf(" or a.meta ->> 'order_number' = %s::int::text", args.add(int32(n)))
			}
			where = append(where, "("+cond+")")
		}
	}
	from, err := parseWhen(f.From, false)
	if err != nil {
		return nil, err
	}
	to, err := parseWhen(f.To, true)
	if err != nil {
		return nil, err
	}
	if from != nil {
		where = append(where, "a.at >= "+args.add(*from))
	}
	if to != nil {
		where = append(where, "a.at < "+args.add(*to))
	}
	if cursor != "" {
		var c activityCursor
		if err := DecodeCursor(cursor, &c); err != nil {
			return nil, err
		}
		where = append(where, "a.id < "+args.add(c.ID))
	}
	rows, err := s.Pool.Query(ctx, `select `+activityCols+` from activity_log a left join users au on au.id = a.actor_user_id where `+
		strings.Join(where, " and ")+` order by a.id desc limit `+args.add(limit+1), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pg := ActivityPage{Items: []ActivityEntry{}}
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, err
		}
		pg.Items = append(pg.Items, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(pg.Items) > limit {
		pg.Items = pg.Items[:limit]
		pg.NextCursor = EncodeCursor(activityCursor{ID: pg.Items[limit-1].ID})
	}
	var txids []int64
	for _, e := range pg.Items {
		if e.Kind == "event" {
			txids = append(txids, e.txid)
		}
	}
	details := map[int64][]ActivityEntry{}
	if len(txids) > 0 {
		dr, err := s.Pool.Query(ctx, `select `+activityCols+` from activity_log a left join users au on au.id = a.actor_user_id
			where a.kind = 'change' and a.txid = any($1) order by a.id`, txids)
		if err != nil {
			return nil, err
		}
		defer dr.Close()
		for dr.Next() {
			d, err := scanEntry(dr)
			if err != nil {
				return nil, err
			}
			details[d.txid] = append(details[d.txid], d)
		}
		if err := dr.Err(); err != nil {
			return nil, err
		}
	}
	var all []*ActivityEntry
	for i := range pg.Items {
		if pg.Items[i].Kind == "event" {
			pg.Items[i].Details = details[pg.Items[i].txid]
		}
		all = append(all, &pg.Items[i])
		for j := range pg.Items[i].Details {
			all = append(all, &pg.Items[i].Details[j])
		}
	}
	if err := s.decorate(ctx, all, true); err != nil {
		return nil, err
	}
	for _, e := range all {
		e.finish(true)
	}
	return &pg, nil
}

// AdminActivityEntry is the detail view: unmasked values and the nested changes of the same transaction.
func (s *Service) AdminActivityEntry(ctx context.Context, id int64) (*ActivityEntry, error) {
	e, err := scanEntry(s.Pool.QueryRow(ctx, `select `+activityCols+` from activity_log a left join users au on au.id = a.actor_user_id where a.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errMissing
	}
	if err != nil {
		return nil, err
	}
	all := []*ActivityEntry{&e}
	if e.Kind == "event" {
		rows, err := s.Pool.Query(ctx, `select `+activityCols+` from activity_log a left join users au on au.id = a.actor_user_id
			where a.kind = 'change' and a.txid = $1 order by a.id`, e.txid)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			d, err := scanEntry(rows)
			if err != nil {
				return nil, err
			}
			e.Details = append(e.Details, d)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		for i := range e.Details {
			all = append(all, &e.Details[i])
		}
	}
	if err := s.decorate(ctx, all, false); err != nil {
		return nil, err
	}
	for _, x := range all {
		x.finish(false)
	}
	return &e, nil
}

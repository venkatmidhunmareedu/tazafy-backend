// Admin shops, customers and per-shop trust (T5).
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
)

var shopPhoneRe = regexp.MustCompile(`^[6-9][0-9]{9}$`)

var ErrShopExists = fail(409, "shop_exists", "A shop with this name already exists.")

const todayStartSQL = `(date_trunc('day', now() at time zone 'Asia/Kolkata') at time zone 'Asia/Kolkata')`

type ShopItem struct {
	ID             string      `json:"id"`
	Name           string      `json:"name"`
	IsOpen         bool        `json:"is_open"`
	CODCapUnknown  json.Number `json:"cod_cap_unknown"`
	MinOrderAmount json.Number `json:"min_order_amount"`
	Phone          *string     `json:"phone"`
	Owner          *string     `json:"owner"`
	StaffCount     int         `json:"staff_count"`
	TodaySales     json.Number `json:"today_sales"`
	TodayOrders    int         `json:"today_orders"`
	CreatedAt      time.Time   `json:"created_at"`
	Lat            *float64    `json:"lat"` // set by the shop; the fee is off without it
	Lng            *float64    `json:"lng"`
	DeliverySettings
}

// DeliverySettings price a delivery. PerKm and BaseFee both 0 means free delivery.
type DeliverySettings struct {
	PerKm      float64  `json:"delivery_per_km"`
	BaseFee    float64  `json:"delivery_base_fee"`
	FreeKm     float64  `json:"delivery_free_km"`
	MaxKm      *float64 `json:"delivery_max_km"` // null: no limit
	RoadFactor float64  `json:"road_factor"`
}

func (d DeliverySettings) validate() error {
	switch {
	case d.PerKm < 0 || d.PerKm > 1000 || d.BaseFee < 0 || d.BaseFee > 10000:
		return invalid("fees must be between 0 and 1000 per km, and 0 and 10000 base.")
	case d.FreeKm < 0 || d.FreeKm > 100:
		return invalid("free distance must be 0 to 100 km.")
	case d.MaxKm != nil && (*d.MaxKm <= d.FreeKm || *d.MaxKm > 500):
		return invalid("furthest delivery must be more than the free distance, up to 500 km.")
	case d.RoadFactor < 1 || d.RoadFactor > 5:
		return invalid("backup multiplier must be 1 to 5.")
	}
	return nil
}

type ShopMember struct {
	UserID   string `json:"user_id"`
	Name     string `json:"name"`
	Phone    string `json:"phone"` // masked
	Role     string `json:"role"`
	Disabled bool   `json:"disabled"`
}

type ShopDetail struct {
	ShopItem
	Members []ShopMember `json:"members"`
	// Set on create only: the new owner's phone already had a password, which was left alone.
	OwnerPasswordKept bool `json:"owner_password_kept,omitempty"`
}

const shopSelect = `select m.id::text, m.name, m.is_open, m.cod_cap_unknown::text, m.min_order_amount::text, m.phone,
	(select u.name from merchant_members mm join users u on u.id = mm.user_id where mm.merchant_id = m.id and mm.role = 'owner' order by mm.created_at limit 1),
	(select count(*) from merchant_members where merchant_id = m.id),
	(select coalesce(sum(o.total_amount), 0)::text from orders o join deliveries d on d.order_id = o.id
		where o.merchant_id = m.id and d.status = 'delivered' and d.delivered_at >= ` + todayStartSQL + `),
	(select count(*) from orders where merchant_id = m.id and created_at >= ` + todayStartSQL + `),
	m.created_at, m.lat, m.lng, m.delivery_per_km, m.delivery_base_fee, m.delivery_free_km, m.delivery_max_km, m.road_factor from merchants m`

func scanShop(row pgx.Row) (ShopItem, error) {
	var it ShopItem
	err := row.Scan(&it.ID, &it.Name, &it.IsOpen, &it.CODCapUnknown, &it.MinOrderAmount, &it.Phone, &it.Owner, &it.StaffCount, &it.TodaySales, &it.TodayOrders, &it.CreatedAt,
		&it.Lat, &it.Lng, &it.PerKm, &it.BaseFee, &it.FreeKm, &it.MaxKm, &it.RoadFactor)
	return it, err
}

type shopCursor struct {
	At time.Time
	ID string
}

type ShopPage struct {
	Items      []ShopItem `json:"items"`
	NextCursor string     `json:"next_cursor,omitempty"`
}

func (s *Service) AdminShops(ctx context.Context, cursor string, limit int) (*ShopPage, error) {
	var cur shopCursor
	if cursor != "" {
		if err := DecodeCursor(cursor, &cur); err != nil {
			return nil, err
		}
	} else {
		cur.At = time.Unix(0, 0)
	}
	rows, err := s.Pool.Query(ctx, shopSelect+` where (m.created_at, m.id::text) > ($1, $2) order by m.created_at, m.id limit $3`, cur.At, cur.ID, limit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pg := ShopPage{Items: []ShopItem{}}
	for rows.Next() {
		it, err := scanShop(rows)
		if err != nil {
			return nil, err
		}
		pg.Items = append(pg.Items, it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(pg.Items) > limit {
		pg.Items = pg.Items[:limit]
		last := pg.Items[limit-1]
		pg.NextCursor = EncodeCursor(shopCursor{At: last.CreatedAt, ID: last.ID})
	}
	return &pg, nil
}

func (s *Service) AdminShop(ctx context.Context, id string) (*ShopDetail, error) {
	it, err := scanShop(s.Pool.QueryRow(ctx, shopSelect+` where m.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errMissing
	}
	if err != nil {
		return nil, err
	}
	d := ShopDetail{ShopItem: it, Members: []ShopMember{}}
	rows, err := s.Pool.Query(ctx, `select u.id::text, u.name, u.phone, mm.role, u.blocked_at is not null from merchant_members mm
		join users u on u.id = mm.user_id where mm.merchant_id = $1 order by mm.role desc, u.name, u.id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var m ShopMember
		if err := rows.Scan(&m.UserID, &m.Name, &m.Phone, &m.Role, &m.Disabled); err != nil {
			return nil, err
		}
		m.Phone = MaskPhone(m.Phone)
		d.Members = append(d.Members, m)
	}
	return &d, rows.Err()
}

type CreateShopIn struct {
	Name           string       `json:"name"`
	OwnerUserID    string       `json:"owner_user_id"`
	OwnerName      string       `json:"owner_name"`
	OwnerPhone     string       `json:"owner_phone"`
	OwnerPassword  string       `json:"owner_password"`
	CODCapUnknown  *json.Number `json:"cod_cap_unknown"`
	MinOrderAmount *json.Number `json:"min_order_amount"`
	IsOpen         bool         `json:"is_open"`
}

func moneyPtr(n *json.Number, field string) (*string, error) {
	if n == nil {
		return nil, nil
	}
	v := n.String()
	if !moneyRe.MatchString(v) {
		return nil, invalid(field + " must be a money amount like 500 or 49.50.")
	}
	return &v, nil
}

func (s *Service) AdminCreateShop(ctx context.Context, ops AccountOps, in CreateShopIn) (*ShopDetail, error) {
	name, n := trimLen(in.Name)
	if n == 0 || n > 100 {
		return nil, invalid("name must be 1 to 100 characters.")
	}
	cod, err := moneyPtr(in.CODCapUnknown, "cod_cap_unknown")
	if err != nil {
		return nil, err
	}
	minOrder, err := moneyPtr(in.MinOrderAmount, "min_order_amount")
	if err != nil {
		return nil, err
	}
	if in.OwnerUserID == "" {
		if err := validateNew(in.OwnerName, in.OwnerPhone, in.OwnerPassword); err != nil {
			return nil, err
		}
		in.OwnerName, _ = trimLen(in.OwnerName)
	}
	var id string
	var kept bool
	err = s.tx(ctx, func(tx pgx.Tx) error {
		ar, err := adminRoleTx(ctx, tx, actorOf(ctx).id)
		if err != nil || ar == "" {
			return cmpErr(err, ErrNotAdmin)
		}
		var exists bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from merchants where name = $1)`, name).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return ErrShopExists
		}
		owner := in.OwnerUserID
		if owner != "" {
			if _, err := checkTarget(ctx, tx, owner, true); err != nil {
				return err
			}
			if _, err := userForUpdate(ctx, tx, owner); err != nil {
				return err
			}
		} else if uid, found, hasPw, err := personByPhone(ctx, tx, in.OwnerPhone); err != nil {
			return err
		} else if found {
			kept = hasPw
			if _, err := checkTarget(ctx, tx, uid, true); err != nil {
				return err
			}
		}
		if id, err = ops.CreateMerchant(ctx, tx, name); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update merchants set is_open = $2, cod_cap_unknown = coalesce($3::numeric, cod_cap_unknown),
			min_order_amount = coalesce($4::numeric, min_order_amount) where id = $1`, id, in.IsOpen, cod, minOrder); err != nil {
			return err
		}
		if owner != "" {
			_, err = tx.Exec(ctx, `insert into merchant_members (user_id, merchant_id, role) values ($1, $2, 'owner')
				on conflict (user_id, merchant_id) do update set role = 'owner'`, owner, id)
		} else {
			err = ops.CreateStaff(ctx, tx, in.OwnerPhone, in.OwnerName, id, "owner", in.OwnerPassword)
		}
		if err != nil {
			return err
		}
		_, err = s.event(ctx, tx, Event{Action: "shop.created", EntityType: "merchant", EntityID: id, MerchantID: id, Summary: "{actor} created shop " + name})
		return err
	})
	if err != nil {
		return nil, err
	}
	shop, err := s.AdminShop(ctx, id)
	if shop != nil {
		shop.OwnerPasswordKept = kept
	}
	return shop, err
}

type PatchShopIn struct {
	Name           *string      `json:"name"`
	IsOpen         *bool        `json:"is_open"`
	CODCapUnknown  *json.Number `json:"cod_cap_unknown"`
	MinOrderAmount *json.Number `json:"min_order_amount"`
	Phone          *string      `json:"phone"` // "" clears it
	// Delivery replaces all delivery settings at once.
	Delivery *DeliverySettings `json:"delivery"`
	Reason   string            `json:"reason"`
}

func (s *Service) AdminPatchShop(ctx context.Context, id string, in PatchShopIn) (*ShopDetail, error) {
	reason, err := optReason(in.Reason)
	if err != nil {
		return nil, err
	}
	cod, err := moneyPtr(in.CODCapUnknown, "cod_cap_unknown")
	if err != nil {
		return nil, err
	}
	minOrder, err := moneyPtr(in.MinOrderAmount, "min_order_amount")
	if err != nil {
		return nil, err
	}
	if in.Name != nil {
		nm, n := trimLen(*in.Name)
		if n == 0 || n > 100 {
			return nil, invalid("name must be 1 to 100 characters.")
		}
		in.Name = &nm
	}
	if in.Phone != nil && *in.Phone != "" && !shopPhoneRe.MatchString(*in.Phone) {
		return nil, invalid("phone must be a 10-digit mobile number.")
	}
	if in.Name == nil && in.IsOpen == nil && cod == nil && minOrder == nil && in.Phone == nil && in.Delivery == nil {
		return nil, invalid("nothing to change.")
	}
	if in.Delivery != nil {
		if err := in.Delivery.validate(); err != nil {
			return nil, err
		}
	}
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if ar, err := adminRoleTx(ctx, tx, actorOf(ctx).id); err != nil || ar == "" {
			return cmpErr(err, ErrNotAdmin)
		}
		var before string
		if err := tx.QueryRow(ctx, `select name from merchants where id = $1 for update`, id).Scan(&before); errors.Is(err, pgx.ErrNoRows) {
			return errMissing
		} else if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update merchants set name = coalesce($2, name), is_open = coalesce($3, is_open),
			cod_cap_unknown = coalesce($4::numeric, cod_cap_unknown), min_order_amount = coalesce($5::numeric, min_order_amount),
			phone = case when $6::text is null then phone else nullif($6, '') end where id = $1`,
			id, in.Name, in.IsOpen, cod, minOrder, in.Phone); err != nil {
			return err
		}
		meta := map[string]any{}
		if d := in.Delivery; d != nil {
			if _, err := tx.Exec(ctx, `update merchants set delivery_per_km = $2, delivery_base_fee = $3, delivery_free_km = $4,
				delivery_max_km = $5, road_factor = $6 where id = $1`, id, d.PerKm, d.BaseFee, d.FreeKm, d.MaxKm, d.RoadFactor); err != nil {
				return err
			}
			meta["delivery"] = d
		}
		if in.Name != nil {
			meta["name"] = *in.Name
		}
		if in.IsOpen != nil {
			meta["is_open"] = *in.IsOpen
		}
		if cod != nil {
			meta["cod_cap_unknown"] = *cod
		}
		if minOrder != nil {
			meta["min_order_amount"] = *minOrder
		}
		if in.Phone != nil {
			meta["phone"] = *in.Phone
		}
		_, err := s.event(ctx, tx, Event{Action: "shop.updated", EntityType: "merchant", EntityID: id, MerchantID: id, Reason: reason,
			Summary: "{actor} updated shop " + before, Meta: meta})
		return err
	})
	if err != nil {
		return nil, err
	}
	s.catalogChangedNow(ctx, id)
	return s.AdminShop(ctx, id)
}

// --- customers ---

type ShopTrust struct {
	MerchantID string `json:"merchant_id"`
	Shop       string `json:"shop"`
	TrustLevel string `json:"trust_level"`
	Strikes    int    `json:"strikes"`
}

type FailedOrder struct {
	OrderID       string      `json:"order_id"`
	OrderNumber   int         `json:"order_number"`
	MerchantID    string      `json:"merchant_id"`
	Shop          string      `json:"shop"`
	Amount        json.Number `json:"amount"`
	FailureReason *string     `json:"failure_reason"`
	FailedAt      *time.Time  `json:"failed_at"`
}

type CustomerDetail struct {
	UserID       string        `json:"user_id"`
	Name         string        `json:"name"`
	Phone        string        `json:"phone"`
	SignIn       []string      `json:"sign_in"`
	JoinedAt     time.Time     `json:"joined_at"`
	Blocked      bool          `json:"blocked"`
	Orders       int           `json:"orders"`
	FailedCOD    int           `json:"failed_cod"`
	Spent        json.Number   `json:"spent"`
	Shops        []ShopTrust   `json:"shops"`
	RecentFailed []FailedOrder `json:"recent_failed"`
}

func (s *Service) AdminCustomer(ctx context.Context, id string) (*CustomerDetail, error) {
	c := CustomerDetail{UserID: id, SignIn: []string{}, Shops: []ShopTrust{}, RecentFailed: []FailedOrder{}}
	err := s.Pool.QueryRow(ctx, `select u.name, u.phone, u.created_at, u.blocked_at is not null,
		(select count(*) from orders where customer_id = u.id),
		(select count(*) from orders o join deliveries d on d.order_id = o.id where o.customer_id = u.id and d.status = 'failed'),
		(select coalesce(sum(o.total_amount), 0)::text from orders o join deliveries d on d.order_id = o.id where o.customer_id = u.id and d.status = 'delivered')
		from users u where u.id = $1`, id).Scan(&c.Name, &c.Phone, &c.JoinedAt, &c.Blocked, &c.Orders, &c.FailedCOD, &c.Spent)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errMissing
	}
	if err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, `select provider from auth_identities where user_id = $1 order by provider`, id)
	if err != nil {
		return nil, err
	}
	if c.SignIn, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return nil, err
	}
	rows, err = s.Pool.Query(ctx, `select mc.merchant_id::text, m.name, mc.trust_level, mc.strikes from merchant_customers mc
		join merchants m on m.id = mc.merchant_id where mc.user_id = $1 order by m.name, m.id`, id)
	if err != nil {
		return nil, err
	}
	if c.Shops, err = pgx.CollectRows(rows, pgx.RowToStructByPos[ShopTrust]); err != nil {
		return nil, err
	}
	rows, err = s.Pool.Query(ctx, `select o.id::text, o.order_number, m.id::text, m.name, o.total_amount::text, d.failure_reason, d.failed_at
		from orders o join deliveries d on d.order_id = o.id join merchants m on m.id = o.merchant_id
		where o.customer_id = $1 and d.status = 'failed' order by coalesce(d.failed_at, o.created_at) desc, o.id limit 10`, id)
	if err != nil {
		return nil, err
	}
	if c.RecentFailed, err = pgx.CollectRows(rows, pgx.RowToStructByPos[FailedOrder]); err != nil {
		return nil, err
	}
	return &c, nil
}

type ShopTrustIn struct {
	MerchantID   string `json:"merchant_id"`
	TrustLevel   string `json:"trust_level"`
	ResetStrikes bool   `json:"reset_strikes"`
	Reason       string `json:"reason"`
}

// AdminSetShopTrust lets any admin set a customer's trust at any shop and reset strikes (reason required).
func (s *Service) AdminSetShopTrust(ctx context.Context, customer string, in ShopTrustIn) (*ShopTrust, error) {
	reason, err := RequireReason(in.Reason)
	if err != nil {
		return nil, err
	}
	if in.TrustLevel != "unknown" && in.TrustLevel != "trusted" && in.TrustLevel != "blocked" {
		return nil, invalid("trust_level must be unknown, trusted or blocked.")
	}
	var out ShopTrust
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if ar, err := adminRoleTx(ctx, tx, actorOf(ctx).id); err != nil || ar == "" {
			return cmpErr(err, ErrNotAdmin)
		}
		u, err := userForUpdate(ctx, tx, customer)
		if err != nil {
			return err
		}
		var shop string
		if err := tx.QueryRow(ctx, `select name from merchants where id::text = $1`, in.MerchantID).Scan(&shop); errors.Is(err, pgx.ErrNoRows) {
			return invalid("unknown shop.")
		} else if err != nil {
			return err
		}
		from, strikes := "unknown", 0
		err = tx.QueryRow(ctx, `select trust_level, strikes from merchant_customers where merchant_id = $1 and user_id = $2 for update`, in.MerchantID, customer).Scan(&from, &strikes)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		reset := in.ResetStrikes || in.TrustLevel != "blocked"
		if err := tx.QueryRow(ctx, `insert into merchant_customers (merchant_id, user_id, trust_level, strikes, trusted_at)
			values ($1, $2, $3::text, 0, case when $3::text = 'trusted' then now() end)
			on conflict (merchant_id, user_id) do update set trust_level = $3::text,
				trusted_at = case $3::text when 'trusted' then now() when 'unknown' then null else merchant_customers.trusted_at end,
				strikes = case when $4 then 0 else merchant_customers.strikes end
			returning merchant_id::text, $5::text, trust_level, strikes`, in.MerchantID, customer, in.TrustLevel, reset, shop).
			Scan(&out.MerchantID, &out.Shop, &out.TrustLevel, &out.Strikes); err != nil {
			return err
		}
		_, err = s.event(ctx, tx, Event{Action: "customer.trust_changed", EntityType: "merchant_customer", EntityID: in.MerchantID + ":" + customer,
			MerchantID: in.MerchantID, Reason: reason, Summary: fmt.Sprintf("{actor} set %s to %s at %s", u.Name, in.TrustLevel, shop),
			Meta: map[string]any{"by_admin": true, "from": from, "to": in.TrustLevel, "strikes_before": strikes, "strikes_reset": reset && strikes > 0, "user_id": customer}})
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

type BlockedItem struct {
	UserID     string     `json:"user_id"`
	Name       string     `json:"name"`
	Phone      string     `json:"phone"` // masked
	MerchantID string     `json:"merchant_id,omitempty"`
	Shop       string     `json:"shop,omitempty"`
	BlockedAt  *time.Time `json:"blocked_at"` // null: before the activity log
	BlockedBy  *string    `json:"blocked_by"`
	Reason     *string    `json:"reason"`
}

type BlockedPage struct {
	Items      []BlockedItem `json:"items"`
	NextCursor string        `json:"next_cursor,omitempty"`
}

type blockedCursor struct{ A, B string }

func (s *Service) AdminBlocked(ctx context.Context, scope, cursor string, limit int) (*BlockedPage, error) {
	var cur blockedCursor
	if cursor != "" {
		if err := DecodeCursor(cursor, &cur); err != nil {
			return nil, err
		}
	}
	var rows pgx.Rows
	var err error
	switch scope {
	case "platform", "":
		rows, err = s.Pool.Query(ctx, `select u.id::text, u.name, u.phone, '', '', coalesce(l.at, u.blocked_at), l.actor, l.reason from users u
			left join lateral (select a.at, a.meta ->> 'reason' reason, au.name actor from activity_log a left join users au on au.id = a.actor_user_id
				where a.action = 'account.disabled' and a.entity_id = u.id::text order by a.id desc limit 1) l on true
			where u.blocked_at is not null and ($1 = '' or (u.id::text) > $1) order by u.id limit $2`, cur.A, limit+1)
	case "shop":
		rows, err = s.Pool.Query(ctx, `select u.id::text, u.name, u.phone, m.id::text, m.name, l.at, l.actor, l.reason from merchant_customers mc
			join users u on u.id = mc.user_id join merchants m on m.id = mc.merchant_id
			left join lateral (select a.at, a.meta ->> 'reason' reason, au.name actor from activity_log a left join users au on au.id = a.actor_user_id
				where a.action = 'customer.trust_changed' and a.entity_id = mc.merchant_id::text || ':' || mc.user_id::text order by a.id desc limit 1) l on true
			where mc.trust_level = 'blocked' and ($1 = '' or (mc.merchant_id::text, mc.user_id::text) > ($1, $2)) order by mc.merchant_id, mc.user_id limit $3`, cur.A, cur.B, limit+1)
	default:
		return nil, invalid("scope must be platform or shop.")
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pg := BlockedPage{Items: []BlockedItem{}}
	for rows.Next() {
		var b BlockedItem
		if err := rows.Scan(&b.UserID, &b.Name, &b.Phone, &b.MerchantID, &b.Shop, &b.BlockedAt, &b.BlockedBy, &b.Reason); err != nil {
			return nil, err
		}
		b.Phone = MaskPhone(b.Phone)
		pg.Items = append(pg.Items, b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(pg.Items) > limit {
		pg.Items = pg.Items[:limit]
		l := pg.Items[limit-1]
		if scope == "shop" {
			pg.NextCursor = EncodeCursor(blockedCursor{A: l.MerchantID, B: l.UserID})
		} else {
			pg.NextCursor = EncodeCursor(blockedCursor{A: l.UserID})
		}
	}
	return &pg, nil
}

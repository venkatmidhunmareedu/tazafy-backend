package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

const (
	maxStock    = 1_000_000
	productCols = `id, category, name, description, price::text, unit, stock_qty, image_url, is_active`
)

func scanProduct(row pgx.Row) (*Product, error) {
	var p Product
	err := row.Scan(&p.ID, &p.Category, &p.Name, &p.Description, &p.Price, &p.Unit, &p.StockQty, &p.ImageURL, &p.IsActive)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errMissing
	}
	return &p, err
}

func (s *Service) MerchantProducts(ctx context.Context, merchant string, includeInactive bool) ([]Product, error) {
	rows, err := s.Pool.Query(ctx, `select `+productCols+` from products where merchant_id = $1 and ($2 or is_active) order by category, name, id`, merchant, includeInactive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Product{}
	for rows.Next() {
		p, err := scanProduct(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

// text validates a trimmed string of 1..max characters (0..max when optional).
func text(field, v string, max int, optional bool) (string, error) {
	v, n := trimLen(v)
	if (n == 0 && !optional) || n > max {
		return "", invalid(fmt.Sprintf("%s must be 1 to %d characters.", field, max))
	}
	return v, nil
}

// optText is text for nullable columns: empty becomes nil (SQL NULL).
func optText(field, v string, max int) (*string, error) {
	v, err := text(field, v, max, true)
	if err != nil || v == "" {
		return nil, err
	}
	if field == "image_url" && !strings.HasPrefix(v, "http://") && !strings.HasPrefix(v, "https://") {
		return nil, invalid("image_url must be an http(s) URL.")
	}
	return &v, nil
}

func price(n json.Number) (string, error) {
	if !moneyRe.MatchString(n.String()) {
		return "", invalid("price must be a non-negative amount with at most 2 decimals.")
	}
	return n.String(), nil
}

type ProductInput struct {
	Category    string      `json:"category"`
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Price       json.Number `json:"price"`
	Unit        string      `json:"unit"`
	StockQty    *int        `json:"stock_qty"`
	ImageURL    string      `json:"image_url"`
}

func (s *Service) CreateProduct(ctx context.Context, merchant string, in ProductInput) (*Product, error) {
	cat, err := text("category", in.Category, 60, false)
	if err != nil {
		return nil, err
	}
	name, err := text("name", in.Name, 120, false)
	if err != nil {
		return nil, err
	}
	unit, err := text("unit", in.Unit, 30, false)
	if err != nil {
		return nil, err
	}
	desc, err := optText("description", in.Description, 1000)
	if err != nil {
		return nil, err
	}
	img, err := optText("image_url", in.ImageURL, 500)
	if err != nil {
		return nil, err
	}
	pr, err := price(in.Price)
	if err != nil {
		return nil, err
	}
	if in.StockQty == nil || *in.StockQty < 0 || *in.StockQty > maxStock {
		return nil, invalid(fmt.Sprintf("stock_qty must be an integer from 0 to %d.", maxStock))
	}
	return s.changed(ctx, merchant)(s.writeProduct(ctx, `insert into products (merchant_id, category, name, description, price, unit, stock_qty, image_url)
		values ($1, $2, $3, $4, $5::text::numeric, $6, $7, $8) returning `+productCols, merchant, cat, name, desc, pr, unit, *in.StockQty, img))
}

// writeProduct runs one insert/update ... returning product statement in a transaction.
func (s *Service) writeProduct(ctx context.Context, sql string, args ...any) (*Product, error) {
	var p *Product
	err := s.tx(ctx, func(tx pgx.Tx) (err error) {
		p, err = scanProduct(tx.QueryRow(ctx, sql, args...))
		return err
	})
	return p, err
}

// changed passes a product write's result through, announcing the catalog change when it succeeded.
func (s *Service) changed(ctx context.Context, merchant string) func(*Product, error) (*Product, error) {
	return func(p *Product, err error) (*Product, error) {
		if err == nil {
			s.catalogChangedNow(ctx, merchant)
		}
		return p, err
	}
}

// PatchProduct applies the present keys: null clears description/image_url and is rejected elsewhere; absent keys are untouched.
func (s *Service) PatchProduct(ctx context.Context, merchant, pid string, in map[string]json.RawMessage) (*Product, error) {
	sets, args := []string{}, []any{pid, merchant}
	add := func(col string, v any, cast string) {
		args = append(args, v)
		sets = append(sets, fmt.Sprintf("%s = $%d%s", col, len(args), cast))
	}
	for k, raw := range in {
		var err error
		switch k {
		case "category", "name", "unit", "description", "image_url":
			var v *string
			if err = json.Unmarshal(raw, &v); err != nil {
				return nil, invalid(k + " must be a string.")
			}
			if v == nil {
				if k != "description" && k != "image_url" {
					return nil, invalid(k + " cannot be null.")
				}
				add(k, nil, "")
				continue
			}
			switch k {
			case "description", "image_url":
				var o *string
				if o, err = optText(k, *v, map[string]int{"description": 1000, "image_url": 500}[k]); err == nil {
					add(k, o, "")
				}
			default:
				var t string
				if t, err = text(k, *v, map[string]int{"category": 60, "name": 120, "unit": 30}[k], false); err == nil {
					add(k, t, "")
				}
			}
		case "price":
			var v *json.Number
			if err = json.Unmarshal(raw, &v); err != nil || v == nil {
				return nil, invalid("price must be a number.")
			}
			var pr string
			if pr, err = price(*v); err == nil {
				add(k, pr, "::text::numeric")
			}
		case "is_active":
			var v *bool
			if err = json.Unmarshal(raw, &v); err != nil || v == nil {
				return nil, invalid("is_active must be true or false.")
			}
			add(k, *v, "")
		default:
			return nil, invalid("Unknown field " + k + ".")
		}
		if err != nil {
			return nil, err
		}
	}
	if len(sets) == 0 {
		return nil, invalid("Nothing to update.")
	}
	return s.changed(ctx, merchant)(s.writeProduct(ctx, `update products set `+strings.Join(sets, ", ")+` where id = $1 and merchant_id = $2 returning `+productCols, args...))
}

type StockInput struct {
	Delta int `json:"delta"`
}

// AdjustStock adds delta atomically; the result must stay within 0..maxStock.
func (s *Service) AdjustStock(ctx context.Context, merchant, pid string, in StockInput) (*Product, error) {
	if in.Delta == 0 || in.Delta > maxStock || in.Delta < -maxStock {
		return nil, invalid("delta must be a non-zero integer.")
	}
	p, err := s.writeProduct(ctx, `update products set stock_qty = stock_qty + $3
		where id = $1 and merchant_id = $2 and stock_qty + $3 between 0 and $4 returning `+productCols, pid, merchant, in.Delta, maxStock)
	if errors.Is(err, errMissing) {
		var exists bool
		if e := s.Pool.QueryRow(ctx, `select exists (select 1 from products where id = $1 and merchant_id = $2)`, pid, merchant).Scan(&exists); e != nil {
			return nil, e
		}
		if exists {
			return nil, invalid(fmt.Sprintf("Stock would leave the range 0 to %d.", maxStock))
		}
	}
	return s.changed(ctx, merchant)(p, err)
}

const customerSQL = `select mc.user_id, u.name, u.phone, mc.trust_level, mc.strikes from merchant_customers mc join users u on u.id = mc.user_id `

func (s *Service) MerchantCustomers(ctx context.Context, merchant, trust string) ([]MerchantCustomer, error) {
	if trust != "" && trust != "unknown" && trust != "trusted" && trust != "blocked" {
		return nil, invalid("trust must be unknown, trusted or blocked.")
	}
	rows, err := s.Pool.Query(ctx, customerSQL+`where mc.merchant_id = $1 and ($2 = '' or mc.trust_level = $2) order by u.name, mc.user_id`, merchant, trust)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MerchantCustomer{}
	for rows.Next() {
		var c MerchantCustomer
		if err := rows.Scan(&c.UserID, &c.Name, &c.Phone, &c.TrustLevel, &c.Strikes); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

type TrustInput struct {
	TrustLevel string `json:"trust_level"`
}

func (s *Service) SetTrust(ctx context.Context, merchant, user string, in TrustInput) (*MerchantCustomer, error) {
	if in.TrustLevel != "unknown" && in.TrustLevel != "trusted" && in.TrustLevel != "blocked" {
		return nil, invalid("trust_level must be unknown, trusted or blocked.")
	}
	err := s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update merchant_customers set trust_level = $3::text,
				trusted_at = case $3::text when 'trusted' then now() when 'unknown' then null else trusted_at end,
				strikes = case when $3::text = 'blocked' then strikes else 0 end
			where merchant_id = $1 and user_id = $2`, merchant, user, in.TrustLevel)
		if err == nil && tag.RowsAffected() == 0 {
			return errMissing
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	var c MerchantCustomer
	err = s.Pool.QueryRow(ctx, customerSQL+`where mc.merchant_id = $1 and mc.user_id = $2`, merchant, user).Scan(&c.UserID, &c.Name, &c.Phone, &c.TrustLevel, &c.Strikes)
	return &c, err
}

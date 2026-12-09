package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
)

// Inventory paging for the merchant app: one page of products at a time, filtered and searched in SQL, in the same
// (category, name, id) order as MerchantProducts. The cursor is keyset, so stock edits and inserts elsewhere in the
// list never skip or repeat rows the way an offset would.

const (
	DefaultPageSize = 20
	MaxPageSize     = 100
	// LowStock matches the merchant app's "Low" badge: 1..LowStock units left.
	LowStock = 5
)

type ProductPage struct {
	Items      []Product `json:"items"`
	NextCursor *string   `json:"next_cursor"` // null on the last page
}

type PageQuery struct {
	Limit    int
	Cursor   string
	Search   string // name or category, case-insensitive substring
	Category string // exact
}

type cursor struct {
	Category string `json:"c"`
	Name     string `json:"n"`
	ID       string `json:"i"`
}

var errBadCursor = invalid("cursor is not valid; start again without one.")

func decodeCursor(s string) (*cursor, error) {
	if s == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	var c cursor
	if err != nil || json.Unmarshal(raw, &c) != nil || c.ID == "" {
		return nil, errBadCursor
	}
	return &c, nil
}

func encodeCursor(p Product) *string {
	raw, _ := json.Marshal(cursor{p.Category, p.Name, p.ID})
	s := base64.RawURLEncoding.EncodeToString(raw)
	return &s
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// ProductsPage returns inactive products too: the inventory is where the merchant turns them back on.
func (s *Service) ProductsPage(ctx context.Context, merchant string, q PageQuery) (*ProductPage, error) {
	if q.Limit <= 0 {
		q.Limit = DefaultPageSize
	}
	q.Limit = min(q.Limit, MaxPageSize)
	c, err := decodeCursor(q.Cursor)
	if err != nil {
		return nil, err
	}
	var after []any = []any{nil, nil, nil}
	if c != nil {
		after = []any{c.Category, c.Name, c.ID}
	}
	search := strings.TrimSpace(q.Search)
	if search != "" {
		search = "%" + likeEscaper.Replace(search) + "%"
	}
	// One row past the page tells whether another page exists.
	rows, err := s.Pool.Query(ctx, `
		select `+productCols+` from products
		where merchant_id = $1
		  and ($2 = '' or name ilike $2 or category ilike $2)
		  and ($3 = '' or category = $3)
		  and ($4::text is null or (category, name, id) > ($4, $5, $6::uuid))
		order by category, name, id
		limit $7`,
		merchant, search, strings.TrimSpace(q.Category), after[0], after[1], after[2], q.Limit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	page := &ProductPage{Items: []Product{}}
	for rows.Next() {
		p, err := scanProduct(rows)
		if err != nil {
			return nil, err
		}
		page.Items = append(page.Items, *p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(page.Items) > q.Limit {
		page.Items = page.Items[:q.Limit]
		page.NextCursor = encodeCursor(page.Items[q.Limit-1])
	}
	return page, nil
}

type CategoryCount struct {
	Category string `json:"category"`
	Count    int    `json:"count"`
}

// InventorySummary is what the top of the inventory screen shows; it counts every product, not just loaded pages.
type InventorySummary struct {
	Total      int             `json:"total"`
	Active     int             `json:"active"`
	InStock    int             `json:"in_stock"` // active, more than LowStock left
	Low        int             `json:"low"`      // active, 1..LowStock left
	Out        int             `json:"out"`      // active, none left
	Categories []CategoryCount `json:"categories"`
}

func (s *Service) ProductsSummary(ctx context.Context, merchant string) (*InventorySummary, error) {
	var sum InventorySummary
	err := s.Pool.QueryRow(ctx, `
		select count(*),
		       count(*) filter (where is_active),
		       count(*) filter (where is_active and stock_qty > $2),
		       count(*) filter (where is_active and stock_qty between 1 and $2),
		       count(*) filter (where is_active and stock_qty <= 0)
		from products where merchant_id = $1`, merchant, LowStock).
		Scan(&sum.Total, &sum.Active, &sum.InStock, &sum.Low, &sum.Out)
	if err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, `select category, count(*) from products where merchant_id = $1 group by category order by category`, merchant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sum.Categories = []CategoryCount{}
	for rows.Next() {
		var c CategoryCount
		if err := rows.Scan(&c.Category, &c.Count); err != nil {
			return nil, err
		}
		sum.Categories = append(sum.Categories, c)
	}
	return &sum, rows.Err()
}

// MerchantProduct is one product of this shop, active or not; another shop's id is not_found.
func (s *Service) MerchantProduct(ctx context.Context, merchant, id string) (*Product, error) {
	return scanProduct(s.Pool.QueryRow(ctx, `select `+productCols+` from products where merchant_id = $1 and id = $2`, merchant, id))
}

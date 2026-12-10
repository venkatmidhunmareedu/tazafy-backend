package service

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"

	"github.com/jackc/pgx/v5"
)

type Product struct {
	ID          string      `json:"id"`
	Category    string      `json:"category"`
	Name        string      `json:"name"`
	Description *string     `json:"description"`
	Price       json.Number `json:"price"`
	Unit        string      `json:"unit"`
	StockQty    int         `json:"stock_qty"`
	ImageURL    *string     `json:"image_url"`
	IsActive    bool        `json:"is_active"`
}

type Catalog struct {
	Merchant struct {
		ID             string      `json:"id"`
		Name           string      `json:"name"`
		IsOpen         bool        `json:"is_open"`
		MinOrderAmount json.Number `json:"min_order_amount"`
		Phone          *string     `json:"phone"`
	} `json:"merchant"`
	Products   []Product  `json:"products"`
	Categories []Category `json:"categories"`
}

var errMerchantNotFound = fail(http.StatusNotFound, "merchant_not_found", "Shop not found.")

// Catalog returns the active products of merchantID, or of the earliest merchant when empty.
func (s *Service) Catalog(ctx context.Context, merchantID string) (*Catalog, error) {
	var c Catalog
	err := s.Pool.QueryRow(ctx, `select id, name, is_open, min_order_amount::text, phone from merchants
		where $1::uuid is null or id = $1 order by created_at, id limit 1`, nullUUID(merchantID)).
		Scan(&c.Merchant.ID, &c.Merchant.Name, &c.Merchant.IsOpen, &c.Merchant.MinOrderAmount, &c.Merchant.Phone)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errMerchantNotFound
	}
	if err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, `select id, category, name, description, price::text, unit, stock_qty, image_url, is_active
		from products where merchant_id = $1 and is_active order by category, name`, c.Merchant.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	c.Products = []Product{}
	for rows.Next() {
		var p Product
		if err := rows.Scan(&p.ID, &p.Category, &p.Name, &p.Description, &p.Price, &p.Unit, &p.StockQty, &p.ImageURL, &p.IsActive); err != nil {
			return nil, err
		}
		c.Products = append(c.Products, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	c.Categories, err = s.Categories(ctx)
	return &c, err
}

// MerchantID resolves merchantID (empty: the earliest merchant) to an existing shop id.
func (s *Service) MerchantID(ctx context.Context, merchantID string) (string, error) {
	var id string
	err := s.Pool.QueryRow(ctx, `select id from merchants where $1::uuid is null or id = $1 order by created_at, id limit 1`, nullUUID(merchantID)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errMerchantNotFound
	}
	return id, err
}

// catalogChangedNow is catalogChanged outside a transaction; a lost event only delays other screens until their next refetch.
func (s *Service) catalogChangedNow(ctx context.Context, merchant string) {
	if err := s.catalogChanged(ctx, s.Pool, merchant); err != nil {
		log.Printf("catalog_updated notify: %v", err)
	}
}

func nullUUID(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

type Membership struct {
	MerchantID string `json:"merchant_id"`
	Role       string `json:"role"`
}

type Me struct {
	ID        string       `json:"id"`
	Phone     string       `json:"phone"`
	Name      string       `json:"name"`
	IsRider   bool         `json:"is_rider"`
	Merchants []Membership `json:"merchants"`
}

func (s *Service) Me(ctx context.Context, userID string) (*Me, error) {
	var m Me
	err := s.Pool.QueryRow(ctx, `select id, phone, name, exists (select 1 from riders where user_id = users.id) from users where id = $1`, userID).
		Scan(&m.ID, &m.Phone, &m.Name, &m.IsRider)
	if err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, `select merchant_id, role from merchant_members where user_id = $1 order by created_at, merchant_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m.Merchants = []Membership{}
	for rows.Next() {
		var mm Membership
		if err := rows.Scan(&mm.MerchantID, &mm.Role); err != nil {
			return nil, err
		}
		m.Merchants = append(m.Merchants, mm)
	}
	return &m, rows.Err()
}

// UserState reports whether the user exists and is blocked (used by auth middleware on every request).
func (s *Service) UserState(ctx context.Context, userID string) (blocked, found bool, err error) {
	err = s.Pool.QueryRow(ctx, `select blocked_at is not null from users where id = $1`, userID).Scan(&blocked)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	return blocked, err == nil, err
}

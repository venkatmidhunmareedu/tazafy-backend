package service

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

type Address struct {
	ID         string     `json:"id"`
	Label      string     `json:"label"`
	Lat        float64    `json:"lat"`
	Lng        float64    `json:"lng"`
	Detail     string     `json:"detail"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

const maxAddresses = 10

var (
	errAddrLimit   = fail(http.StatusConflict, "address_limit", "You can save up to 10 locations.")
	errAddrInvalid = fail(http.StatusUnprocessableEntity, "invalid_address", "Label, location and a detail of at least 3 characters are required.")
)

func (s *Service) ListAddresses(ctx context.Context, userID string) ([]Address, error) {
	rows, err := s.Pool.Query(ctx, `select id, label, lat, lng, detail, created_at, last_used_at from addresses
		where user_id = $1 order by last_used_at desc nulls last, created_at desc, id`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Address])
}

func (s *Service) CreateAddress(ctx context.Context, userID, label string, lat, lng float64, detail string) (*Address, error) {
	detail, n := trimLen(detail)
	if n < 3 || n > 300 || (label != "home" && label != "work" && label != "other") || !validPoint(&lat, &lng) {
		return nil, errAddrInvalid
	}
	var a Address
	err := s.tx(ctx, func(tx pgx.Tx) error {
		// Lock the user row so two concurrent creates cannot both slip past the limit.
		if _, err := tx.Exec(ctx, `select 1 from users where id = $1 for update`, userID); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRow(ctx, `select count(*) from addresses where user_id = $1`, userID).Scan(&count); err != nil {
			return err
		}
		if count >= maxAddresses {
			return errAddrLimit
		}
		return tx.QueryRow(ctx, `insert into addresses (user_id, label, lat, lng, detail) values ($1, $2, $3, $4, $5)
			returning id, label, lat, lng, detail, created_at, last_used_at`, userID, label, lat, lng, detail).
			Scan(&a.ID, &a.Label, &a.Lat, &a.Lng, &a.Detail, &a.CreatedAt, &a.LastUsedAt)
	})
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// LogAppError stores a client diagnostic; callers cap field lengths first.
func (s *Service) LogAppError(ctx context.Context, key *string, errorType string, phone, text *string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into app_errors (idempotency_key, error_type, phone, context) values ($1, $2, $3, $4)`, key, errorType, phone, text)
		return err
	})
}

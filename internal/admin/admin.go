// Package admin implements the owner-run staff management commands.
package admin

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/auth"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/service"
)

const MinPasswordLen = 10

var phoneRe = regexp.MustCompile(`^[6-9][0-9]{9}$`)

type Merchant struct{ ID, Name string }

// InTx runs fn in one transaction tagged for the activity log as the CLI (app 'cli', role 'system', no actor).
func InTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := service.SetActorTx(ctx, tx, "", "system", "cli"); err != nil {
			return err
		}
		return fn(tx)
	})
}

func ListMerchants(ctx context.Context, tx pgx.Tx) ([]Merchant, error) {
	rows, err := tx.Query(ctx, `select id, name from merchants order by created_at, id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Merchant])
}

// CreateMerchant creates a shop with default settings and returns its id. A shop with exactly this name is reused.
func CreateMerchant(ctx context.Context, tx pgx.Tx, name string) (string, error) {
	if strings.TrimSpace(name) == "" || len(name) > 100 {
		return "", errors.New("name must be 1 to 100 characters")
	}
	var id string
	err := tx.QueryRow(ctx, `select id from merchants where name = $1 order by created_at, id limit 1`, name).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `insert into merchants (name) values ($1) returning id`, name).Scan(&id)
	}
	return id, err
}

func validate(phone, name string) error {
	if !phoneRe.MatchString(phone) {
		return errors.New("phone must be a 10-digit Indian mobile number")
	}
	if name == "" || len(name) > 100 {
		return errors.New("name must be 1 to 100 characters")
	}
	return nil
}

// ensureUser returns the user with this phone, creating it when missing, and sets a password
// identity if none exists yet (existing passwords are never overwritten here).
func ensureUser(ctx context.Context, tx pgx.Tx, phone, name, password string) (string, error) {
	if len(password) < MinPasswordLen {
		return "", fmt.Errorf("password must be at least %d characters", MinPasswordLen)
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return "", err
	}
	var id string
	// The no-op update makes RETURNING work for both the new and the existing row.
	if err := tx.QueryRow(ctx, `insert into users (phone, name) values ($1, $2)
		on conflict (phone) do update set phone = excluded.phone returning id`, phone, name).Scan(&id); err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `insert into auth_identities (user_id, provider, subject, secret_hash) values ($1, 'password', $2, $3)
		on conflict (provider, subject) do nothing`, id, phone, hash)
	return id, err
}

// CreateStaff creates (or reuses) the user, a password identity and the shop membership. Re-running is harmless.
func CreateStaff(ctx context.Context, tx pgx.Tx, phone, name, merchantID, role, password string) error {
	if err := validate(phone, name); err != nil {
		return err
	}
	if role != "owner" && role != "staff" {
		return errors.New("role must be owner or staff")
	}
	id, err := ensureUser(ctx, tx, phone, name, password)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `insert into merchant_members (user_id, merchant_id, role) values ($1, $2, $3)
		on conflict (user_id, merchant_id) do update set role = excluded.role`, id, merchantID, role)
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23503" {
		return errors.New("unknown merchant id")
	}
	if errors.As(err, &pe) && pe.Code == "22P02" {
		return errors.New("merchant id is not a UUID")
	}
	return err
}

func CreateRider(ctx context.Context, tx pgx.Tx, phone, name, password string) error {
	if err := validate(phone, name); err != nil {
		return err
	}
	id, err := ensureUser(ctx, tx, phone, name, password)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `insert into riders (user_id) values ($1) on conflict (user_id) do nothing`, id)
	return err
}

// SetPassword replaces the password and signs the user out everywhere.
func SetPassword(ctx context.Context, tx pgx.Tx, phone, password string) error {
	if len(password) < MinPasswordLen {
		return fmt.Errorf("password must be at least %d characters", MinPasswordLen)
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return err
	}
	var uid string
	err = tx.QueryRow(ctx, `select id from users where phone = $1`, phone).Scan(&uid)
	if errors.Is(err, pgx.ErrNoRows) {
		return errors.New("no user with that phone")
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into auth_identities (user_id, provider, subject, secret_hash) values ($1, 'password', $2, $3)
		on conflict (provider, subject) do update set secret_hash = excluded.secret_hash`, uid, phone, hash); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `update refresh_tokens set revoked_at = now() where user_id = $1 and revoked_at is null`, uid)
	return err
}

// MakeAdmin creates (or reuses) the user and gives them platform admin access with role owner or admin.
// It is how the first owner is created and how a locked-out platform is recovered; re-running changes the role.
func MakeAdmin(ctx context.Context, tx pgx.Tx, phone, name, role, password string) error {
	if role != "owner" && role != "admin" {
		return errors.New("role must be owner or admin")
	}
	if err := validate(phone, name); err != nil {
		return err
	}
	id, err := ensureUser(ctx, tx, phone, name, password)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `insert into platform_admins (user_id, role) values ($1, $2)
		on conflict (user_id) do update set role = excluded.role`, id, role)
	return err
}

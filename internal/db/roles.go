package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
)

var roleRe = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// EnsureLogin gives an existing role LOGIN and sets its password. Idempotent: running it again just resets the
// password to the same value. The password is quoted server-side with format(%L) because ALTER ROLE cannot take
// bind parameters. Neither the password nor the statement is ever logged or returned in an error.
func EnsureLogin(ctx context.Context, conn *sql.DB, role, password string) error {
	if !roleRe.MatchString(role) {
		return fmt.Errorf("invalid role name %q", role)
	}
	if password == "" {
		return errors.New("empty password")
	}
	var exists bool
	if err := conn.QueryRowContext(ctx, `select exists (select 1 from pg_roles where rolname = $1)`, role).Scan(&exists); err != nil {
		return fmt.Errorf("check role %s: %w", role, err)
	}
	if !exists {
		return fmt.Errorf("role %s does not exist; run migrate up first", role)
	}
	var stmt string
	if err := conn.QueryRowContext(ctx, `select format('alter role %I login password %L', $1::text, $2::text)`, role, password).Scan(&stmt); err != nil {
		return fmt.Errorf("build alter role: %w", err)
	}
	if _, err := conn.ExecContext(ctx, stmt); err != nil {
		return fmt.Errorf("alter role %s: %w", role, err)
	}
	return nil
}

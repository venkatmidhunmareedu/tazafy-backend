// Package service holds the business logic; every method talks to Postgres with parameterized SQL.
package service

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/auth"
)

// Error is a client-visible failure; the HTTP layer renders it as {"error":{code,message}}.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Code }

func fail(status int, code, msg string) *Error { return &Error{status, code, msg} }

var (
	errNotFound = fail(http.StatusNotFound, "order_not_found", "Order not found.")
	errMissing  = fail(http.StatusNotFound, "not_found", "Not found.")
	phoneRe     = regexp.MustCompile(`^[6-9][0-9]{9}$`)
)

type Service struct {
	Pool            *pgxpool.Pool
	Tokens          auth.Tokens
	Verifier        auth.Verifier
	RefreshTokenTTL time.Duration
	StrikeLimit     int    // default 3
	CodeMaxAttempts int    // default 5
	EventsChannel   string // default tazafy_orders
	Stuck           StuckThresholds
	OSRMURL         string // road distances for the delivery fee; empty: straight line x the shop's road factor
}

// StuckThresholds is the single source for "stuck order" cutoffs (admin orders list, analytics attention, alerts).
// Zero values take the defaults 15m / 20m / 20m.
type StuckThresholds struct {
	Placed  time.Duration // a 'placed' order is stuck after this
	Ready   time.Duration // a 'ready' order with no accepted delivery
	Arrived time.Duration // an 'arrived' delivery not completed
}

func (s *Service) stuck() StuckThresholds {
	return StuckThresholds{cmp.Or(s.Stuck.Placed, 15*time.Minute), cmp.Or(s.Stuck.Ready, 20*time.Minute), cmp.Or(s.Stuck.Arrived, 20*time.Minute)}
}

func (s *Service) channel() string {
	if s.EventsChannel == "" {
		return "tazafy_orders"
	}
	return s.EventsChannel
}

func (s *Service) strikeLimit() int { return cmp.Or(s.StrikeLimit, 3) }

func (s *Service) codeMaxAttempts() int { return cmp.Or(s.CodeMaxAttempts, 5) }

// tx runs fn in a transaction (commit on nil, rollback otherwise). It is the only write path: it first tags the
// transaction with the actor, role and app from ctx, which the activity_log triggers read.
func (s *Service) tx(ctx context.Context, fn func(pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		a := actorOf(ctx)
		if err := SetActorTx(ctx, tx, a.id, a.role, a.app); err != nil {
			return err
		}
		return fn(tx)
	})
}

func isUnique(err error, constraint string) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23505" && (constraint == "" || pe.ConstraintName == constraint)
}

func trimLen(s string) (string, int) {
	s = strings.TrimSpace(s)
	return s, utf8.RuneCountInString(s)
}

func validPoint(lat, lng *float64) bool {
	if (lat == nil) != (lng == nil) {
		return false
	}
	return lat == nil || (*lat >= -90 && *lat <= 90 && *lng >= -180 && *lng <= 180)
}

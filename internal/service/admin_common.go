// Shared admin-API plumbing: errors, named events, reason validation, masking, cursors. Parallel admin tasks reuse
// these instead of writing their own.
package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Admin error codes (design doc "error codes"). The HTTP layer renders them like any other *Error.
var (
	ErrNotAdmin          = fail(http.StatusForbidden, "not_admin", "This number isn't an admin account.")
	ErrOwnerOnly         = fail(http.StatusForbidden, "owner_only", "Only a platform owner can do this.")
	ErrAccountBlocked    = fail(http.StatusForbidden, "account_blocked", "This account is blocked.")
	ErrLastOwner         = fail(http.StatusConflict, "last_owner", "There must always be at least one active owner.")
	ErrPhoneHasRole      = fail(http.StatusConflict, "phone_has_role", "This phone number already has that role.")
	ErrInvalidTransition = fail(http.StatusConflict, "invalid_transition", "This isn't allowed in the current state.")
	ErrReasonRequired    = fail(http.StatusUnprocessableEntity, "reason_required", "A reason is required.")
	ErrInvalidCursor     = fail(http.StatusBadRequest, "invalid_cursor", "Invalid cursor.")
)

const maxReasonRunes = 500

// RequireReason trims reason and rejects empty or over-long text. Use it for every destructive admin action.
func RequireReason(reason string) (string, error) {
	r, n := trimLen(reason)
	if n == 0 {
		return "", ErrReasonRequired
	}
	if n > maxReasonRunes {
		return "", fail(http.StatusUnprocessableEntity, "reason_too_long", "Reason is too long (500 characters max).")
	}
	return r, nil
}

// MaskPhone renders 9876544521 as 98••••4521 for list responses; short values are fully masked.
func MaskPhone(p string) string {
	r := []rune(p)
	if len(r) < 7 {
		return strings.Repeat("•", len(r))
	}
	return string(r[:2]) + "••••" + string(r[len(r)-4:])
}

// EncodeCursor / DecodeCursor turn any small JSON-able position (e.g. {At, ID}) into an opaque ?cursor= value.
func EncodeCursor(v any) string {
	b, _ := json.Marshal(v)
	return base64.RawURLEncoding.EncodeToString(b)
}

func DecodeCursor(c string, v any) error {
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil || json.Unmarshal(b, v) != nil {
		return ErrInvalidCursor
	}
	return nil
}

// AdminChannel is the Postgres NOTIFY channel for admin events (the events channel plus "_admin"). The payload is
// AdminNotice: ids only, never row contents.
func (s *Service) AdminChannel() string { return s.channel() + "_admin" }

// AdminNotice is the NOTIFY payload for one activity_log event. Clients fetch details by id.
type AdminNotice struct {
	ID         int64  `json:"id"`
	Kind       string `json:"kind"`
	Action     string `json:"action"`
	EntityType string `json:"entity_type,omitempty"`
	EntityID   string `json:"entity_id,omitempty"`
	MerchantID string `json:"merchant_id,omitempty"`
}

// Event is one named activity_log row. Summary is the human sentence stored at write time; a "{actor}" in it becomes
// the acting user's name ("System" when there is none), so summaries lead with who did it; Reason (if set) goes into
// Meta["reason"].
type Event struct {
	Action     string // e.g. "account.disabled"
	EntityType string // order | delivery | user | merchant | platform_admin ...
	EntityID   string
	MerchantID string // optional, for per-shop filtering
	Summary    string
	Reason     string
	Meta       map[string]any
}

// event writes a kind='event' row inside tx (actor, role and app come from the tx's set_config, set by s.tx) and
// notifies the admin channel; listeners only hear about it if tx commits. Returns the row id.
func (s *Service) event(ctx context.Context, tx pgx.Tx, e Event) (int64, error) {
	if e.Action == "" {
		return 0, errors.New("event: action required")
	}
	if strings.Contains(e.Summary, "{actor}") {
		var name *string
		if err := tx.QueryRow(ctx, `select name from users where id = nullif(current_setting('app.actor_id', true), '')::uuid`).Scan(&name); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return 0, err
		}
		who := "System"
		if name != nil {
			who = *name
		}
		e.Summary = strings.Replace(e.Summary, "{actor}", who, 1)
	}
	meta := map[string]any{}
	for k, v := range e.Meta {
		meta[k] = v
	}
	if e.Reason != "" {
		meta["reason"] = e.Reason
	}
	mj, err := json.Marshal(meta)
	if err != nil {
		return 0, err
	}
	var id int64
	err = tx.QueryRow(ctx, `insert into activity_log (kind, action, actor_user_id, actor_role, app, merchant_id, entity_type, entity_id, summary, meta)
		values ('event', $1, nullif(current_setting('app.actor_id', true), '')::uuid, nullif(current_setting('app.actor_role', true), ''),
		coalesce(nullif(current_setting('app.app', true), ''), 'db'), nullif($2, '')::uuid, nullif($3, ''), nullif($4, ''), nullif($5, ''), nullif($6::jsonb, '{}'::jsonb))
		returning id`, e.Action, e.MerchantID, e.EntityType, e.EntityID, e.Summary, string(mj)).Scan(&id)
	if err != nil {
		return 0, err
	}
	payload, _ := json.Marshal(AdminNotice{ID: id, Kind: "event", Action: e.Action, EntityType: e.EntityType, EntityID: e.EntityID, MerchantID: e.MerchantID})
	_, err = tx.Exec(ctx, `select pg_notify($1, $2)`, s.AdminChannel(), string(payload))
	return id, err
}

// AdminRole returns "owner" or "admin" for a user in platform_admins; found is false for everyone else.
func (s *Service) AdminRole(ctx context.Context, userID string) (role string, found bool, err error) {
	err = s.Pool.QueryRow(ctx, `select role from platform_admins where user_id = $1`, userID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return role, err == nil, err
}

// ActorRole maps a platform_admins role to the activity-log actor role.
func ActorRole(adminRole string) string {
	if adminRole == "owner" {
		return "platform_owner"
	}
	return "admin"
}

type AdminMe struct {
	UserID string `json:"user_id"`
	Name   string `json:"name"`
	Phone  string `json:"phone"` // masked
	Role   string `json:"role"`  // owner | admin
}

func (s *Service) AdminMe(ctx context.Context, userID string) (*AdminMe, error) {
	m := AdminMe{UserID: userID}
	var phone string
	err := s.Pool.QueryRow(ctx, `select u.name, u.phone, pa.role from platform_admins pa join users u on u.id = pa.user_id where pa.user_id = $1`, userID).Scan(&m.Name, &phone, &m.Role)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotAdmin
	}
	if err != nil {
		return nil, err
	}
	m.Phone = MaskPhone(phone)
	return &m, nil
}

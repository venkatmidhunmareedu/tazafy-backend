package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/auth"
)

type User struct {
	ID    string `json:"id"`
	Phone string `json:"phone"`
	Name  string `json:"name"`
}

type Session struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	User         Me     `json:"user"` // same shape as GET /v1/me
}

var (
	errInvalidCreds  = fail(http.StatusUnauthorized, "invalid_credentials", "Invalid phone or password.")
	errInvalidRefr   = fail(http.StatusUnauthorized, "invalid_refresh_token", "Refresh token is invalid or expired.")
	errAccountBlock  = fail(http.StatusForbidden, "account_blocked", "This account is blocked.")
	errInvalidIDTok  = fail(http.StatusUnauthorized, "invalid_id_token", "Google sign-in could not be verified.")
	errProfile       = fail(http.StatusUnprocessableEntity, "profile_required", "Phone and name are required to create your account.")
	errPhoneTaken    = fail(http.StatusConflict, "phone_taken", "This phone number is already registered.")
	errInvalidPhone  = fail(http.StatusUnprocessableEntity, "invalid_phone", "Enter a valid 10-digit Indian mobile number.")
	errInvalidName   = fail(http.StatusUnprocessableEntity, "invalid_name", "Name must be 1 to 100 characters.")
	errTooManyLogins = fail(http.StatusTooManyRequests, "too_many_attempts", "Too many failed attempts. Try again later.")
)

// GoogleSignIn signs in an existing Google identity, or creates user+identity when phone and name are given.
func (s *Service) GoogleSignIn(ctx context.Context, idToken, phone, name string) (*Session, error) {
	sub, err := s.Verifier.Verify(ctx, idToken)
	if err != nil {
		return nil, errInvalidIDTok
	}
	var u User
	for attempt := 0; ; attempt++ {
		var blocked bool
		err := s.Pool.QueryRow(ctx, `select u.id, u.phone, u.name, u.blocked_at is not null
			from auth_identities i join users u on u.id = i.user_id
			where i.provider = 'google' and i.subject = $1`, sub).Scan(&u.ID, &u.Phone, &u.Name, &blocked)
		switch {
		case err == nil:
			if blocked {
				return nil, errAccountBlock
			}
			return s.newSession(ctx, u, uuid.NewString(), "google")
		case !errors.Is(err, pgx.ErrNoRows):
			return nil, err
		}

		name, n := trimLen(name)
		if phone == "" || n == 0 {
			return nil, errProfile
		}
		if !phoneRe.MatchString(phone) {
			return nil, errInvalidPhone
		}
		if n > 100 {
			return nil, errInvalidName
		}
		// Never link to an existing user by phone: the phone is unverified, so that would be account takeover.
		err = s.tx(ctx, func(tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `insert into users (phone, name) values ($1, $2) returning id`, phone, name).Scan(&u.ID); err != nil {
				return err
			}
			if err := setActorID(ctx, tx, u.ID); err != nil { // the users row above is 'system'; everything after is the new user
				return err
			}
			_, err := tx.Exec(ctx, `insert into auth_identities (user_id, provider, subject) values ($1, 'google', $2)`, u.ID, sub)
			return err
		})
		// A concurrent first sign-in of the same subject won the race: look the identity up again and sign in normally.
		raced := isUnique(err, "users_phone_key") || isUnique(err, "auth_identities_provider_subject_key")
		if raced && attempt == 0 {
			continue
		}
		if isUnique(err, "users_phone_key") {
			return nil, errPhoneTaken
		}
		if err != nil {
			return nil, err
		}
		u.Phone, u.Name = phone, name
		return s.newSession(ctx, u, uuid.NewString(), "google")
	}
}

// LoginLimiter tracks failed password logins per phone (see ratelimit.Failures).
type LoginLimiter interface {
	Blocked(string) bool
	Fail(string)
	Reset(string)
}

// PasswordLogin is the staff login. Unknown phone and wrong password are indistinguishable.
func (s *Service) PasswordLogin(ctx context.Context, phone, password string, failures LoginLimiter) (*Session, error) {
	if !phoneRe.MatchString(phone) || len(password) > 1024 {
		auth.DummyCheck(password)
		return nil, errInvalidCreds // not counted: bounds the limiter's key space
	}
	if failures.Blocked(phone) {
		return nil, errTooManyLogins
	}
	var u User
	var hash *string
	var blocked bool
	err := s.Pool.QueryRow(ctx, `select u.id, u.phone, u.name, u.blocked_at is not null, i.secret_hash
		from auth_identities i join users u on u.id = i.user_id
		where i.provider = 'password' and i.subject = $1`, phone).Scan(&u.ID, &u.Phone, &u.Name, &blocked, &hash)
	switch {
	case errors.Is(err, pgx.ErrNoRows) || (err == nil && hash == nil):
		auth.DummyCheck(password)
		failures.Fail(phone)
		return nil, s.loginFailed(ctx, phone, "invalid_credentials", errInvalidCreds)
	case err != nil:
		return nil, err
	}
	if !auth.CheckPassword(password, *hash) {
		failures.Fail(phone)
		return nil, s.loginFailed(ctx, phone, "invalid_credentials", errInvalidCreds)
	}
	failures.Reset(phone)
	if blocked {
		return nil, s.loginFailed(ctx, phone, "account_blocked", errAccountBlock)
	}
	return s.newSession(ctx, u, uuid.NewString(), "password")
}

// loginFailed records auth.login_failed in its own transaction (a failed login has no other write, and the caller
// returns an error, so the row must commit here). It returns cause, or the logging error if the row could not be written.
// Never log the password; meta.phone is the attempted number (valid 10-digit format only, so the log stays bounded).
func (s *Service) loginFailed(ctx context.Context, phone, reason string, cause error) error {
	err := s.tx(ctx, func(tx pgx.Tx) error {
		_, err := s.event(ctx, tx, Event{Action: "auth.login_failed", EntityType: "user",
			Summary: fmt.Sprintf("Failed sign-in for %s", MaskPhone(phone)),
			Meta:    map[string]any{"phone": phone, "app": actorOf(ctx).app, "reason": reason}})
		return err
	})
	if err != nil {
		return err
	}
	return cause
}

func (s *Service) newSession(ctx context.Context, u User, family, method string) (*Session, error) {
	var sess *Session
	err := s.tx(ctx, func(tx pgx.Tx) (err error) {
		if err = setActorID(ctx, tx, u.ID); err != nil {
			return err
		}
		if sess, err = s.issue(ctx, tx, u, family); err != nil {
			return err
		}
		_, err = s.event(ctx, tx, Event{Action: "auth.login_succeeded", EntityType: "user", EntityID: u.ID,
			Summary: fmt.Sprintf("%s signed in (%s)", u.Name, MaskPhone(u.Phone)),
			Meta:    map[string]any{"phone": u.Phone, "app": actorOf(ctx).app, "method": method}})
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.withMe(ctx, sess)
}

// withMe fills the session's user with the full Me object.
func (s *Service) withMe(ctx context.Context, sess *Session) (*Session, error) {
	me, err := s.Me(ctx, sess.User.ID)
	if err != nil {
		return nil, err
	}
	sess.User = *me
	return sess, nil
}

// Refresh rotates the token. Presenting a revoked token revokes its whole family.
func (s *Service) Refresh(ctx context.Context, token string) (*Session, error) {
	var sess *Session
	var reuse bool
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var id, family string
		var u User
		var revoked, blocked bool
		var expired bool
		err := tx.QueryRow(ctx, `select t.id, t.family_id, t.revoked_at is not null, t.expires_at <= now(),
				u.id, u.phone, u.name, u.blocked_at is not null
			from refresh_tokens t join users u on u.id = t.user_id
			where t.token_hash = $1 for update of t`, auth.HashToken(token)).Scan(&id, &family, &revoked, &expired, &u.ID, &u.Phone, &u.Name, &blocked)
		if errors.Is(err, pgx.ErrNoRows) {
			return errInvalidRefr
		}
		if err != nil {
			return err
		}
		if err := setActorID(ctx, tx, u.ID); err != nil {
			return err
		}
		if revoked {
			reuse = true // commit the family revocation, then report 401
			_, err := tx.Exec(ctx, `update refresh_tokens set revoked_at = now() where family_id = $1 and revoked_at is null`, family)
			return err
		}
		if expired {
			return errInvalidRefr
		}
		if blocked {
			return errAccountBlock
		}
		if _, err := tx.Exec(ctx, `update refresh_tokens set revoked_at = now() where id = $1`, id); err != nil {
			return err
		}
		sess, err = s.issue(ctx, tx, u, family)
		return err
	})
	if err != nil {
		return nil, err
	}
	if reuse {
		return nil, errInvalidRefr
	}
	return s.withMe(ctx, sess)
}

// Logout revokes the token's family. Unknown tokens are ignored.
func (s *Service) Logout(ctx context.Context, token string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update refresh_tokens set revoked_at = now()
			where revoked_at is null and family_id in (select family_id from refresh_tokens where token_hash = $1)`, auth.HashToken(token))
		return err
	})
}

type dbExec interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func (s *Service) issue(ctx context.Context, q dbExec, u User, family string) (*Session, error) {
	access, err := s.Tokens.Sign(u.ID)
	if err != nil {
		return nil, err
	}
	refresh, hash, err := auth.NewRefreshToken()
	if err != nil {
		return nil, err
	}
	if _, err := q.Exec(ctx, `insert into refresh_tokens (user_id, family_id, token_hash, expires_at) values ($1, $2, $3, $4)`,
		u.ID, family, hash, time.Now().Add(s.RefreshTokenTTL)); err != nil {
		return nil, err
	}
	return &Session{AccessToken: access, RefreshToken: refresh, TokenType: "Bearer", ExpiresIn: int(s.Tokens.TTL.Seconds()), User: Me{ID: u.ID, Phone: u.Phone, Name: u.Name}}, nil
}

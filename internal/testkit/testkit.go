// Package testkit wires a service + router on an isolated schema for tests.
package testkit

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/auth"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/dbtest"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/httpapi"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/realtime"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/service"
)

const Secret = "test-secret-test-secret-test-secret-0123456789"

// FakeVerifier maps the id token string "sub:<x>" to subject x; anything else is rejected.
type FakeVerifier struct{}

func (FakeVerifier) Verify(_ context.Context, tok string) (string, error) {
	if sub, ok := strings.CutPrefix(tok, "sub:"); ok && sub != "" {
		return sub, nil
	}
	return "", errors.New("bad token")
}

type Env struct {
	T       *testing.T
	Pool    *pgxpool.Pool
	Svc     *service.Service
	Handler http.Handler
	Hub     *realtime.Hub
}

func New(t *testing.T) *Env {
	pool := dbtest.NewPool(t)
	// NOTIFY is database-wide while tests use separate schemas, so every Env gets its own channel.
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	channel := "t_events_" + hex.EncodeToString(b)
	svc := &service.Service{Pool: pool, Tokens: auth.Tokens{Secret: []byte(Secret), TTL: 15 * time.Minute},
		Verifier: FakeVerifier{}, RefreshTokenTTL: time.Hour, EventsChannel: channel}
	hub := realtime.NewHub(os.Getenv("TEST_DATABASE_URL"), channel)
	return &Env{T: t, Pool: pool, Svc: svc, Hub: hub,
		Handler: httpapi.New(svc, httpapi.Options{Ping: pool.Ping, Hub: hub, SSEPing: 150 * time.Millisecond, UploadDir: t.TempDir()})}
}

// StartHub runs the realtime hub until the test ends and waits until it is listening.
func (e *Env) StartHub() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.Hub.Run(ctx); close(done) }()
	e.T.Cleanup(func() { cancel(); <-done })
	select {
	case <-e.Hub.Ready():
	case <-time.After(10 * time.Second):
		e.T.Fatal("hub did not start listening")
	}
}

// Member makes a user a member of merchant and returns its id and access token.
func (e *Env) Member(merchant, phone, role string) (id, token string) {
	id, token = e.User(phone)
	e.Exec(`insert into merchant_members (user_id, merchant_id, role) values ($1, $2, $3)`, id, merchant, role)
	return
}

// Rider makes a user a rider and returns the rider id, user id and access token.
func (e *Env) Rider(phone string) (riderID, userID, token string) {
	userID, token = e.User(phone)
	e.Scan(&riderID, `insert into riders (user_id) values ($1) returning id`, userID)
	return
}

// Do performs a request through the real router and returns status and decoded JSON body (nil when empty).
func (e *Env) Do(method, path, token string, body any) (int, map[string]any) {
	e.T.Helper()
	return e.DoApp(method, path, token, "", body)
}

// DoApp is Do with the X-Tazafy-App header set (omitted when app is empty).
func (e *Env) DoApp(method, path, token, app string, body any) (int, map[string]any) {
	e.T.Helper()
	var rd *bytes.Reader
	switch b := body.(type) {
	case nil:
		rd = bytes.NewReader(nil)
	case string:
		rd = bytes.NewReader([]byte(b))
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			e.T.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, rd)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if app != "" {
		req.Header.Set("X-Tazafy-App", app)
	}
	rec := httptest.NewRecorder()
	e.Handler.ServeHTTP(rec, req)
	var out map[string]any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			// array responses
			out = map[string]any{"_raw": rec.Body.String()}
		}
	}
	return rec.Code, out
}

// DoRaw is like Do but returns the raw body (for money formatting and array responses).
func (e *Env) DoRaw(method, path, token string, body any) (int, string) {
	e.T.Helper()
	raw, _ := json.Marshal(body)
	if s, ok := body.(string); ok { // a string body is sent as-is
		raw = []byte(s)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	e.Handler.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func (e *Env) Exec(q string, args ...any) {
	e.T.Helper()
	if _, err := e.Pool.Exec(context.Background(), q, args...); err != nil {
		e.T.Fatalf("exec %q: %v", q, err)
	}
}

func (e *Env) Scan(dst any, q string, args ...any) {
	e.T.Helper()
	if err := e.Pool.QueryRow(context.Background(), q, args...).Scan(dst); err != nil {
		e.T.Fatalf("query %q: %v", q, err)
	}
}

func (e *Env) Count(q string, args ...any) int {
	e.T.Helper()
	var n int
	e.Scan(&n, q, args...)
	return n
}

func (e *Env) Merchant(name string) string {
	var id string
	e.Scan(&id, `insert into merchants (name) values ($1) returning id`, name)
	return id
}

func (e *Env) Product(merchant, name, price string, stock int, active bool) string {
	var id string
	e.Scan(&id, `insert into products (merchant_id, category, name, price, unit, stock_qty, is_active)
		values ($1, 'c', $2, $3::text::numeric, '1 kg', $4, $5) returning id`, merchant, name, price, stock, active)
	return id
}

// User inserts a user directly and returns its id and a valid access token.
func (e *Env) User(phone string) (id, token string) {
	e.Scan(&id, `insert into users (phone, name) values ($1, 'Test User') returning id`, phone)
	tok, err := e.Svc.Tokens.Sign(id)
	if err != nil {
		e.T.Fatal(err)
	}
	return id, tok
}

// Admin makes a user a platform admin (role "admin" or "owner") and returns its id and access token.
func (e *Env) Admin(phone, role string) (id, token string) {
	id, token = e.User(phone)
	e.Exec(`insert into platform_admins (user_id, role) values ($1, $2)`, id, role)
	return
}

package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/auth"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/dbtest"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/service"
)

// requireOwner lets owners through and rejects admins with owner_only; the handler sees the platform_owner actor role.
func TestRequireOwner(t *testing.T) {
	pool := dbtest.NewPool(t)
	svc := &service.Service{Pool: pool, Tokens: auth.Tokens{Secret: []byte("test-secret-test-secret-test-secret-0123456789"), TTL: time.Minute}}
	a := &API{svc: svc}
	h := a.requireUser(a.requireAdmin(a.requireOwner(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]string{"role": adminRole(r)})
	}))))
	for _, c := range []struct {
		role string
		want int
	}{{"admin", 403}, {"owner", 200}} {
		var id string
		if err := pool.QueryRow(context.Background(), `insert into users (phone, name) values ($1, 'x') returning id`, "900000000"+map[string]string{"admin": "1", "owner": "2"}[c.role]).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(context.Background(), `insert into platform_admins (user_id, role) values ($1, $2)`, id, c.role); err != nil {
			t.Fatal(err)
		}
		tok, _ := svc.Tokens.Sign(id)
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("%s: %d %s", c.role, rec.Code, rec.Body)
		}
	}
}

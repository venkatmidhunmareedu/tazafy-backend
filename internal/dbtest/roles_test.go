package dbtest_test

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/db"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/dbtest"
)

// asApp switches the test's single connection to the tazafy_app role, so every statement is checked against that
// role's privileges (the owner of the test schema is the connecting user, never tazafy_app).
func asApp(t *testing.T, d *dbtest.DB) {
	t.Helper()
	var exists bool
	if err := d.QueryRow(`select exists (select 1 from pg_roles where rolname = 'tazafy_app')`).Scan(&exists); err != nil || !exists {
		t.Skip("tazafy_app role missing (migrating user cannot create roles)")
	}
	mustExec(t, d, `set role tazafy_app`)
	t.Cleanup(func() { _, _ = d.Exec(`reset role`) })
}

func TestAppRole_CannotTamperWithActivityLog(t *testing.T) {
	d := dbtest.New(t)
	newUser(t, d, "9876543210") // an audited row exists to attack
	asApp(t, d)
	mustFail(t, d, `update activity_log set app = 'x'`)
	mustFail(t, d, `delete from activity_log`)
	mustFail(t, d, `truncate activity_log`)
	mustFail(t, d, `alter table activity_log disable trigger append_only_activity_log_row`)
	mustFail(t, d, `alter table users disable trigger activity_users`)
	mustFail(t, d, `alter table users disable trigger all`)
	mustFail(t, d, `drop trigger activity_users on users`)
	mustFail(t, d, `set session_replication_role = replica`)
	if n := logCount(t, d, "true"); n == 0 {
		t.Fatal("tazafy_app should be able to read activity_log")
	}
}

func TestAppRole_BusinessWritesWorkAndAreLogged(t *testing.T) {
	d := dbtest.New(t)
	asApp(t, d)
	m := newMerchant(t, d, "Shop")
	u := newUser(t, d, "9876543210")
	mustExec(t, d, `update merchants set name = 'Shop2' where id = $1`, m)
	for _, a := range []string{`merchants.insert`, `merchants.update`, `users.insert`} {
		if n := logCount(t, d, `action = $1`, a); n != 1 {
			t.Fatalf("%s: got %d change rows, want 1", a, n)
		}
	}
	mustExec(t, d, `delete from users where id = $1`, u)
	if n := logCount(t, d, `action = 'users.delete'`); n != 1 {
		t.Fatalf("users.delete: got %d change rows", n)
	}
	// Named events are plain inserts.
	mustExec(t, d, `insert into activity_log (kind, action, app) values ('event', 'test.event', 'system')`)
}

func TestAppRole_OwnsNothingAndHasNoPowers(t *testing.T) {
	d := dbtest.New(t)
	asApp(t, d)
	if n := count(t, d, `select count(*) from pg_class where relowner = 'tazafy_app'::regrole and relnamespace = $1::regnamespace`, d.Schema); n != 0 {
		t.Fatalf("tazafy_app owns %d relations in the schema", n)
	}
	if n := count(t, d, `select count(*) from pg_proc where proowner = 'tazafy_app'::regrole and pronamespace = $1::regnamespace`, d.Schema); n != 0 {
		t.Fatalf("tazafy_app owns %d functions in the schema", n)
	}
	if n := count(t, d, `select count(*) from pg_roles where rolname = 'tazafy_app' and not (rolsuper or rolbypassrls or rolcreaterole or rolcreatedb or rolreplication)`); n != 1 {
		t.Fatal("tazafy_app must not be superuser/bypassrls/createrole/createdb/replication")
	}
	for _, priv := range []string{"update", "delete", "truncate", "trigger", "references"} {
		if n := count(t, d, `select count(*) from (select has_table_privilege('tazafy_app', 'activity_log', $1) as p) x where p`, priv); n != 0 {
			t.Fatalf("tazafy_app has %s on activity_log", priv)
		}
	}
	for _, priv := range []string{"select", "insert"} {
		if n := count(t, d, `select count(*) from (select has_table_privilege('tazafy_app', 'activity_log', $1) as p) x where p`, priv); n != 1 {
			t.Fatalf("tazafy_app lacks %s on activity_log", priv)
		}
	}
	mustFail(t, d, `create table app_made (id int)`)
}

// EnsureLogin is exercised on a throwaway role: changing tazafy_app itself would alter shared dev state and race
// with parallel test packages.
func TestEnsureLogin_EnablesLoginAndIsIdempotent(t *testing.T) {
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	admin, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	role := "t_login_" + hex.EncodeToString(b)
	ctx := context.Background()
	if _, err := admin.ExecContext(ctx, `create role `+role+` nologin`); err != nil {
		t.Skipf("cannot create role: %v", err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(`drop role if exists ` + role) })

	pw := "pa'ss\"w0rd" + hex.EncodeToString(b) // quotes must survive
	for i := 0; i < 2; i++ {
		if err := db.EnsureLogin(ctx, admin, role, pw); err != nil {
			t.Fatal(err)
		}
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(role, pw)
	c, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var who string
	if err := c.QueryRowContext(ctx, `select current_user`).Scan(&who); err != nil || who != role {
		t.Fatalf("login as %s failed: %v (%q)", role, err, who)
	}
	if err := db.EnsureLogin(ctx, admin, "t_missing_"+hex.EncodeToString(b), pw); err == nil || strings.Contains(err.Error(), pw) {
		t.Fatalf("missing role: want error without password, got %v", err)
	}
	if err := db.EnsureLogin(ctx, admin, role, ""); err == nil {
		t.Fatal("empty password accepted")
	}
}

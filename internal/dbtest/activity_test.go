package dbtest_test

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/pressly/goose/v3"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/dbtest"
	"github.com/venkatmidhunmareedu/tazafy-backend/migrations"
)

func logCount(t *testing.T, d *dbtest.DB, where string, args ...any) int {
	t.Helper()
	return count(t, d, `select count(*) from activity_log where `+where, args...)
}

func TestActivityLog_RejectsUpdateDeleteTruncate(t *testing.T) {
	d := dbtest.New(t)
	newUser(t, d, "9876543210") // writes a change row
	if logCount(t, d, "true") == 0 {
		t.Fatal("expected a change row")
	}
	mustFail(t, d, `update activity_log set app = 'x'`)
	mustFail(t, d, `delete from activity_log`)
	mustFail(t, d, `truncate activity_log`)
}

func TestActivityLog_ChangeRowCarriesActorRoleApp(t *testing.T) {
	d := dbtest.New(t)
	actor := newUser(t, d, "9876543210")
	mustExec(t, d, `select set_config('app.actor_id', $1, false), set_config('app.actor_role', 'customer', false), set_config('app.app', 'merchant', false)`, actor)
	m := newMerchant(t, d, "Shop")
	if n := logCount(t, d, `action = 'merchants.insert' and entity_id = $1 and merchant_id = $1::uuid and actor_user_id = $2 and actor_role = 'customer' and app = 'merchant'`, m, actor); n != 1 {
		t.Fatalf("expected exactly one insert row with actor/role/app, got %d", n)
	}
	mustExec(t, d, `update merchants set name = 'Shop2' where id = $1`, m)
	var before, after string
	if err := d.QueryRow(`select before::text, after::text from activity_log where action = 'merchants.update' and entity_id = $1`, m).Scan(&before, &after); err != nil {
		t.Fatal(err)
	}
	if before != `{"name": "Shop"}` || after != `{"name": "Shop2"}` {
		t.Fatalf("changed columns only: before=%s after=%s", before, after)
	}
}

func TestActivityLog_NoActorMeansDirectDatabaseChange(t *testing.T) {
	d := dbtest.New(t)
	newUser(t, d, "9876543210")
	if n := logCount(t, d, `action = 'users.insert' and actor_user_id is null and app = 'db'`); n != 1 {
		t.Fatalf("got %d", n)
	}
}

func TestActivityLog_SecretHashNeverLogged(t *testing.T) {
	d := dbtest.New(t)
	u := newUser(t, d, "9876543210")
	mustExec(t, d, `insert into auth_identities (user_id, provider, subject, secret_hash) values ($1, 'password', '9876543210', 'HASH-ONE')`, u)
	mustExec(t, d, `update auth_identities set secret_hash = 'HASH-TWO' where user_id = $1`, u)
	mustExec(t, d, `delete from auth_identities where user_id = $1`, u)
	if n := logCount(t, d, `before::text like '%HASH%' or after::text like '%HASH%' or meta::text like '%HASH%' or before::text like '%secret_hash%' or after::text like '%secret_hash%'`); n != 0 {
		t.Fatalf("secret leaked into %d rows", n)
	}
	if n := logCount(t, d, `action = 'auth_identities.update' and meta ->> 'password_changed' = 'true'`); n != 1 {
		t.Fatalf("password change not recorded, got %d", n)
	}
}

func TestActivityLog_IgnoredColumnsWriteNothing(t *testing.T) {
	d := dbtest.New(t)
	m := newMerchant(t, d, "Shop")
	u := newUser(t, d, "9876543210")
	var rider string
	if err := d.QueryRow(`insert into riders (user_id) values ($1) returning id`, u).Scan(&rider); err != nil {
		t.Fatal(err)
	}
	cust := newUser(t, d, "9876543211")
	oid, err := newOrder(t, d, m, cust, 1)
	if err != nil {
		t.Fatal(err)
	}
	var did string
	if err := d.QueryRow(`insert into deliveries (order_id, rider_id) values ($1, $2) returning id`, oid, rider).Scan(&did); err != nil {
		t.Fatal(err)
	}
	before := logCount(t, d, "true")
	mustExec(t, d, `update merchants set next_order_number = next_order_number + 1 where id = $1`, m)
	mustExec(t, d, `update riders set last_lat = 1, last_lng = 2, last_seen_at = now() where id = $1`, rider)
	mustExec(t, d, `update deliveries set code_attempts = 1 where id = $1`, did)
	if after := logCount(t, d, "true"); after != before {
		t.Fatalf("ignored-column updates wrote %d rows", after-before)
	}
	// An ignored column changed together with a real one logs only the real one.
	mustExec(t, d, `update deliveries set code_attempts = 2, status = 'accepted' where id = $1`, did)
	var a string
	if err := d.QueryRow(`select after::text from activity_log where action = 'deliveries.update'`).Scan(&a); err != nil {
		t.Fatal(err)
	}
	if a != `{"status": "accepted"}` {
		t.Fatalf("after = %s", a)
	}
}

func TestActivityTriggers_AuditedTables(t *testing.T) {
	d := dbtest.New(t)
	rows, err := d.Query(`select c.relname from pg_trigger t join pg_class c on c.oid = t.tgrelid
		where t.tgname like 'activity\_%' and not t.tgisinternal and c.relnamespace = $1::regnamespace order by 1`, d.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		got = append(got, n)
	}
	want := "addresses auth_identities categories deliveries merchant_customers merchant_members merchants order_items orders platform_admins products riders users"
	if strings.Join(got, " ") != want {
		t.Fatalf("audited tables = %v", got)
	}
}

func TestStatusTimes_CancelledBackfillAndRoundTrip(t *testing.T) {
	d := dbtest.NewEmpty(t)
	goose.SetBaseFS(migrations.FS)
	if err := goose.UpTo(d.DB, ".", 12); err != nil {
		t.Fatal(err)
	}
	m := newMerchant(t, d, "Shop")
	rider := func(phone string) string {
		var id string
		if err := d.QueryRow(`insert into riders (user_id) values ($1) returning id`, newUser(t, d, phone)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	r := rider("9876543210")
	cust := newUser(t, d, "9876543299")
	delivery := func(num int, status string, reason any) string {
		oid, err := newOrder(t, d, m, cust, num)
		if err != nil {
			t.Fatal(err)
		}
		var id string
		if err := d.QueryRow(`insert into deliveries (order_id, rider_id, status, failure_reason) values ($1, $2, $3, $4) returning id`, oid, r, status, reason).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	cancelled := delivery(1, "failed", "order_cancelled")
	refused := delivery(2, "failed", "refused: nobody")
	if err := goose.UpTo(d.DB, ".", 13); err != nil {
		t.Fatal(err)
	}
	status := func(id string) (s string, reason sql.NullString) {
		if err := d.QueryRow(`select status, failure_reason from deliveries where id = $1`, id).Scan(&s, &reason); err != nil {
			t.Fatal(err)
		}
		return
	}
	if s, _ := status(cancelled); s != "cancelled" {
		t.Fatalf("backfill: status = %s", s)
	}
	if s, reason := status(refused); s != "failed" || reason.String != "refused: nobody" {
		t.Fatalf("real failure touched: %s %v", s, reason)
	}
	if n := logCount(t, d, `action = 'deliveries.update' and app = 'migration'`); n != 1 {
		t.Fatalf("backfill should be logged once as migration, got %d", n)
	}
	// Down restores the old shape.
	if err := goose.DownTo(d.DB, ".", 12); err != nil {
		t.Fatal(err)
	}
	if s, reason := status(cancelled); s != "failed" || reason.String != "order_cancelled" {
		t.Fatalf("down: %s %v", s, reason)
	}
}

package dbtest_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/dbtest"
	"github.com/venkatmidhunmareedu/tazafy-backend/migrations"
	"github.com/venkatmidhunmareedu/tazafy-backend/seed"
)

func mustExec(t *testing.T, d *dbtest.DB, q string, args ...any) {
	t.Helper()
	if _, err := d.Exec(q, args...); err != nil {
		t.Fatalf("exec %q: %v", q, err)
	}
}

func mustFail(t *testing.T, d *dbtest.DB, q string, args ...any) {
	t.Helper()
	if _, err := d.Exec(q, args...); err == nil {
		t.Fatalf("expected error for %q", q)
	}
}

func count(t *testing.T, d *dbtest.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := d.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func newMerchant(t *testing.T, d *dbtest.DB, name string) string {
	t.Helper()
	var id string
	if err := d.QueryRow(`insert into merchants (name) values ($1) returning id`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func newUser(t *testing.T, d *dbtest.DB, phone string) string {
	t.Helper()
	var id string
	if err := d.QueryRow(`insert into users (phone, name) values ($1, 'U') returning id`, phone).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func newOrder(t *testing.T, d *dbtest.DB, merchant, user string, num int) (string, error) {
	var id string
	err := d.QueryRow(`insert into orders (merchant_id, order_number, customer_id, idempotency_key, customer_name, customer_phone, address, total_amount)
		values ($1, $2, $3, $4, 'U', '9876543210', 'addr', 10) returning id`, merchant, num, user, uuid.NewString()).Scan(&id)
	return id, err
}

func TestMigrationsUpDownUp(t *testing.T) {
	d := dbtest.NewEmpty(t)
	goose.SetBaseFS(migrations.FS)
	if err := goose.Up(d.DB, "."); err != nil {
		t.Fatalf("up: %v", err)
	}
	tables := func() int {
		return count(t, d, `select count(*) from information_schema.tables where table_schema = $1 and table_name <> 'goose_db_version'`, d.Schema)
	}
	if n := tables(); n != 17 {
		t.Fatalf("expected 17 tables after up, got %d", n)
	}
	if err := goose.DownTo(d.DB, ".", 0); err != nil {
		t.Fatalf("down: %v", err)
	}
	if n := tables(); n != 0 {
		t.Fatalf("expected 0 tables after down, got %d", n)
	}
	if err := goose.Up(d.DB, "."); err != nil {
		t.Fatalf("second up: %v", err)
	}
	if n := tables(); n != 17 {
		t.Fatalf("expected 17 tables after re-up, got %d", n)
	}
}

func TestUsersPhoneConstraints(t *testing.T) {
	d := dbtest.New(t)
	for _, bad := range []string{"1234567890", "98765", "98765432101", "abcdefghij"} {
		mustFail(t, d, `insert into users (phone, name) values ($1, 'x')`, bad)
	}
	mustExec(t, d, `insert into users (phone, name) values ('9876543210', 'a')`)
	mustFail(t, d, `insert into users (phone, name) values ('9876543210', 'b')`)
}

func TestEnumChecks(t *testing.T) {
	d := dbtest.New(t)
	m := newMerchant(t, d, "S")
	u := newUser(t, d, "9876543210")
	oid, err := newOrder(t, d, m, u, 1)
	if err != nil {
		t.Fatal(err)
	}
	mustFail(t, d, `update orders set status = 'delivered' where id = $1`, oid)
	mustExec(t, d, `update orders set status = 'packing' where id = $1`, oid)
	mustFail(t, d, `insert into deliveries (order_id, status) values ($1, 'bogus')`, oid)
	mustFail(t, d, `insert into merchant_customers (merchant_id, user_id, trust_level) values ($1, $2, 'vip')`, m, u)
	mustExec(t, d, `insert into merchant_customers (merchant_id, user_id, trust_level) values ($1, $2, 'trusted')`, m, u)
}

func TestProductStockNonNegative(t *testing.T) {
	d := dbtest.New(t)
	m := newMerchant(t, d, "S")
	mustFail(t, d, `insert into products (merchant_id, category, name, price, unit, stock_qty) values ($1, 'c', 'n', 1, 'u', -1)`, m)
	mustExec(t, d, `insert into products (merchant_id, category, name, price, unit, stock_qty) values ($1, 'c', 'n', 1, 'u', 1)`, m)
	mustFail(t, d, `update products set stock_qty = stock_qty - 2`)
}

func TestSingleDeliveryPerOrder(t *testing.T) {
	d := dbtest.New(t)
	m := newMerchant(t, d, "S")
	u := newUser(t, d, "9876543210")
	oid, err := newOrder(t, d, m, u, 1)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, d, `insert into deliveries (order_id) values ($1)`, oid)
	mustFail(t, d, `insert into deliveries (order_id) values ($1)`, oid)
}

func TestOrderNumberPerMerchant(t *testing.T) {
	d := dbtest.New(t)
	m1 := newMerchant(t, d, "A")
	m2 := newMerchant(t, d, "B")
	u := newUser(t, d, "9876543210")
	if _, err := newOrder(t, d, m1, u, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := newOrder(t, d, m1, u, 1); err == nil {
		t.Fatal("duplicate (merchant, order_number) accepted")
	}
	if _, err := newOrder(t, d, m2, u, 1); err != nil {
		t.Fatalf("second merchant order 1 rejected: %v", err)
	}
}

func TestSeedIdempotent(t *testing.T) {
	d := dbtest.New(t)
	for i := 0; i < 2; i++ {
		if _, err := d.Exec(seed.SQL); err != nil {
			t.Fatalf("seed run %d: %v", i+1, err)
		}
	}
	if n := count(t, d, `select count(*) from merchants`); n != 1 {
		t.Fatalf("merchants = %d, want 1", n)
	}
	if n := count(t, d, `select count(*) from products`); n != 33 {
		t.Fatalf("products = %d, want 33", n)
	}
	if n := count(t, d, `select count(*) from products where merchant_id is null`); n != 0 {
		t.Fatalf("%d products without merchant", n)
	}
	if n := count(t, d, `select count(*) from (select 1 from products group by merchant_id, category, name having count(*) > 1) x`); n != 0 {
		t.Fatal("duplicate products")
	}
	if n := count(t, d, `select count(*) from products where image_url is null`); n != 0 {
		t.Fatal("product missing image_url")
	}
	if n := count(t, d, `select count(*) from users`) + count(t, d, `select count(*) from orders`); n != 0 {
		t.Fatal("seed created users/orders")
	}
}

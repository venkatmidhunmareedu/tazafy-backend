package qaseed

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/dbtest"
)

func TestGuard(t *testing.T) {
	for url, ok := range map[string]bool{
		"postgres://u:p@localhost:5432/d":                  true,
		"postgres://u:p@127.0.0.1:54329/d?sslmode=disable": true,
		"postgres://u:p@db.example.com:5432/d":             false,
		"postgres://u:p@10.0.0.5/d":                        false,
		"postgres://u:p@localhost/d?host=prod.internal":    false,
		"postgres://u:p@localhost.evil.com/d":              false,
	} {
		if err := Guard(url); (err == nil) != ok {
			t.Errorf("Guard(%q) = %v, want ok=%v", url, err, ok)
		}
	}
}

func snapshot(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var s string
	err := pool.QueryRow(context.Background(), `select concat_ws(' | ',
		(select string_agg(o.order_number || ':' || o.status || ':' || coalesce(d.status, '-'), ',' order by o.order_number)
			from orders o left join deliveries d on d.order_id = o.id),
		(select count(*) from users), (select count(*) from products), (select count(*) from order_items),
		(select count(*) from activity_log where kind = 'event'), (select count(*) from activity_log))`).Scan(&s)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSeedTwice(t *testing.T) {
	pool := dbtest.NewPool(t)
	ctx := context.Background()
	var first string
	for i := 0; i < 2; i++ {
		if err := Seed(ctx, pool); err != nil {
			t.Fatalf("seed run %d: %v", i+1, err)
		}
		got := snapshot(t, pool)
		if i == 0 {
			first = got
			want := "1:ready:delivered,2:ready:delivered,3:cancelled:-,4:ready:failed,5:ready:assigned,6:ready:picked_up,7:ready:arrived,8:placed:-,9:ready:-,10:packing:-"
			if !strings.HasPrefix(got, want) {
				t.Fatalf("order states = %s", got)
			}
		} else if got != first {
			t.Fatalf("second run differs:\n%s\n%s", first, got)
		}
	}
	var enabled int
	if err := pool.QueryRow(ctx, `select count(*) from pg_trigger where tgrelid = 'activity_log'::regclass and tgname like 'append_only%' and tgenabled = 'O'`).Scan(&enabled); err != nil || enabled != 2 {
		t.Fatalf("append-only triggers enabled = %d, err %v", enabled, err)
	}
	var pending, low, out, blocked, strikes int
	err := pool.QueryRow(ctx, `select
		(select count(*) from orders o left join deliveries d on d.order_id = o.id where o.status in ('placed','accepted','packing','ready') and (d.id is null or d.status not in ('delivered','failed','cancelled'))),
		(select count(*) from products where stock_qty between 1 and 5), (select count(*) from products where stock_qty = 0),
		(select count(*) from merchant_customers where trust_level = 'blocked'), (select count(*) from merchant_customers where strikes = 1)`).Scan(&pending, &low, &out, &blocked, &strikes)
	if err != nil || pending != 6 || low != 1 || out != 1 || blocked != 1 || strikes != 1 {
		t.Fatalf("pending=%d low=%d out=%d blocked=%d strikes=%d err=%v", pending, low, out, blocked, strikes, err)
	}
	// append-only still enforced after the reset
	if _, err := pool.Exec(ctx, `truncate activity_log`); err == nil {
		t.Fatal("truncate activity_log should be blocked after seeding")
	}
}

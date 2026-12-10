package service

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/dbtest"
)

func TestEvent_WritesRowAndNotifies(t *testing.T) {
	pool := dbtest.NewPool(t)
	s := &Service{Pool: pool, EventsChannel: "t_admin_ev_" + time.Now().Format("150405.000000")[7:]}
	ctx := context.Background()
	var uid string
	if err := pool.QueryRow(ctx, `insert into users (phone, name) values ('9000000001', 'Ann') returning id`).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `listen "`+s.AdminChannel()+`"`); err != nil {
		t.Fatal(err)
	}

	cctx := WithRole(WithActorID(WithApp(ctx, "admin"), uid), "platform_owner")
	var id int64
	err = s.tx(cctx, func(tx pgx.Tx) error {
		var e error
		id, e = s.event(cctx, tx, Event{Action: "account.disabled", EntityType: "user", EntityID: uid, Summary: "Ann disabled", Reason: "fraud", Meta: map[string]any{"k": 1}})
		return e
	})
	if err != nil {
		t.Fatal(err)
	}
	var actor, role, app, reason string
	if err := pool.QueryRow(ctx, `select actor_user_id::text, actor_role, app, meta->>'reason' from activity_log where id = $1 and kind = 'event'`, id).Scan(&actor, &role, &app, &reason); err != nil {
		t.Fatal(err)
	}
	if actor != uid || role != "platform_owner" || app != "admin" || reason != "fraud" {
		t.Fatalf("got %s %s %s %s", actor, role, app, reason)
	}
	wctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	n, err := conn.Conn().WaitForNotification(wctx)
	if err != nil {
		t.Fatalf("no notification: %v", err)
	}
	if len(n.Payload) > 500 || n.Channel != s.AdminChannel() {
		t.Fatalf("payload %q", n.Payload)
	}
}

func TestRequireReasonAndMask(t *testing.T) {
	if _, err := RequireReason("  \n"); err != ErrReasonRequired {
		t.Fatal(err)
	}
	if r, err := RequireReason(" ok "); err != nil || r != "ok" {
		t.Fatal(r, err)
	}
	if MaskPhone("9876544521") != "98••••4521" {
		t.Fatal(MaskPhone("9876544521"))
	}
}

func TestParseOrderQuery(t *testing.T) {
	for q, want := range map[string]bool{"9": true, "#9": true, "TZ-9": true, "#TZ-9": true, "tz9": true, "tz-9": true, " # Tz - 9 ": true} {
		if n, strict, ok := parseOrderQuery(q); !ok || n != 9 || !strict || !want {
			t.Errorf("%q: %d %v %v", q, n, strict, ok)
		}
	}
	for _, q := range []string{"", "tz", "Asha", "9x", "TZ-9-1"} {
		if _, _, ok := parseOrderQuery(q); ok {
			t.Errorf("%q parsed", q)
		}
	}
	if _, strict, ok := parseOrderQuery("98765"); !ok || strict {
		t.Errorf("long digits must also search phones: %v %v", strict, ok)
	}
}

func TestChangeSummary(t *testing.T) {
	s := func(v string) *string { return &v }
	app := func(v string) *string { return &v }
	e := &ActivityEntry{Action: "orders.update", EntityType: s("order"), EntityLabel: s("#TZ-13"), App: app("merchant")}
	if got := changeSummary(e); got != "Order #TZ-13 updated" {
		t.Error(got)
	}
	e = &ActivityEntry{Action: "users.update", EntityType: s("user"), EntityLabel: s("QA Staff"), DirectChange: true}
	if got := changeSummary(e); got != "Direct database change · Account QA Staff" {
		t.Error(got)
	}
	e = &ActivityEntry{Action: "orders.insert", EntityType: s("order")}
	if got := changeSummary(e); got != "Order created" {
		t.Error(got)
	}
}

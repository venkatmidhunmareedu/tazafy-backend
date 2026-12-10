package dbtest_test

import (
	"database/sql"
	"fmt"
	"sort"
	"testing"

	"github.com/google/uuid"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/dbtest"
)

// Change triggers run inside every business transaction, so a broken trigger breaks every write.
// This test discovers the audited tables from the trigger catalog (never a hard-coded list) and drives one
// insert/update/delete through each. A new audited table without an entry in auditFixtures fails the test,
// which forces whoever adds the trigger to add a fixture.

// auditParents are committed (as a direct database change) before the audited operations run.
type auditParents struct{ user1, user2, merchant, product, order string }

// auditOps describes the three operations on one audited table. The target row has no children, so it can
// always be deleted again. SQL embeds only generated uuids/constants.
type auditOps struct {
	entityType string // expected activity_log.entity_type
	entityID   string // expected entity_id
	merchantID string // expected merchant_id ("" = null)
	insert     string
	update     string // changes exactly one non-ignored column
	del        string
	before     string // expected update "before" (jsonb)
	after      string // expected update "after" (jsonb)
}

var auditFixtures = map[string]func(p auditParents, id string) auditOps{
	"users": func(p auditParents, id string) auditOps {
		return auditOps{"user", id, "",
			fmt.Sprintf(`insert into users (id, phone, name) values ('%s', '9123456780', 'Old')`, id),
			fmt.Sprintf(`update users set name = 'New' where id = '%s'`, id),
			fmt.Sprintf(`delete from users where id = '%s'`, id),
			`{"name": "Old"}`, `{"name": "New"}`}
	},
	"auth_identities": func(p auditParents, id string) auditOps {
		return auditOps{"auth_identity", id, "",
			fmt.Sprintf(`insert into auth_identities (id, user_id, provider, subject, secret_hash) values ('%s', '%s', 'password', 'old', 'H')`, id, p.user1),
			fmt.Sprintf(`update auth_identities set subject = 'new' where id = '%s'`, id),
			fmt.Sprintf(`delete from auth_identities where id = '%s'`, id),
			`{"subject": "old"}`, `{"subject": "new"}`}
	},
	"categories": func(p auditParents, id string) auditOps {
		return auditOps{"categories", id, "",
			fmt.Sprintf(`insert into categories (id, key, name) values ('%s', 'audit-test', 'Old')`, id),
			fmt.Sprintf(`update categories set name = 'New' where id = '%s'`, id),
			fmt.Sprintf(`delete from categories where id = '%s'`, id),
			`{"name": "Old"}`, `{"name": "New"}`}
	},
	"merchants": func(p auditParents, id string) auditOps {
		return auditOps{"merchant", id, id,
			fmt.Sprintf(`insert into merchants (id, name) values ('%s', 'Old')`, id),
			fmt.Sprintf(`update merchants set name = 'New' where id = '%s'`, id),
			fmt.Sprintf(`delete from merchants where id = '%s'`, id),
			`{"name": "Old"}`, `{"name": "New"}`}
	},
	"merchant_members": func(p auditParents, id string) auditOps {
		k := fmt.Sprintf(`user_id = '%s' and merchant_id = '%s'`, p.user2, p.merchant)
		return auditOps{"merchant_member", p.merchant + ":" + p.user2, p.merchant,
			fmt.Sprintf(`insert into merchant_members (user_id, merchant_id, role) values ('%s', '%s', 'staff')`, p.user2, p.merchant),
			`update merchant_members set role = 'owner' where ` + k,
			`delete from merchant_members where ` + k,
			`{"role": "staff"}`, `{"role": "owner"}`}
	},
	"merchant_customers": func(p auditParents, id string) auditOps {
		k := fmt.Sprintf(`user_id = '%s' and merchant_id = '%s'`, p.user2, p.merchant)
		return auditOps{"merchant_customer", p.merchant + ":" + p.user2, p.merchant,
			fmt.Sprintf(`insert into merchant_customers (merchant_id, user_id) values ('%s', '%s')`, p.merchant, p.user2),
			`update merchant_customers set trust_level = 'trusted' where ` + k,
			`delete from merchant_customers where ` + k,
			`{"trust_level": "unknown"}`, `{"trust_level": "trusted"}`}
	},
	"platform_admins": func(p auditParents, id string) auditOps {
		k := fmt.Sprintf(`user_id = '%s'`, p.user2)
		return auditOps{"platform_admin", p.user2, "",
			fmt.Sprintf(`insert into platform_admins (user_id, role) values ('%s', 'admin')`, p.user2),
			`update platform_admins set role = 'owner' where ` + k,
			`delete from platform_admins where ` + k,
			`{"role": "admin"}`, `{"role": "owner"}`}
	},
	"riders": func(p auditParents, id string) auditOps {
		return auditOps{"rider", id, "",
			fmt.Sprintf(`insert into riders (id, user_id) values ('%s', '%s')`, id, p.user2),
			fmt.Sprintf(`update riders set is_online = true where id = '%s'`, id),
			fmt.Sprintf(`delete from riders where id = '%s'`, id),
			`{"is_online": false}`, `{"is_online": true}`}
	},
	"products": func(p auditParents, id string) auditOps {
		return auditOps{"product", id, p.merchant,
			fmt.Sprintf(`insert into products (id, merchant_id, category, name, price, unit) values ('%s', '%s', 'c', 'Old', 1, 'kg')`, id, p.merchant),
			fmt.Sprintf(`update products set name = 'New' where id = '%s'`, id),
			fmt.Sprintf(`delete from products where id = '%s'`, id),
			`{"name": "Old"}`, `{"name": "New"}`}
	},
	"orders": func(p auditParents, id string) auditOps {
		return auditOps{"order", id, p.merchant,
			fmt.Sprintf(`insert into orders (id, merchant_id, order_number, customer_id, idempotency_key, customer_name, customer_phone, address, total_amount)
				values ('%s', '%s', 2, '%s', '%s', 'U', '9876543210', 'addr', 10)`, id, p.merchant, p.user1, uuid.NewString()),
			fmt.Sprintf(`update orders set address = 'new addr' where id = '%s'`, id),
			fmt.Sprintf(`delete from orders where id = '%s'`, id),
			`{"address": "addr"}`, `{"address": "new addr"}`}
	},
	"order_items": func(p auditParents, id string) auditOps {
		return auditOps{"order_item", id, p.merchant, // merchant_id is looked up through the order
			fmt.Sprintf(`insert into order_items (id, order_id, product_id, quantity, unit_price) values ('%s', '%s', '%s', 1, 5)`, id, p.order, p.product),
			fmt.Sprintf(`update order_items set quantity = 2 where id = '%s'`, id),
			fmt.Sprintf(`delete from order_items where id = '%s'`, id),
			`{"quantity": 1}`, `{"quantity": 2}`}
	},
	"deliveries": func(p auditParents, id string) auditOps {
		return auditOps{"delivery", id, p.merchant, // merchant_id is looked up through the order
			fmt.Sprintf(`insert into deliveries (id, order_id) values ('%s', '%s')`, id, p.order),
			fmt.Sprintf(`update deliveries set status = 'accepted' where id = '%s'`, id),
			fmt.Sprintf(`delete from deliveries where id = '%s'`, id),
			`{"status": "assigned"}`, `{"status": "accepted"}`}
	},
	"addresses": func(p auditParents, id string) auditOps {
		return auditOps{"address", id, "",
			fmt.Sprintf(`insert into addresses (id, user_id, label, lat, lng, detail) values ('%s', '%s', 'home', 1, 2, 'Old')`, id, p.user1),
			fmt.Sprintf(`update addresses set detail = 'New' where id = '%s'`, id),
			fmt.Sprintf(`delete from addresses where id = '%s'`, id),
			`{"detail": "Old"}`, `{"detail": "New"}`}
	},
}

func auditedTablesFromCatalog(t *testing.T, d *dbtest.DB) []string {
	t.Helper()
	rows, err := d.Query(`select distinct c.relname from pg_trigger t join pg_class c on c.oid = t.tgrelid
		where t.tgname like 'activity\_%' and not t.tgisinternal and c.relnamespace = $1::regnamespace order by 1`, d.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestActivityTriggers_EveryAuditedTableWritesOneChangeRowPerOperation(t *testing.T) {
	cat := dbtest.New(t)
	tables := auditedTablesFromCatalog(t, cat)
	if len(tables) < 12 {
		t.Fatalf("expected at least 12 audited tables in the trigger catalog, got %d: %v", len(tables), tables)
	}
	inCatalog := map[string]bool{}
	for _, tbl := range tables {
		inCatalog[tbl] = true
		if auditFixtures[tbl] == nil {
			t.Errorf("table %q has an activity_* trigger but no entry in auditFixtures: add a fixture in activity_triggers_test.go", tbl)
		}
	}
	var stale []string
	for tbl := range auditFixtures {
		if !inCatalog[tbl] {
			stale = append(stale, tbl)
		}
	}
	sort.Strings(stale)
	if len(stale) > 0 {
		t.Errorf("auditFixtures has entries for tables with no activity_* trigger: %v", stale)
	}

	for _, tbl := range tables {
		fx := auditFixtures[tbl]
		if fx == nil {
			continue
		}
		t.Run(tbl, func(t *testing.T) { checkAuditedTable(t, tbl, fx) })
	}
}

func checkAuditedTable(t *testing.T, tbl string, fx func(auditParents, string) auditOps) {
	d := dbtest.New(t)

	// Parents, committed outside the audited transaction (their change rows have app 'db', so they never match below).
	var p auditParents
	p.user1 = newUser(t, d, "9876543211")
	p.user2 = newUser(t, d, "9876543212")
	p.merchant = newMerchant(t, d, "Parent")
	if err := d.QueryRow(`insert into products (merchant_id, category, name, price, unit) values ($1, 'c', 'P', 1, 'kg') returning id`, p.merchant).Scan(&p.product); err != nil {
		t.Fatal(err)
	}
	var err error
	if p.order, err = newOrder(t, d, p.merchant, p.user1, 1); err != nil {
		t.Fatal(err)
	}
	ops := fx(p, uuid.NewString())

	const actorRole, app = "shop_owner", "audit-test"
	actor := p.user1
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`select set_config('app.actor_id', $1, true), set_config('app.actor_role', $2, true), set_config('app.app', $3, true)`, actor, actorRole, app); err != nil {
		t.Fatal(err)
	}

	logged := func(action string) []auditRow {
		t.Helper()
		return readAuditRows(t, tx, action, app)
	}
	step := func(name, q, action string) auditRow {
		t.Helper()
		if _, err := tx.Exec(q); err != nil {
			t.Fatalf("%s: %s: %v", tbl, name, err)
		}
		rows := logged(tbl + "." + action)
		if len(rows) != 1 {
			t.Fatalf("%s: %s wrote %d change rows with action %s.%s, want exactly 1", tbl, name, len(rows), tbl, action)
		}
		r := rows[0]
		if r.kind != "change" || r.entityType != ops.entityType || r.entityID != ops.entityID {
			t.Errorf("%s: %s: kind/entity = %s/%s/%s, want change/%s/%s", tbl, name, r.kind, r.entityType, r.entityID, ops.entityType, ops.entityID)
		}
		if r.actor != actor || r.role != actorRole || r.app != app {
			t.Errorf("%s: %s: actor/role/app = %s/%s/%s, want %s/%s/%s", tbl, name, r.actor, r.role, r.app, actor, actorRole, app)
		}
		if r.merchant != ops.merchantID {
			t.Errorf("%s: %s: merchant_id = %q, want %q", tbl, name, r.merchant, ops.merchantID)
		}
		return r
	}

	ins := step("insert", ops.insert, "insert")
	if ins.before.Valid || !ins.after.Valid {
		t.Errorf("%s: insert before/after = %v/%v, want null/object", tbl, ins.before, ins.after)
	}
	upd := step("update", ops.update, "update")
	if !upd.before.Valid || upd.before.String != ops.before || !upd.after.Valid || upd.after.String != ops.after {
		t.Errorf("%s: update before/after = %v / %v, want %s / %s", tbl, upd.before.String, upd.after.String, ops.before, ops.after)
	}
	del := step("delete", ops.del, "delete")
	if !del.before.Valid || del.after.Valid {
		t.Errorf("%s: delete before/after = %v/%v, want object/null", tbl, del.before, del.after)
	}
	// Delete's "before" is the full row as it stood after the update: it must hold the updated value.
	var ok bool
	if err := tx.QueryRow(`select $1::jsonb @> $2::jsonb`, del.before.String, ops.after).Scan(&ok); err != nil || !ok {
		t.Errorf("%s: delete before %s does not contain updated values %s (err %v)", tbl, del.before.String, ops.after, err)
	}
	// No operation wrote more than its one row.
	var total int
	if err := tx.QueryRow(`select count(*) from activity_log where app = $1`, app).Scan(&total); err != nil || total != 3 {
		t.Errorf("%s: %d change rows for 3 operations (err %v)", tbl, total, err)
	}
}

type auditRow struct {
	kind, entityType, entityID, actor, role, app, merchant string
	before, after                                          sql.NullString
}

func readAuditRows(t *testing.T, tx *sql.Tx, action, app string) []auditRow {
	t.Helper()
	rows, err := tx.Query(`select kind, coalesce(entity_type, ''), coalesce(entity_id, ''), coalesce(actor_user_id::text, ''),
		coalesce(actor_role, ''), coalesce(app, ''), coalesce(merchant_id::text, ''), before::text, after::text
		from activity_log where action = $1 and app = $2 order by id`, action, app)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []auditRow
	for rows.Next() {
		var r auditRow
		if err := rows.Scan(&r.kind, &r.entityType, &r.entityID, &r.actor, &r.role, &r.app, &r.merchant, &r.before, &r.after); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

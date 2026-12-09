package httpapi_test

import (
	"context"
	"testing"
	"time"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/testkit"
)

// wantChange asserts exactly one change row for action/entity with this actor (empty = null), role and app.
func wantChange(t *testing.T, e *testkit.Env, action, entity, actor, role, app string) {
	t.Helper()
	n := e.Count(`select count(*) from activity_log where kind = 'change' and action = $1 and entity_id = $2
		and actor_user_id is not distinct from nullif($3, '')::uuid and actor_role is not distinct from nullif($4, '') and app = $5`,
		action, entity, actor, role, app)
	if n != 1 {
		var gotActor, gotRole, gotApp *string
		e.Scan(&gotActor, `select actor_user_id::text from activity_log where action = $1 and entity_id = $2 order by id desc limit 1`, action, entity)
		e.Scan(&gotRole, `select actor_role from activity_log where action = $1 and entity_id = $2 order by id desc limit 1`, action, entity)
		e.Scan(&gotApp, `select app from activity_log where action = $1 and entity_id = $2 order by id desc limit 1`, action, entity)
		t.Fatalf("%s %s: want actor=%q role=%q app=%q; latest row has actor=%v role=%v app=%v", action, entity, actor, role, app, gotActor, gotRole, gotApp)
	}
}

func TestActivity_CustomerWrite(t *testing.T) {
	e := testkit.New(t)
	id, tok := e.User("9000000001")
	st, a := e.DoApp("POST", "/v1/addresses", tok, "customer", map[string]any{"label": "home", "lat": 13.08, "lng": 80.27, "detail": "12 Gandhi Road"})
	if st != 201 && st != 200 {
		t.Fatalf("%d %v", st, a)
	}
	wantChange(t, e, "addresses.insert", a["id"].(string), id, "customer", "customer")
}

func TestActivity_MerchantOwnerAndStaff(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("Shop")
	ownerID, owner := e.Member(m, "9000000001", "owner")
	staffID, staff := e.Member(m, "9000000002", "staff")
	for _, c := range []struct{ id, tok, role string }{{ownerID, owner, "shop_owner"}, {staffID, staff, "shop_staff"}} {
		name := c.role
		st, b := e.DoApp("PATCH", "/v1/merchant/"+m+"/shop", c.tok, "merchant", map[string]any{"min_order_amount": map[string]string{"shop_owner": "11", "shop_staff": "22"}[name]})
		if st != 200 {
			t.Fatalf("%s: %d %v", c.role, st, b)
		}
		n := e.Count(`select count(*) from activity_log where action = 'merchants.update' and entity_id = $1 and merchant_id = $1::uuid
			and actor_user_id = $2 and actor_role = $3 and app = 'merchant'`, m, c.id, c.role)
		if n != 1 {
			t.Fatalf("%s: got %d matching rows", c.role, n)
		}
	}
}

func TestActivity_Rider(t *testing.T) {
	e := testkit.New(t)
	riderID, userID, tok := e.Rider("9000000003")
	if st, b := e.DoApp("POST", "/v1/rider/status", tok, "rider", map[string]any{"is_online": true}); st != 200 {
		t.Fatalf("%d %v", st, b)
	}
	wantChange(t, e, "riders.update", riderID, userID, "rider", "rider")
}

func TestActivity_AuthSignupIsSystemThenTheNewUser(t *testing.T) {
	e := testkit.New(t)
	st, s := e.DoApp("POST", "/v1/auth/google", "", "customer", map[string]any{"id_token": "sub:g1", "phone": "9222222222", "name": "G"})
	if st != 200 {
		t.Fatalf("%d %v", st, s)
	}
	uid := s["user"].(map[string]any)["id"].(string)
	wantChange(t, e, "users.insert", uid, "", "system", "customer")
	n := e.Count(`select count(*) from activity_log where action = 'auth_identities.insert' and actor_user_id = $1 and actor_role = 'system' and app = 'customer'`, uid)
	if n != 1 {
		t.Fatalf("auth_identities row with the new user as actor: %d", n)
	}
	// Login and refresh succeed and carry the same system role (they change no audited table).
	if st, _ := e.DoApp("POST", "/v1/auth/refresh", "", "customer", map[string]any{"refresh_token": s["refresh_token"]}); st != 200 {
		t.Fatalf("refresh %d", st)
	}
}

func TestActivity_MissingOrInvalidAppHeaderNeverFailsTheRequest(t *testing.T) {
	e := testkit.New(t)
	for i, app := range []string{"", "hacker", "CUSTOMER", "customer; drop table users"} {
		phone := "92222222" + string(rune('1'+i)) + "0"
		st, s := e.DoApp("POST", "/v1/auth/google", "", app, map[string]any{"id_token": "sub:" + phone, "phone": phone, "name": "G"})
		if st != 200 {
			t.Fatalf("app %q: %d %v", app, st, s)
		}
		wantChange(t, e, "users.insert", s["user"].(map[string]any)["id"].(string), "", "system", "unknown")
	}
}

func TestActivity_BackgroundJobIsSystem(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("S")
	p := e.Product(m, "A", "10", 10, true)
	_, u := e.User("9876543210")
	_, o := place(e, u, line{p, 1})
	e.Exec(`update orders set created_at = now() - interval '2 hours' where id = $1`, o["order_id"])
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	e.Svc.RunAcceptTimeout(ctx, time.Hour, 20*time.Millisecond, func(string, ...any) {})
	n := e.Count(`select count(*) from activity_log where action = 'orders.update' and entity_id = $1 and actor_user_id is null
		and actor_role = 'system' and app = 'system' and after ->> 'status' = 'cancelled'`, o["order_id"])
	if n != 1 {
		t.Fatalf("cancel rows tagged system/system: %d", n)
	}
}

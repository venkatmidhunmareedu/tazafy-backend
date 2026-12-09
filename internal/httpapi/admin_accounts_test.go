package httpapi_test

import (
	"fmt"
	"sync"
	"testing"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/testkit"
)

func acctCode(b map[string]any) string {
	e, _ := b["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

func acctDo(e *testkit.Env, tok, method, path string, body any) (int, map[string]any) {
	e.T.Helper()
	return e.DoApp(method, "/v1/admin"+path, tok, "admin", body)
}

func acctWantErr(t *testing.T, st int, b map[string]any, wantSt int, wantCode string) {
	t.Helper()
	if st != wantSt || acctCode(b) != wantCode {
		t.Fatalf("want %d %s, got %d %v", wantSt, wantCode, st, b)
	}
}

func acctWantOK(t *testing.T, st int, b map[string]any) {
	t.Helper()
	if st >= 300 {
		t.Fatalf("unexpected %d %v", st, b)
	}
}

// eventRow returns the single latest event with this action and its reason.
func acctEvent(t *testing.T, e *testkit.Env, action string) (summary, reason, role, app string) {
	t.Helper()
	var r *string
	e.Scan(&summary, `select summary from activity_log where kind = 'event' and action = $1 order by id desc limit 1`, action)
	e.Scan(&r, `select meta ->> 'reason' from activity_log where kind = 'event' and action = $1 order by id desc limit 1`, action)
	if r != nil {
		reason = *r
	}
	e.Scan(&role, `select actor_role from activity_log where kind = 'event' and action = $1 order by id desc limit 1`, action)
	e.Scan(&app, `select app from activity_log where kind = 'event' and action = $1 order by id desc limit 1`, action)
	return
}

func TestAdminMatrix_AdminVsOwnerVsSelf(t *testing.T) {
	e := testkit.New(t)
	aID, aTok := e.Admin("9000000001", "admin")
	a2ID, _ := e.Admin("9000000002", "admin")
	oID, oTok := e.Admin("9000000003", "owner")
	o2ID, _ := e.Admin("9000000004", "owner")
	cID, _ := e.User("9000000005")
	reason := map[string]any{"reason": "testing the matrix"}

	// admin on a plain person: allowed
	st, b := acctDo(e, aTok, "POST", "/accounts/"+cID+"/disable", reason)
	acctWantOK(t, st, b)
	st, b = acctDo(e, aTok, "POST", "/accounts/"+cID+"/enable", reason)
	acctWantOK(t, st, b)
	// admin on another admin or owner: view only
	for _, target := range []string{a2ID, oID} {
		if st, b = acctDo(e, aTok, "GET", "/accounts/"+target, nil); st != 200 {
			t.Fatalf("view: %d %v", st, b)
		}
		st, b = acctDo(e, aTok, "POST", "/accounts/"+target+"/disable", reason)
		acctWantErr(t, st, b, 403, "owner_only")
		st, b = acctDo(e, aTok, "POST", "/accounts/"+target+"/password", map[string]any{"password": "a-long-password"})
		acctWantErr(t, st, b, 403, "owner_only")
	}
	// admin on themselves: no disable, no password reset via this route
	st, b = acctDo(e, aTok, "POST", "/accounts/"+aID+"/disable", reason)
	acctWantErr(t, st, b, 403, "self_action")
	// admins endpoints are owner only
	for _, c := range [][2]string{{"GET", "/admins"}, {"POST", "/admins"}, {"PATCH", "/admins/" + a2ID}, {"DELETE", "/admins/" + a2ID}} {
		st, b = acctDo(e, aTok, c[0], c[1], map[string]any{})
		acctWantErr(t, st, b, 403, "owner_only")
	}
	// owner on another admin / owner
	st, b = acctDo(e, oTok, "POST", "/accounts/"+a2ID+"/disable", reason)
	acctWantOK(t, st, b)
	st, b = acctDo(e, oTok, "POST", "/accounts/"+o2ID+"/password", map[string]any{"password": "a-long-password"})
	acctWantOK(t, st, b)
	st, b = acctDo(e, oTok, "PATCH", "/admins/"+aID, map[string]any{"role": "owner"})
	acctWantOK(t, st, b)
	if n := e.Count(`select count(*) from platform_admins where role = 'owner'`); n != 3 {
		t.Fatalf("owners %d", n)
	}
	// owner on themselves: no disable, no role change
	st, b = acctDo(e, oTok, "POST", "/accounts/"+oID+"/disable", reason)
	acctWantErr(t, st, b, 403, "self_action")
	st, b = acctDo(e, oTok, "PATCH", "/admins/"+oID, map[string]any{"role": "admin"})
	acctWantErr(t, st, b, 403, "self_action")
	// reason required
	st, b = acctDo(e, oTok, "POST", "/accounts/"+cID+"/disable", map[string]any{})
	acctWantErr(t, st, b, 422, "reason_required")
}

func TestAdmin_LastOwner(t *testing.T) {
	e := testkit.New(t)
	oID, oTok := e.Admin("9000000003", "owner")
	st, b := acctDo(e, oTok, "DELETE", "/admins/"+oID, nil)
	acctWantErr(t, st, b, 409, "last_owner")
	// a second owner who is blocked does not count as active
	o2, _ := e.Admin("9000000004", "owner")
	e.Exec(`update users set blocked_at = now() where id = $1`, o2)
	st, b = acctDo(e, oTok, "DELETE", "/admins/"+oID, nil)
	acctWantErr(t, st, b, 409, "last_owner")
}

func TestAdmin_ConcurrentOwnerRemovalLeavesOne(t *testing.T) {
	e := testkit.New(t)
	for i := range 6 {
		x, xt := e.Admin(fmt.Sprintf("90000001%02d", i*2), "owner")
		y, yt := e.Admin(fmt.Sprintf("90000001%02d", i*2+1), "owner")
		var wg sync.WaitGroup
		var s1, s2 int
		wg.Add(2)
		go func() { defer wg.Done(); s1, _ = acctDo(e, xt, "DELETE", "/admins/"+y, nil) }()
		go func() { defer wg.Done(); s2, _ = acctDo(e, yt, "DELETE", "/admins/"+x, nil) }()
		wg.Wait()
		if s1 == 200 && s2 == 200 {
			t.Fatalf("round %d: both removals succeeded", i)
		}
		if n := e.Count(`select count(*) from platform_admins pa join users u on u.id = pa.user_id where pa.role = 'owner' and u.id in ($1, $2)`, x, y); n != 1 {
			t.Fatalf("round %d: %d owners left (%d, %d)", i, n, s1, s2)
		}
		e.Exec(`delete from platform_admins where user_id in ($1, $2)`, x, y)
	}
}

func TestAccounts_CreateAndExistingPhoneRule(t *testing.T) {
	e := testkit.New(t)
	_, tok := e.Admin("9000000001", "admin")
	_, own := e.Admin("9000000003", "owner")
	m := e.Merchant("Shop")
	m2 := e.Merchant("Shop 2")

	st, b := acctDo(e, tok, "POST", "/accounts", map[string]any{"type": "staff", "name": "Anil", "phone": "9876500001", "password": "first-password-1", "merchant_id": m, "role": "staff"})
	if st != 201 || b["existing"] != false {
		t.Fatalf("%d %v", st, b)
	}
	uid := b["user_id"].(string)
	if _, _, role, app := acctEvent(t, e, "account.created"); role != "admin" || app != "admin" {
		t.Fatalf("actor %s app %s", role, app)
	}
	// same phone, same shop: phone_has_role
	st, b = acctDo(e, tok, "POST", "/accounts", map[string]any{"type": "staff", "name": "Anil", "phone": "9876500001", "password": "other-password-1", "merchant_id": m, "role": "staff"})
	acctWantErr(t, st, b, 409, "phone_has_role")
	// same phone, another role: added to the same person, name and password kept
	st, b = acctDo(e, tok, "POST", "/accounts", map[string]any{"type": "rider", "name": "Other Name", "phone": "9876500001", "password": "other-password-1"})
	if st != 201 || b["user_id"] != uid || b["existing"] != true || b["password_kept"] != true {
		t.Fatalf("%d %v", st, b)
	}
	st, b = acctDo(e, tok, "POST", "/accounts", map[string]any{"type": "rider", "name": "x", "phone": "9876500001", "password": "other-password-1"})
	acctWantErr(t, st, b, 409, "phone_has_role")
	if n := e.Count(`select count(*) from users where phone = '9876500001' and name = 'Anil'`); n != 1 {
		t.Fatal("name changed")
	}
	if st, b = e.Do("POST", "/v1/auth/login", "", map[string]any{"phone": "9876500001", "password": "first-password-1"}); st != 200 {
		t.Fatalf("original password lost: %d %v", st, b)
	}
	// existing customer gets a role and keeps no-password state: password is added
	cid, _ := e.User("9876500002")
	st, b = acctDo(e, tok, "POST", "/accounts", map[string]any{"type": "staff", "name": "Z", "phone": "9876500002", "password": "new-password-123", "merchant_id": m2, "role": "owner"})
	if st != 201 || b["user_id"] != cid || b["password_kept"] != false {
		t.Fatalf("%d %v", st, b)
	}
	// validation
	st, b = acctDo(e, tok, "POST", "/accounts", map[string]any{"type": "rider", "name": "x", "phone": "12345", "password": "new-password-123"})
	acctWantErr(t, st, b, 422, "validation_failed")
	st, b = acctDo(e, tok, "POST", "/accounts", map[string]any{"type": "rider", "name": "x", "phone": "9876500003", "password": "short"})
	acctWantErr(t, st, b, 422, "validation_failed")
	// admin type: owners only
	st, b = acctDo(e, tok, "POST", "/accounts", map[string]any{"type": "admin", "name": "Ad", "phone": "9876500004", "password": "new-password-123"})
	acctWantErr(t, st, b, 403, "owner_only")
	st, b = acctDo(e, own, "POST", "/accounts", map[string]any{"type": "admin", "name": "Ad", "phone": "9876500004", "password": "new-password-123"})
	if st != 201 {
		t.Fatalf("%d %v", st, b)
	}
	if n := e.Count(`select count(*) from platform_admins where user_id = $1 and role = 'admin'`, b["user_id"]); n != 1 {
		t.Fatal("admin row missing")
	}
	acctEvent(t, e, "admin.added")
	// an admin cannot add a role to another admin's phone
	st, b = acctDo(e, tok, "POST", "/accounts", map[string]any{"type": "rider", "name": "Ad", "phone": "9876500004", "password": "new-password-123"})
	acctWantErr(t, st, b, 403, "owner_only")
}

func TestAccounts_DisableCutsAccessAndWritesEvent(t *testing.T) {
	e := testkit.New(t)
	_, tok := e.Admin("9000000001", "admin")
	m := e.Merchant("Shop")
	_, b := acctDo(e, tok, "POST", "/accounts", map[string]any{"type": "staff", "name": "Anil", "phone": "9876500001", "password": "first-password-1", "merchant_id": m, "role": "staff"})
	uid := b["user_id"].(string)
	st, login := e.Do("POST", "/v1/auth/login", "", map[string]any{"phone": "9876500001", "password": "first-password-1"})
	if st != 200 {
		t.Fatalf("login %d", st)
	}
	utok, refresh := login["access_token"].(string), login["refresh_token"].(string)
	if st, _ = e.Do("GET", "/v1/me", utok, nil); st != 200 {
		t.Fatal("me")
	}
	st, b = acctDo(e, tok, "POST", "/accounts/"+uid+"/disable", map[string]any{"reason": "  left the company "})
	acctWantOK(t, st, b)
	st, b = e.Do("GET", "/v1/me", utok, nil)
	acctWantErr(t, st, b, 403, "account_blocked")
	if st, _ = e.Do("POST", "/v1/auth/refresh", "", map[string]any{"refresh_token": refresh}); st == 200 {
		t.Fatal("refresh still works")
	}
	if n := e.Count(`select count(*) from refresh_tokens where user_id = $1 and revoked_at is null`, uid); n != 0 {
		t.Fatal("refresh tokens live")
	}
	if _, r, role, _ := acctEvent(t, e, "account.disabled"); r != "left the company" || role != "admin" {
		t.Fatalf("reason %q role %q", r, role)
	}
	// disabling twice is an invalid transition; enable restores
	st, b = acctDo(e, tok, "POST", "/accounts/"+uid+"/disable", map[string]any{"reason": "again"})
	acctWantErr(t, st, b, 409, "invalid_transition")
	st, b = acctDo(e, tok, "POST", "/accounts/"+uid+"/enable", map[string]any{"reason": "back"})
	acctWantOK(t, st, b)
	if st, _ = e.Do("GET", "/v1/me", utok, nil); st != 200 {
		t.Fatal("not restored")
	}
	if _, r, _, _ := acctEvent(t, e, "account.enabled"); r != "back" {
		t.Fatal("enable reason")
	}
}

func TestAccounts_PasswordResetRevokesRefresh(t *testing.T) {
	e := testkit.New(t)
	_, tok := e.Admin("9000000001", "admin")
	m := e.Merchant("Shop")
	_, b := acctDo(e, tok, "POST", "/accounts", map[string]any{"type": "staff", "name": "Anil", "phone": "9876500001", "password": "first-password-1", "merchant_id": m, "role": "staff"})
	uid := b["user_id"].(string)
	_, login := e.Do("POST", "/v1/auth/login", "", map[string]any{"phone": "9876500001", "password": "first-password-1"})
	if n := e.Count(`select count(*) from refresh_tokens where user_id = $1 and revoked_at is null`, uid); n != 1 {
		t.Fatalf("setup %d", n)
	}
	_ = login
	st, b := acctDo(e, tok, "POST", "/accounts/"+uid+"/password", map[string]any{"password": "short"})
	acctWantErr(t, st, b, 422, "validation_failed")
	st, b = acctDo(e, tok, "POST", "/accounts/"+uid+"/password", map[string]any{"password": "brand-new-password", "reason": "forgot"})
	acctWantOK(t, st, b)
	if n := e.Count(`select count(*) from refresh_tokens where user_id = $1 and revoked_at is null`, uid); n != 0 {
		t.Fatal("refresh tokens not revoked")
	}
	if st, _ = e.Do("POST", "/v1/auth/login", "", map[string]any{"phone": "9876500001", "password": "brand-new-password"}); st != 200 {
		t.Fatal("new password does not work")
	}
	if st, _ = e.Do("POST", "/v1/auth/login", "", map[string]any{"phone": "9876500001", "password": "first-password-1"}); st == 200 {
		t.Fatal("old password works")
	}
	if _, r, _, _ := acctEvent(t, e, "account.password_reset"); r != "forgot" {
		t.Fatal("reason")
	}
	// own password: needs the current one
	_, own := e.Admin("9000000007", "admin")
	st, b = acctDo(e, own, "POST", "/me/password", map[string]any{"current": "nope", "new": "brand-new-password"})
	acctWantErr(t, st, b, 422, "wrong_password")
}

func TestOwnPassword(t *testing.T) {
	e := testkit.New(t)
	_, own := e.Admin("9000000003", "owner")
	_, b := acctDo(e, own, "POST", "/accounts", map[string]any{"type": "admin", "name": "Ad", "phone": "9876500004", "password": "new-password-123"})
	_, login := e.Do("POST", "/v1/auth/login", "", map[string]any{"phone": "9876500004", "password": "new-password-123"})
	tok := login["access_token"].(string)
	_ = b
	st, b := acctDo(e, tok, "POST", "/me/password", map[string]any{"current": "new-password-123", "new": "changed-password-9"})
	acctWantOK(t, st, b)
	if st, _ = e.Do("POST", "/v1/auth/login", "", map[string]any{"phone": "9876500004", "password": "changed-password-9"}); st != 200 {
		t.Fatal("login with new password")
	}
}

func TestAccounts_RemoveMembershipAndRiderAccessKeepOtherRoles(t *testing.T) {
	e := testkit.New(t)
	_, tok := e.Admin("9000000001", "admin")
	m, m2 := e.Merchant("Shop"), e.Merchant("Shop 2")
	uid, _ := e.Member(m, "9876500001", "staff")
	e.Exec(`insert into merchant_members (user_id, merchant_id, role) values ($1, $2, 'staff')`, uid, m2)
	e.Exec(`insert into riders (user_id) values ($1)`, uid)

	st, b := acctDo(e, tok, "PATCH", "/accounts/"+uid+"/membership", map[string]any{"merchant_id": m2, "role": "owner", "reason": "promoted"})
	acctWantOK(t, st, b)
	if _, r, _, _ := acctEvent(t, e, "account.role_changed"); r != "promoted" {
		t.Fatal("role_changed reason")
	}
	st, b = acctDo(e, tok, "DELETE", "/accounts/"+uid+"/membership/"+m, map[string]any{"reason": "moved"})
	acctWantOK(t, st, b)
	if n := e.Count(`select count(*) from merchant_members where user_id = $1`, uid); n != 1 {
		t.Fatalf("memberships %d", n)
	}
	if n := e.Count(`select count(*) from riders where user_id = $1 and disabled_at is null`, uid); n != 1 {
		t.Fatal("rider role touched")
	}
	acctEvent(t, e, "membership.removed")
	st, b = acctDo(e, tok, "DELETE", "/accounts/"+uid+"/membership/"+m, nil)
	acctWantErr(t, st, b, 404, "not_found")

	st, b = acctDo(e, tok, "POST", "/accounts/"+uid+"/rider-access", map[string]any{"enabled": false})
	acctWantErr(t, st, b, 422, "reason_required")
	st, b = acctDo(e, tok, "POST", "/accounts/"+uid+"/rider-access", map[string]any{"enabled": false, "reason": "bike stolen"})
	acctWantOK(t, st, b)
	if n := e.Count(`select count(*) from riders where user_id = $1 and disabled_at is not null`, uid); n != 1 {
		t.Fatal("rider not disabled")
	}
	if n := e.Count(`select count(*) from merchant_members where user_id = $1`, uid); n != 1 {
		t.Fatal("membership touched")
	}
	if n := e.Count(`select count(*) from users where id = $1 and blocked_at is null`, uid); n != 1 {
		t.Fatal("person blocked")
	}
	if _, r, _, _ := acctEvent(t, e, "rider.access_changed"); r != "bike stolen" {
		t.Fatal("rider reason")
	}
	st, b = acctDo(e, tok, "POST", "/accounts/"+uid+"/rider-access", map[string]any{"enabled": false, "reason": "x"})
	acctWantErr(t, st, b, 409, "invalid_transition")
	st, b = acctDo(e, tok, "POST", "/accounts/"+uid+"/rider-access", map[string]any{"enabled": true, "reason": "found"})
	acctWantOK(t, st, b)

	// person detail lists every role
	st, b = acctDo(e, tok, "GET", "/accounts/"+uid, nil)
	if st != 200 || len(b["roles"].([]any)) < 2 {
		t.Fatalf("%d %v", st, b)
	}
}

func TestAccounts_ListSearchCountsPaging(t *testing.T) {
	e := testkit.New(t)
	_, tok := e.Admin("9000000001", "admin")
	m := e.Merchant("Shop")
	e.Member(m, "9876500001", "staff")
	e.Rider("9876500002")
	e.User("9876500003")
	e.User("9876500004")
	st, b := acctDo(e, tok, "GET", "/accounts", nil)
	c := b["counts"].(map[string]any)
	if st != 200 || c["all"] != 5.0 || c["staff"] != 1.0 || c["rider"] != 1.0 || c["admin"] != 1.0 || c["customer"] != 2.0 {
		t.Fatalf("%d %v", st, b)
	}
	items := b["items"].([]any)
	if items[0].(map[string]any)["phone"] == "9876500001" {
		t.Fatal("phone not masked")
	}
	st, b = acctDo(e, tok, "GET", "/accounts?type=customer", nil)
	if len(b["items"].([]any)) != 2 {
		t.Fatalf("%v", b)
	}
	st, b = acctDo(e, tok, "GET", "/accounts?q=9876500002", nil)
	if len(b["items"].([]any)) != 1 {
		t.Fatalf("%v", b)
	}
	seen := 0
	cur := ""
	for range 10 {
		st, b = acctDo(e, tok, "GET", "/accounts?limit=2&cursor="+cur, nil)
		acctWantOK(t, st, b)
		seen += len(b["items"].([]any))
		next, _ := b["next_cursor"].(string)
		if next == "" {
			break
		}
		cur = next
	}
	if seen != 5 {
		t.Fatalf("paged %d", seen)
	}
	st, b = acctDo(e, tok, "GET", "/accounts?type=bogus", nil)
	acctWantErr(t, st, b, 422, "validation_failed")
}

func TestAdmins_AddPromoteRemove(t *testing.T) {
	e := testkit.New(t)
	_, own := e.Admin("9000000003", "owner")
	cid, _ := e.User("9876500001")
	st, b := acctDo(e, own, "POST", "/admins", map[string]any{"user_id": cid, "role": "admin"})
	if st != 201 {
		t.Fatalf("%d %v", st, b)
	}
	st, b = acctDo(e, own, "POST", "/admins", map[string]any{"user_id": cid, "role": "admin"})
	acctWantErr(t, st, b, 409, "phone_has_role")
	st, b = acctDo(e, own, "PATCH", "/admins/"+cid, map[string]any{"role": "owner", "reason": "trusted"})
	acctWantOK(t, st, b)
	if _, r, role, _ := acctEvent(t, e, "admin.role_changed"); r != "trusted" || role != "platform_owner" {
		t.Fatal("role_changed event")
	}
	st, b = acctDo(e, own, "GET", "/admins", nil)
	if st != 200 || len(b["items"].([]any)) != 2 {
		t.Fatalf("%d %v", st, b)
	}
	st, b = acctDo(e, own, "DELETE", "/admins/"+cid, map[string]any{"reason": "left"})
	acctWantOK(t, st, b)
	if n := e.Count(`select count(*) from users where id = $1`, cid); n != 1 {
		t.Fatal("user deleted")
	}
	if _, r, _, _ := acctEvent(t, e, "admin.removed"); r != "left" {
		t.Fatal("removed reason")
	}
}

func TestShops_CreateUpdateTrustAndCustomer(t *testing.T) {
	e := testkit.New(t)
	_, tok := e.Admin("9000000001", "admin")
	st, b := acctDo(e, tok, "POST", "/shops", map[string]any{"name": "Fresh Mart", "owner_name": "Sai", "owner_phone": "9876500010", "owner_password": "owner-password-1", "cod_cap_unknown": 300, "min_order_amount": "49.50"})
	if st != 201 || b["name"] != "Fresh Mart" || b["is_open"] != false || b["cod_cap_unknown"] != "300.00" && b["cod_cap_unknown"] != 300.0 {
		t.Fatalf("%d %v", st, b)
	}
	mid := b["id"].(string)
	if n := e.Count(`select count(*) from merchant_members where merchant_id = $1 and role = 'owner'`, mid); n != 1 {
		t.Fatal("owner missing")
	}
	acctEvent(t, e, "shop.created")
	st, b = acctDo(e, tok, "POST", "/shops", map[string]any{"name": "Fresh Mart", "owner_name": "Sai", "owner_phone": "9876500011", "owner_password": "owner-password-1"})
	acctWantErr(t, st, b, 409, "shop_exists")
	st, b = acctDo(e, tok, "PATCH", "/shops/"+mid, map[string]any{"is_open": true, "reason": "opening"})
	if st != 200 || b["is_open"] != true {
		t.Fatalf("%d %v", st, b)
	}
	if _, r, _, _ := acctEvent(t, e, "shop.updated"); r != "opening" {
		t.Fatal("shop.updated reason")
	}
	if st, b = acctDo(e, tok, "GET", "/shops", nil); st != 200 || len(b["items"].([]any)) != 1 {
		t.Fatalf("%d %v", st, b)
	}
	if st, b = acctDo(e, tok, "GET", "/shops/"+mid, nil); st != 200 || len(b["members"].([]any)) != 1 {
		t.Fatalf("%d %v", st, b)
	}

	// customer trust at any shop, strikes reset
	cid, _ := e.User("9876500020")
	e.Exec(`insert into merchant_customers (merchant_id, user_id, trust_level, strikes) values ($1, $2, 'blocked', 3)`, mid, cid)
	st, b = acctDo(e, tok, "GET", "/blocked?scope=shop", nil)
	if st != 200 || len(b["items"].([]any)) != 1 {
		t.Fatalf("%d %v", st, b)
	}
	st, b = acctDo(e, tok, "POST", "/customers/"+cid+"/shop-trust", map[string]any{"merchant_id": mid, "trust_level": "unknown"})
	acctWantErr(t, st, b, 422, "reason_required")
	st, b = acctDo(e, tok, "POST", "/customers/"+cid+"/shop-trust", map[string]any{"merchant_id": mid, "trust_level": "unknown", "reason": "mistake"})
	if st != 200 || b["trust_level"] != "unknown" || b["strikes"] != 0.0 {
		t.Fatalf("%d %v", st, b)
	}
	if _, r, role, _ := acctEvent(t, e, "customer.trust_changed"); r != "mistake" || role != "admin" {
		t.Fatal("trust event")
	}
	if n := e.Count(`select count(*) from activity_log where action = 'customer.trust_changed' and (meta ->> 'by_admin') = 'true'`); n != 1 {
		t.Fatal("by_admin")
	}
	st, b = acctDo(e, tok, "GET", "/customers/"+cid, nil)
	if st != 200 || b["phone"] != "9876500020" || len(b["shops"].([]any)) != 1 {
		t.Fatalf("%d %v", st, b)
	}
	// platform block shows in /blocked with its reason
	st, b = acctDo(e, tok, "POST", "/accounts/"+cid+"/disable", map[string]any{"reason": "fake orders"})
	acctWantOK(t, st, b)
	st, b = acctDo(e, tok, "GET", "/blocked?scope=platform", nil)
	it := b["items"].([]any)[0].(map[string]any)
	if st != 200 || it["reason"] != "fake orders" || it["blocked_by"] != "Test User" {
		t.Fatalf("%d %v", st, b)
	}
}

func TestActivity_FeedMergeFiltersPaging(t *testing.T) {
	e := testkit.New(t)
	aID, tok := e.Admin("9000000001", "admin")
	_, own := e.Admin("9000000003", "owner")
	cid, _ := e.User("9876500001")
	reason := map[string]any{"reason": "r1"}
	acctOKs := func(st int, b map[string]any) { acctWantOK(t, st, b) }
	acctOKs(acctDo(e, tok, "POST", "/accounts/"+cid+"/disable", reason))
	acctOKs(acctDo(e, tok, "POST", "/accounts/"+cid+"/enable", reason))
	acctOKs(acctDo(e, own, "POST", "/accounts", map[string]any{"type": "rider", "name": "R", "phone": "9876500002", "password": "rider-password-1"}))
	e.Exec(`update users set name = 'Manual' where id = $1`, cid) // direct change: no event

	st, b := acctDo(e, tok, "GET", "/activity?limit=200", nil)
	acctWantOK(t, st, b)
	items := b["items"].([]any)
	var events, orphanChanges, nestedWithDetails int
	for _, x := range items {
		it := x.(map[string]any)
		if it["kind"] == "event" {
			events++
			if d, _ := it["details"].([]any); len(d) > 0 {
				nestedWithDetails++
			}
		} else {
			orphanChanges++
			if it["direct_change"] != true || (it["after"] == nil && it["before"] == nil) {
				t.Fatalf("direct change row: %v", it)
			}
		}
	}
	// the three admin events nest their row changes; only the manual update (and fixture inserts) are orphans
	if events < 3 || nestedWithDetails < 3 || orphanChanges < 1 {
		t.Fatalf("events %d nested %d orphans %d", events, nestedWithDetails, orphanChanges)
	}
	// change rows with an event in their txid must not also appear at top level
	if n := e.Count(`select count(*) from activity_log c where kind = 'change' and exists (select 1 from activity_log ev where ev.kind = 'event' and ev.txid = c.txid)`); n == 0 {
		t.Fatal("expected nested change rows in db")
	}
	for _, x := range items {
		it := x.(map[string]any)
		if it["kind"] == "change" && e.Count(`select count(*) from activity_log c join activity_log ev on ev.txid = c.txid and ev.kind = 'event' where c.id = $1`, int(it["id"].(float64))) > 0 {
			t.Fatalf("nested change leaked to top level: %v", it)
		}
	}

	count := func(q string) int {
		st, b := acctDo(e, tok, "GET", "/activity?"+q, nil)
		acctWantOK(t, st, b)
		return len(b["items"].([]any))
	}
	if n := count("action_prefix=account.&kind=event"); n != 3 {
		t.Fatalf("prefix %d", n)
	}
	if n := count("actor_role=admin&kind=event"); n != 3 {
		t.Fatalf("admin role %d", n)
	}
	if n := count("actor_role=platform_owner&kind=event"); n != 1 {
		t.Fatalf("owner role %d", n)
	}
	if n := count("actor_id=" + aID + "&kind=event"); n != 2 {
		t.Fatalf("actor %d", n)
	}
	if n := count("entity_type=user&entity_id=" + cid + "&kind=event"); n != 2 {
		t.Fatalf("entity %d", n)
	}
	if n := count("app=admin&kind=event"); n != 3 {
		t.Fatalf("app %d", n)
	}
	if n := count("kind=change&app=db"); n < 1 {
		t.Fatalf("db app %d", n)
	}
	if n := count("from=2999-01-01"); n != 0 {
		t.Fatalf("from %d", n)
	}
	if n := count("to=2000-01-01"); n != 0 {
		t.Fatalf("to %d", n)
	}
	if n := count("from=2000-01-01&to=2999-01-01&kind=event"); n < 3 {
		t.Fatalf("range %d", n)
	}
	if st, b = acctDo(e, tok, "GET", "/activity?from=garbage", nil); st != 422 {
		t.Fatalf("%d %v", st, b)
	}

	// paging: walk 2 at a time, no duplicates, same total
	total := count("limit=200")
	seen := map[float64]bool{}
	cur := ""
	for range 100 {
		st, b = acctDo(e, tok, "GET", "/activity?limit=2&cursor="+cur, nil)
		acctWantOK(t, st, b)
		for _, x := range b["items"].([]any) {
			id := x.(map[string]any)["id"].(float64)
			if seen[id] {
				t.Fatalf("duplicate %v", id)
			}
			seen[id] = true
		}
		next, _ := b["next_cursor"].(string)
		if next == "" {
			break
		}
		cur = next
	}
	if len(seen) != total {
		t.Fatalf("paged %d of %d", len(seen), total)
	}
	if st, b = acctDo(e, tok, "GET", "/activity?cursor=!!", nil); st != 400 || acctCode(b) != "invalid_cursor" {
		t.Fatalf("%d %v", st, b)
	}

	// entity timeline + detail (unmasked); list masks phone changes
	st, b = acctDo(e, tok, "GET", "/activity/entity/user/"+cid, nil)
	if st != 200 || len(b["items"].([]any)) < 3 {
		t.Fatalf("%d %v", st, b)
	}
	st, b = acctDo(e, tok, "GET", "/activity?entity_type=rider&limit=5", nil)
	acctWantOK(t, st, b)
	var eventID float64
	st, b = acctDo(e, tok, "GET", "/activity?action_prefix=account.created", nil)
	eventID = b["items"].([]any)[0].(map[string]any)["id"].(float64)
	st, b = acctDo(e, tok, "GET", fmt.Sprintf("/activity/%d", int(eventID)), nil)
	if st != 200 || len(b["details"].([]any)) == 0 {
		t.Fatalf("%d %v", st, b)
	}
	_, listAll := e.DoRaw("GET", "/v1/admin/activity?limit=200", tok, nil)
	if acctContains(listAll, "9876500002") {
		t.Fatalf("full phone in list: %s", listAll)
	}
	if _, raw := e.DoRaw("GET", fmt.Sprintf("/v1/admin/activity/%d", int(eventID)), tok, nil); !acctContains(raw, "9876500002") {
		t.Fatal("detail should show full phone")
	}
	if st, _ = acctDo(e, tok, "GET", "/activity/999999999", nil); st != 404 {
		t.Fatal("missing entry")
	}
}

func acctContains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestAdminRoutes_NonAdminsGet403(t *testing.T) {
	f := newShop(t)
	paths := [][2]string{{"GET", "/accounts"}, {"POST", "/accounts"}, {"GET", "/shops"}, {"POST", "/shops"}, {"GET", "/admins"},
		{"GET", "/activity"}, {"GET", "/blocked"}, {"GET", "/customers/" + f.custID}, {"POST", "/me/password"}}
	for _, tok := range []string{f.cust, f.owner, f.rtok} {
		for _, p := range paths {
			if st, b := f.e.Do(p[0], "/v1/admin"+p[1], tok, map[string]any{}); st != 403 || acctCode(b) != "not_admin" {
				t.Errorf("%s %s: %d %v", p[0], p[1], st, b)
			}
		}
	}
}

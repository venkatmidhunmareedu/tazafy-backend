package admin_test

import (
	"context"
	"strings"
	"testing"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/admin"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/testkit"
)

func TestCreateStaff_ThenLoginAndMeWorkThroughTheAPI(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("Shop")
	if err := admin.CreateStaff(context.Background(), e.Pool, "9876543210", "Owner", m, "owner", "a-long-password"); err != nil {
		t.Fatal(err)
	}
	st, b := e.Do("POST", "/v1/auth/login", "", map[string]any{"phone": "9876543210", "password": "a-long-password"})
	if st != 200 {
		t.Fatalf("login: %d %v", st, b)
	}
	st, me := e.Do("GET", "/v1/me", b["access_token"].(string), nil)
	ms := me["merchants"].([]any)
	if st != 200 || len(ms) != 1 || ms[0].(map[string]any)["role"] != "owner" || ms[0].(map[string]any)["merchant_id"] != m {
		t.Fatalf("me: %d %v", st, me)
	}
}

func TestCreateStaff_RunTwiceIsHandledWithoutError(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("Shop")
	for _, role := range []string{"staff", "owner"} {
		if err := admin.CreateStaff(context.Background(), e.Pool, "9876543210", "Asha", m, role, "a-long-password"); err != nil {
			t.Fatalf("role %s: %v", role, err)
		}
	}
	if n := e.Count(`select count(*) from merchant_members`); n != 1 {
		t.Fatalf("memberships = %d", n)
	}
	if n := e.Count(`select count(*) from users`) + e.Count(`select count(*) from auth_identities`); n != 2 {
		t.Fatalf("users+identities = %d", n)
	}
}

func TestCreateStaff_RejectsShortPasswordBadInputAndUnknownMerchant(t *testing.T) {
	e := testkit.New(t)
	m := e.Merchant("Shop")
	ctx := context.Background()
	cases := map[string]error{
		"short password": admin.CreateStaff(ctx, e.Pool, "9876543210", "A", m, "staff", "short"),
		"bad phone":      admin.CreateStaff(ctx, e.Pool, "123", "A", m, "staff", "a-long-password"),
		"bad role":       admin.CreateStaff(ctx, e.Pool, "9876543210", "A", m, "boss", "a-long-password"),
		"bad merchant":   admin.CreateStaff(ctx, e.Pool, "9876543210", "A", "00000000-0000-0000-0000-000000000000", "staff", "a-long-password"),
		"junk merchant":  admin.CreateStaff(ctx, e.Pool, "9876543210", "A", "nope", "staff", "a-long-password"),
	}
	for name, err := range cases {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if n := e.Count(`select count(*) from users`); n != 0 {
		t.Fatalf("failed creates left %d users behind", n)
	}
}

func TestCreateRiderAndSetPassword(t *testing.T) {
	e := testkit.New(t)
	ctx := context.Background()
	if err := admin.CreateRider(ctx, e.Pool, "9876543210", "Ravi", "a-long-password"); err != nil {
		t.Fatal(err)
	}
	if err := admin.CreateRider(ctx, e.Pool, "9876543210", "Ravi", "a-long-password"); err != nil {
		t.Fatal(err)
	}
	if e.Count(`select count(*) from riders`) != 1 {
		t.Fatal("rider row missing or duplicated")
	}
	_, b := e.Do("POST", "/v1/auth/login", "", map[string]any{"phone": "9876543210", "password": "a-long-password"})
	if err := admin.SetPassword(ctx, e.Pool, "9876543210", "short"); err == nil || !strings.Contains(err.Error(), "at least") {
		t.Fatalf("short password accepted: %v", err)
	}
	if err := admin.SetPassword(ctx, e.Pool, "9876543210", "a-new-long-password"); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.Do("POST", "/v1/auth/login", "", map[string]any{"phone": "9876543210", "password": "a-long-password"}); st != 401 {
		t.Fatalf("old password still works: %d", st)
	}
	if st, _ := e.Do("POST", "/v1/auth/refresh", "", map[string]any{"refresh_token": b["refresh_token"]}); st != 401 {
		t.Fatalf("old refresh token survived password change: %d", st)
	}
	st, me := e.Do("POST", "/v1/auth/login", "", map[string]any{"phone": "9876543210", "password": "a-new-long-password"})
	if st != 200 {
		t.Fatalf("new password: %d %v", st, me)
	}
	if err := admin.SetPassword(ctx, e.Pool, "9000000000", "a-new-long-password"); err == nil {
		t.Fatal("unknown phone accepted")
	}
}

func TestCreateMerchant_CreatesOnceRejectsEmpty(t *testing.T) {
	e := testkit.New(t)
	ctx := context.Background()
	id, err := admin.CreateMerchant(ctx, e.Pool, "Fresh Shop")
	if err != nil || id == "" {
		t.Fatalf("create: %q %v", id, err)
	}
	again, err := admin.CreateMerchant(ctx, e.Pool, "Fresh Shop")
	if err != nil || again != id {
		t.Fatalf("second call: %q %v, want %q", again, err, id)
	}
	if n := e.Count(`select count(*) from merchants`); n != 1 {
		t.Fatalf("merchants = %d", n)
	}
	for _, bad := range []string{"", "   ", strings.Repeat("x", 101)} {
		if _, err := admin.CreateMerchant(ctx, e.Pool, bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

package httpapi_test

import (
	"encoding/base64"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/auth"
	"github.com/venkatmidhunmareedu/tazafy-backend/internal/testkit"
)

func errCode(t *testing.T, body map[string]any) string {
	t.Helper()
	e, ok := body["error"].(map[string]any)
	if !ok {
		t.Fatalf("no error object in %v", body)
	}
	return e["code"].(string)
}

func wantErr(t *testing.T, status int, body map[string]any, wantStatus int, wantCode string) {
	t.Helper()
	if status != wantStatus || errCode(t, body) != wantCode {
		t.Fatalf("got %d %v, want %d %s", status, body, wantStatus, wantCode)
	}
}

func staff(e *testkit.Env, phone, pw string) string {
	hash, err := auth.HashPassword(pw)
	if err != nil {
		e.T.Fatal(err)
	}
	var id string
	e.Scan(&id, `insert into users (phone, name) values ($1, 'Staff') returning id`, phone)
	e.Exec(`insert into auth_identities (user_id, provider, subject, secret_hash) values ($1, 'password', $2, $3)`, id, phone, hash)
	return id
}

func TestGoogleSignIn_CreatesUserAndIdentity_ThenReturnsSameUser(t *testing.T) {
	e := testkit.New(t)
	st, b := e.Do("POST", "/v1/auth/google", "", map[string]any{"id_token": "sub:g1", "phone": "9876543210", "name": " Asha "})
	if st != 200 || b["access_token"] == "" || b["refresh_token"] == "" {
		t.Fatalf("first sign-in: %d %v", st, b)
	}
	first := b["user"].(map[string]any)
	if first["name"] != "Asha" {
		t.Fatalf("name not trimmed: %v", first)
	}
	// Second sign-in ignores phone/name.
	st, b = e.Do("POST", "/v1/auth/google", "", map[string]any{"id_token": "sub:g1", "phone": "6000000000", "name": "Other"})
	if st != 200 || b["user"].(map[string]any)["id"] != first["id"] {
		t.Fatalf("second sign-in: %d %v", st, b)
	}
	if n := e.Count(`select count(*) from users`); n != 1 {
		t.Fatalf("users = %d", n)
	}
	if n := e.Count(`select count(*) from auth_identities where provider = 'google'`); n != 1 {
		t.Fatalf("identities = %d", n)
	}
}

func TestGoogleSignIn_MissingProfile_Returns422(t *testing.T) {
	e := testkit.New(t)
	st, b := e.Do("POST", "/v1/auth/google", "", map[string]any{"id_token": "sub:g1"})
	wantErr(t, st, b, 422, "profile_required")
	st, b = e.Do("POST", "/v1/auth/google", "", map[string]any{"id_token": "sub:g1", "phone": "12345", "name": "A"})
	wantErr(t, st, b, 422, "invalid_phone")
}

func TestGoogleSignIn_PhoneAlreadyTaken_Returns409AndCreatesNoIdentity(t *testing.T) {
	e := testkit.New(t)
	e.User("9876543210")
	st, b := e.Do("POST", "/v1/auth/google", "", map[string]any{"id_token": "sub:g1", "phone": "9876543210", "name": "Eve"})
	wantErr(t, st, b, 409, "phone_taken")
	if n := e.Count(`select count(*) from auth_identities`); n != 0 {
		t.Fatalf("identity created despite conflict: %d", n)
	}
	if n := e.Count(`select count(*) from users`); n != 1 {
		t.Fatalf("users = %d", n)
	}
}

func TestGoogleSignIn_InvalidToken_Returns401(t *testing.T) {
	e := testkit.New(t)
	st, b := e.Do("POST", "/v1/auth/google", "", map[string]any{"id_token": "garbage", "phone": "9876543210", "name": "A"})
	wantErr(t, st, b, 401, "invalid_id_token")
}

func TestRequests_RejectUnknownFieldsAndOversizeBodies(t *testing.T) {
	e := testkit.New(t)
	st, b := e.Do("POST", "/v1/auth/login", "", `{"phone":"9876543210","password":"x","extra":1}`)
	wantErr(t, st, b, 400, "invalid_json")
	st, b = e.Do("POST", "/v1/auth/login", "", `{"phone":"`+strings.Repeat("9", 2<<20)+`"}`)
	wantErr(t, st, b, 413, "body_too_large")
}

func TestPasswordLogin_Success(t *testing.T) {
	e := testkit.New(t)
	staff(e, "9876543210", "correct horse battery")
	st, b := e.Do("POST", "/v1/auth/login", "", map[string]any{"phone": "9876543210", "password": "correct horse battery"})
	if st != 200 || b["access_token"] == "" {
		t.Fatalf("%d %v", st, b)
	}
	st, me := e.Do("GET", "/v1/me", b["access_token"].(string), nil)
	if st != 200 || me["phone"] != "9876543210" || me["is_rider"] != false {
		t.Fatalf("me: %d %v", st, me)
	}
	if m, ok := me["merchants"].([]any); !ok || len(m) != 0 {
		t.Fatalf("merchants should be an empty array: %v", me["merchants"])
	}
}

func TestPasswordLogin_WrongPasswordAndUnknownPhone_AreIdentical401(t *testing.T) {
	e := testkit.New(t)
	staff(e, "9876543210", "correct horse battery")
	st1, b1 := e.Do("POST", "/v1/auth/login", "", map[string]any{"phone": "9876543210", "password": "nope-nope-nope"})
	st2, b2 := e.Do("POST", "/v1/auth/login", "", map[string]any{"phone": "9000000000", "password": "nope-nope-nope"})
	wantErr(t, st1, b1, 401, "invalid_credentials")
	if st1 != st2 || !reflect.DeepEqual(b1, b2) {
		t.Fatalf("responses differ: %d %v vs %d %v", st1, b1, st2, b2)
	}
}

func TestPasswordLogin_SixthFailureIsRateLimited(t *testing.T) {
	e := testkit.New(t)
	staff(e, "9876543210", "correct horse battery")
	for i := 1; i <= 5; i++ {
		st, b := e.Do("POST", "/v1/auth/login", "", map[string]any{"phone": "9876543210", "password": "wrong-wrong"})
		wantErr(t, st, b, 401, "invalid_credentials")
	}
	st, b := e.Do("POST", "/v1/auth/login", "", map[string]any{"phone": "9876543210", "password": "wrong-wrong"})
	wantErr(t, st, b, 429, "too_many_attempts")
	// Even the right password is refused while locked out.
	st, b = e.Do("POST", "/v1/auth/login", "", map[string]any{"phone": "9876543210", "password": "correct horse battery"})
	wantErr(t, st, b, 429, "too_many_attempts")
}

func login(t *testing.T, e *testkit.Env) (access, refresh string) {
	t.Helper()
	st, b := e.Do("POST", "/v1/auth/login", "", map[string]any{"phone": "9876543210", "password": "correct horse battery"})
	if st != 200 {
		t.Fatalf("login: %d %v", st, b)
	}
	return b["access_token"].(string), b["refresh_token"].(string)
}

func TestRefresh_RotatesAndOldTokenFails(t *testing.T) {
	e := testkit.New(t)
	staff(e, "9876543210", "correct horse battery")
	_, r1 := login(t, e)
	st, b := e.Do("POST", "/v1/auth/refresh", "", map[string]any{"refresh_token": r1})
	if st != 200 || b["refresh_token"] == r1 {
		t.Fatalf("refresh: %d %v", st, b)
	}
	st, b = e.Do("POST", "/v1/auth/refresh", "", map[string]any{"refresh_token": r1})
	wantErr(t, st, b, 401, "invalid_refresh_token")
}

func TestRefresh_ReusingRevokedTokenRevokesWholeFamily(t *testing.T) {
	e := testkit.New(t)
	staff(e, "9876543210", "correct horse battery")
	_, r1 := login(t, e)
	_, b := e.Do("POST", "/v1/auth/refresh", "", map[string]any{"refresh_token": r1})
	r2 := b["refresh_token"].(string)
	st, b := e.Do("POST", "/v1/auth/refresh", "", map[string]any{"refresh_token": r1}) // replay of stolen token
	wantErr(t, st, b, 401, "invalid_refresh_token")
	st, b = e.Do("POST", "/v1/auth/refresh", "", map[string]any{"refresh_token": r2}) // legit holder is cut off too
	wantErr(t, st, b, 401, "invalid_refresh_token")
	if n := e.Count(`select count(*) from refresh_tokens where revoked_at is null`); n != 0 {
		t.Fatalf("%d live tokens remain", n)
	}
}

func TestRefresh_ExpiredTokenFails(t *testing.T) {
	e := testkit.New(t)
	staff(e, "9876543210", "correct horse battery")
	_, r := login(t, e)
	e.Exec(`update refresh_tokens set expires_at = now() - interval '1 minute'`)
	st, b := e.Do("POST", "/v1/auth/refresh", "", map[string]any{"refresh_token": r})
	wantErr(t, st, b, 401, "invalid_refresh_token")
}

func TestLogout_RevokesRefreshToken(t *testing.T) {
	e := testkit.New(t)
	staff(e, "9876543210", "correct horse battery")
	_, r := login(t, e)
	if st, _ := e.Do("POST", "/v1/auth/logout", "", map[string]any{"refresh_token": r}); st != 204 {
		t.Fatalf("logout = %d", st)
	}
	st, b := e.Do("POST", "/v1/auth/refresh", "", map[string]any{"refresh_token": r})
	wantErr(t, st, b, 401, "invalid_refresh_token")
}

func TestAuthMiddleware_RejectsBadAccessTokens(t *testing.T) {
	e := testkit.New(t)
	id := staff(e, "9876543210", "correct horse battery")
	good, _ := login(t, e)
	seg := strings.Split(good, ".")
	enc := base64.RawURLEncoding.EncodeToString

	expired, _ := auth.Tokens{Secret: []byte(testkit.Secret), TTL: -time.Minute}.Sign(id)
	wrongKey, _ := auth.Tokens{Secret: []byte("another-secret-another-secret-123456"), TTL: time.Hour}.Sign(id)
	tampered := seg[0] + "." + enc([]byte(`{"sub":"00000000-0000-0000-0000-000000000000","exp":9999999999}`)) + "." + seg[2]
	none := enc([]byte(`{"alg":"none","typ":"JWT"}`)) + "." + enc([]byte(`{"sub":"`+id+`","exp":9999999999}`)) + "."

	for name, tok := range map[string]string{"tampered": tampered, "expired": expired, "wrong key": wrongKey, "alg none": none, "garbage": "abc"} {
		st, b := e.Do("GET", "/v1/me", tok, nil)
		if st != 401 || errCode(t, b) != "unauthorized" {
			t.Errorf("%s: got %d %v", name, st, b)
		}
	}
	if st, b := e.Do("GET", "/v1/me", "", nil); st != 401 {
		t.Errorf("no token: %d %v", st, b)
	}
	if st, _ := e.Do("GET", "/v1/me", good, nil); st != 200 {
		t.Errorf("good token: %d", st)
	}
}

func TestAuthMiddleware_BlockedUserGets403(t *testing.T) {
	e := testkit.New(t)
	staff(e, "9876543210", "correct horse battery")
	access, refresh := login(t, e)
	e.Exec(`update users set blocked_at = now()`)
	st, b := e.Do("GET", "/v1/me", access, nil)
	wantErr(t, st, b, 403, "account_blocked")
	st, b = e.Do("POST", "/v1/auth/login", "", map[string]any{"phone": "9876543210", "password": "correct horse battery"})
	wantErr(t, st, b, 403, "account_blocked")
	st, b = e.Do("POST", "/v1/auth/refresh", "", map[string]any{"refresh_token": refresh})
	wantErr(t, st, b, 403, "account_blocked")
}

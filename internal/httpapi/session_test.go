package httpapi_test

import (
	"reflect"
	"testing"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/testkit"
)

func TestSessionUser_FromLoginRefreshAndGoogle_EqualsGetMe(t *testing.T) {
	e := testkit.New(t)
	id := staff(e, "9111111111", "correct horse battery")
	m := e.Merchant("S")
	e.Exec(`insert into merchant_members (user_id, merchant_id, role) values ($1, $2, 'owner')`, id, m)
	e.Exec(`insert into riders (user_id) values ($1)`, id)

	st, s := e.Do("POST", "/v1/auth/login", "", map[string]any{"phone": " 9111111111 ", "password": "correct horse battery"}) // whitespace tolerated
	if st != 200 || s["token_type"] != "Bearer" {
		t.Fatalf("%d %v", st, s)
	}
	_, me := e.Do("GET", "/v1/me", s["access_token"].(string), nil)
	if !reflect.DeepEqual(s["user"], any(me)) || me["is_rider"] != true || len(me["merchants"].([]any)) != 1 {
		t.Fatalf("login user %v != me %v", s["user"], me)
	}
	st, r := e.Do("POST", "/v1/auth/refresh", "", map[string]any{"refresh_token": s["refresh_token"]})
	if st != 200 || !reflect.DeepEqual(r["user"], any(me)) {
		t.Fatalf("refresh user %v != me %v", r["user"], me)
	}

	st, g := e.Do("POST", "/v1/auth/google", "", map[string]any{"id_token": "sub:g9", "phone": "9222222222", "name": "G"})
	_, gme := e.Do("GET", "/v1/me", g["access_token"].(string), nil)
	if st != 200 || !reflect.DeepEqual(g["user"], any(gme)) || gme["is_rider"] != false || len(gme["merchants"].([]any)) != 0 {
		t.Fatalf("google user %v != me %v", g["user"], gme)
	}
}

func TestGoogleSignIn_ConcurrentFirstSignInOfSameSubjectAllSucceed(t *testing.T) {
	e := testkit.New(t)
	codes := raceN(8, func() int {
		st, _ := e.Do("POST", "/v1/auth/google", "", map[string]any{"id_token": "sub:race", "phone": "9333333333", "name": "Racer"})
		return st
	})
	if codes[200] != 8 {
		t.Fatalf("outcomes %v", codes)
	}
	if e.Count(`select count(*) from users`) != 1 {
		t.Fatal("duplicate users")
	}
}

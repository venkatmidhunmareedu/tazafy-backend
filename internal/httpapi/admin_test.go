package httpapi_test

import (
	"testing"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/testkit"
)

func TestAdminMe_NonAdminsGet403(t *testing.T) {
	f := newShop(t)
	for name, tok := range map[string]string{"customer": f.cust, "merchant": f.owner, "rider": f.rtok} {
		st, b := f.e.Do("GET", "/v1/admin/me", tok, nil)
		if st != 403 || b["error"].(map[string]any)["code"] != "not_admin" {
			t.Errorf("%s: %d %v", name, st, b)
		}
	}
	if st, _ := f.e.Do("GET", "/v1/admin/me", "", nil); st != 401 {
		t.Errorf("anonymous: %d", st)
	}
}

func TestAdminMe_AdminAndOwner(t *testing.T) {
	e := testkit.New(t)
	_, adm := e.Admin("9876544521", "admin")
	_, own := e.Admin("9876544522", "owner")
	st, b := e.Do("GET", "/v1/admin/me", adm, nil)
	if st != 200 || b["role"] != "admin" || b["phone"] != "98••••4521" {
		t.Fatalf("admin: %d %v", st, b)
	}
	if st, b = e.Do("GET", "/v1/admin/me", own, nil); st != 200 || b["role"] != "owner" {
		t.Fatalf("owner: %d %v", st, b)
	}
}

func TestAdmin_BlockedAdminRejected(t *testing.T) {
	e := testkit.New(t)
	id, tok := e.Admin("9876544521", "admin")
	e.Exec(`update users set blocked_at = now() where id = $1`, id)
	if st, b := e.Do("GET", "/v1/admin/me", tok, nil); st != 403 || b["error"].(map[string]any)["code"] != "account_blocked" {
		t.Fatalf("%d %v", st, b)
	}
}

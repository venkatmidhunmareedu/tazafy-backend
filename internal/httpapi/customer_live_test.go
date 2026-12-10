package httpapi_test

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Rider actions must reach the customer's stream: the app otherwise stays on "Rider assigned" through delivery.
func TestSSE_CustomerHearsRiderActions(t *testing.T) {
	f := newShop(t)
	f.e.StartHub()
	srv := httptest.NewServer(f.e.Handler)
	t.Cleanup(srv.Close)
	oid := f.order(1)
	f.ready(oid)
	did := f.assign(oid)
	cust := openSSE(t, srv, "/v1/events", f.cust)
	if cust.next(": connected", 5*time.Second) == "" {
		t.Fatal("no stream")
	}

	for _, step := range []string{"accept", "picked-up", "arrived"} {
		if st, b := f.rid("POST", "/deliveries/"+did+"/"+step, nil); st != 200 {
			t.Fatalf("%s: %d %v", step, st, b)
		}
		if cust.next("event: order_updated", 5*time.Second) == "" {
			t.Fatalf("customer not told of %s", step)
		}
	}
}

func TestShopPhoneAndCashLimitReachTheCustomer(t *testing.T) {
	f := newShop(t)
	_, admin := f.e.Admin("9000000009", "admin")
	st, b := acctDo(f.e, admin, "PATCH", "/shops/"+f.m, map[string]any{"phone": "12345"})
	if st != 422 {
		t.Fatalf("bad phone: %d %v", st, b)
	}
	st, b = acctDo(f.e, admin, "PATCH", "/shops/"+f.m, map[string]any{"phone": "9876500000", "reason": "x"})
	if st != 200 || b["phone"] != "9876500000" {
		t.Fatalf("%d %v", st, b)
	}
	if _, raw := f.e.DoRaw("GET", "/v1/catalog?merchant_id="+f.m, "", nil); !strings.Contains(raw, `"phone":"9876500000"`) {
		t.Fatal(raw)
	}
	if st, b = acctDo(f.e, admin, "PATCH", "/shops/"+f.m, map[string]any{"phone": ""}); st != 200 || b["phone"] != nil {
		t.Fatalf("clear: %d %v", st, b)
	}
	st, b = place(f.e, f.cust, line{f.p, 6}) // 600 against the default cap of 500
	wantErr(t, st, b, 422, "cod_cap_exceeded")
	msg, _ := str(b, "error", "message").(string)
	if !strings.Contains(msg, "₹500 ") {
		t.Fatal(msg)
	}
}

package httpapi_test

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMinOrder_MerchantSetsIt_CatalogShowsIt_SmallOrdersAreRejectedWithStockIntact(t *testing.T) {
	f := newShop(t) // product costs 100.00
	st, b := f.mer("PATCH", "/shop", map[string]any{"min_order_amount": 250})
	if f.ok(st, b, 200); b["min_order_amount"] != 250.0 {
		t.Fatalf("shop: %v", b)
	}
	if _, raw := f.e.DoRaw("GET", "/v1/catalog?merchant_id="+f.m, "", nil); !strings.Contains(raw, `"min_order_amount":250.00`) {
		t.Fatalf("catalog: %s", raw)
	}
	if st, b := place(f.e, f.cust, line{f.p, 2}); st != 422 || str(b, "error", "code") != "below_min_order" {
		t.Fatalf("200.00 order under a 250 minimum: %d %v", st, b)
	}
	if f.stock() != 10 {
		t.Fatal("rejected order kept the stock")
	}
	if st, b := place(f.e, f.cust, line{f.p, 3}); st != 201 {
		t.Fatalf("300.00 order: %d %v", st, b)
	}
	if st, _ := f.mer("PATCH", "/shop", map[string]any{"min_order_amount": -1}); st != 422 {
		t.Fatalf("negative minimum accepted: %d", st)
	}
}

func TestCustomerOrder_ShowsTheShopsRejectReason(t *testing.T) {
	f := newShop(t)
	oid := f.order(1)
	if _, b := f.e.Do("GET", "/v1/orders/"+oid, f.cust, nil); b["cancel_reason"] != nil {
		t.Fatalf("live order has a cancel reason: %v", b)
	}
	f.act(oid, "reject", map[string]any{"reason": "Out of delivery area"})
	if _, b := f.e.Do("GET", "/v1/orders/"+oid, f.cust, nil); b["cancel_reason"] != "merchant: Out of delivery area" {
		t.Fatalf("cancel_reason: %v", b["cancel_reason"])
	}
}

func TestSSE_CustomerStream_CatalogIsPublic_OrdersOnlyForTheirOwner(t *testing.T) {
	f := newShop(t)
	f.e.StartHub()
	srv := httptest.NewServer(f.e.Handler)
	t.Cleanup(srv.Close)
	_, strangerTok := f.e.User("9000000031")
	other := f.e.Merchant("Other")
	otherProduct := f.e.Product(other, "Dal", "50.00", 5, true)
	_, otherOwner := f.e.Member(other, "9000000032", "owner")

	anon := openSSE(t, srv, "/v1/events?merchant_id="+f.m, "")
	mine := openSSE(t, srv, "/v1/events?merchant_id="+f.m, f.cust)
	stranger := openSSE(t, srv, "/v1/events?merchant_id="+f.m, strangerTok)
	if anon.resp.StatusCode != 200 || mine.resp.StatusCode != 200 {
		t.Fatalf("status %d %d", anon.resp.StatusCode, mine.resp.StatusCode)
	}

	// Another shop's changes reach nobody here.
	f.e.Do("POST", "/v1/merchant/"+other+"/products/"+otherProduct+"/stock", otherOwner, map[string]any{"delta": 1})
	if l := anon.next("event:", 400*time.Millisecond); l != "" {
		t.Fatalf("other shop's change leaked: %q", l)
	}

	// Each kind of merchant change reaches signed-out shoppers.
	for name, change := range map[string]func(){
		"close shop":   func() { f.mer("PATCH", "/shop", map[string]any{"is_open": false}) },
		"hide product": func() { f.mer("PATCH", "/products/"+f.p, map[string]any{"is_active": false}) },
		"stock":        func() { f.mer("POST", "/products/"+f.p+"/stock", map[string]any{"delta": 5}) },
		"new product": func() {
			f.mer("POST", "/products", map[string]any{"category": "fruits", "name": "Mango", "price": 80, "unit": "1 kg", "stock_qty": 4})
		},
	} {
		change()
		if anon.next("event: catalog_updated", 5*time.Second) == "" {
			t.Fatalf("%s: signed-out stream not told", name)
		}
	}
	f.mer("PATCH", "/shop", map[string]any{"is_open": true})
	f.mer("PATCH", "/products/"+f.p, map[string]any{"is_active": true})

	// Order changes reach only the customer who owns the order.
	oid := f.order(1)
	f.act(oid, "accept", nil)
	f.ready(oid)
	f.assign(oid)
	for range 3 { // placed, accepted+ready collapse is fine: at least three order events arrive
		if mine.next("event: order_updated", 5*time.Second) == "" {
			t.Fatal("customer not told about their order")
		}
		if l := mine.next("data:", time.Second); !strings.Contains(l, oid) {
			t.Fatalf("data: %s", l)
		}
	}
	for _, s := range []*stream{anon, stranger} {
		for l := s.next("event:", 400*time.Millisecond); l != ""; l = s.next("event:", 400*time.Millisecond) {
			if !strings.Contains(l, "catalog_updated") {
				t.Fatalf("someone else's stream got %q", l)
			}
		}
	}

	// A bad token is refused rather than silently downgraded to anonymous.
	req, _ := http.NewRequest("GET", srv.URL+"/v1/events", nil)
	req.Header.Set("Authorization", "Bearer garbage")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("garbage token: %d", resp.StatusCode)
	}
}

func upload(f *fx, tok string, data []byte) (int, map[string]any) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, _ := mw.CreateFormFile("file", "photo.jpg")
	_, _ = part.Write(data)
	mw.Close()
	req := httptest.NewRequest("POST", "/v1/merchant/"+f.m+"/uploads/product-image", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	f.e.Handler.ServeHTTP(rec, req)
	var out map[string]any
	_ = jsonUnmarshal(rec.Body.String(), &out)
	return rec.Code, out
}

func TestProductImageUpload_StoresServesAndLimits(t *testing.T) {
	f := newShop(t)
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 64)...)

	st, b := upload(f, f.owner, png)
	url, _ := b["url"].(string)
	if st != 201 || !strings.HasPrefix(url, "http://example.com/uploads/") || !strings.HasSuffix(url, ".png") {
		t.Fatalf("upload: %d %v", st, b)
	}
	rec := httptest.NewRecorder()
	f.e.Handler.ServeHTTP(rec, httptest.NewRequest("GET", strings.TrimPrefix(url, "http://example.com"), nil))
	if rec.Code != 200 || !bytes.Equal(rec.Body.Bytes(), png) || rec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("serve: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	// The returned URL is accepted as a product image.
	if st, b := f.mer("PATCH", "/products/"+f.p, map[string]any{"image_url": url}); st != 200 || b["image_url"] != url {
		t.Fatalf("patch: %d %v", st, b)
	}

	if st, b := upload(f, f.owner, []byte("<html>not an image</html>")); st != 422 || str(b, "error", "code") != "unsupported_image" {
		t.Fatalf("html: %d %v", st, b)
	}
	big := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 5<<20)...)
	if st, b := upload(f, f.owner, big); st != 413 || str(b, "error", "code") != "image_too_large" {
		t.Fatalf("oversize: %d %v", st, b)
	}
	if st, _ := upload(f, f.cust, png); st != 403 {
		t.Fatalf("non-member upload: %d", st)
	}
	for _, path := range []string{"/uploads/..%2f..%2fetc%2fpasswd", "/uploads/nope.png", "/uploads/"} {
		rec := httptest.NewRecorder()
		f.e.Handler.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 404 {
			t.Fatalf("%s: %d", path, rec.Code)
		}
	}
}

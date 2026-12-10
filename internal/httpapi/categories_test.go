package httpapi_test

import (
	"testing"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/testkit"
)

func TestCategories(t *testing.T) {
	e := testkit.New(t)
	_, adm := e.Admin("9876544521", "admin")
	shop := e.Merchant("Test Kirana")
	pid := e.Product(shop, "Item", "10", 5, true)
	e.Exec(`update products set category = 'dairy' where id = $1`, pid)

	st, b := e.Do("GET", "/v1/categories", "", nil)
	if st != 200 || len(b["items"].([]any)) < 20 {
		t.Fatalf("public list: %d %v", st, b)
	}
	if st, _ := e.Do("POST", "/v1/admin/categories", "", map[string]any{"name": "X"}); st != 401 {
		t.Fatalf("anonymous create: %d", st)
	}
	st, b = e.Do("POST", "/v1/admin/categories", adm, map[string]any{"name": " Flowers ", "icon": "flower"})
	if st != 201 || b["key"] != "flowers" || b["name"] != "Flowers" {
		t.Fatalf("create: %d %v", st, b)
	}
	flowers := b["id"].(string)
	if st, b = e.Do("POST", "/v1/admin/categories", adm, map[string]any{"name": "flowers"}); st != 409 {
		t.Fatalf("duplicate name: %d %v", st, b)
	}
	if st, b = e.Do("PATCH", "/v1/admin/categories/"+flowers, adm, map[string]any{"name": "Fresh Flowers", "is_active": false}); st != 200 || b["key"] != "flowers" || b["is_active"] != false {
		t.Fatalf("update keeps the key: %d %v", st, b)
	}
	var dairy string
	e.Scan(&dairy, `select id::text from categories where key = 'dairy'`)
	if st, b = e.Do("DELETE", "/v1/admin/categories/"+dairy, adm, nil); st != 409 {
		t.Fatalf("in use: %d %v", st, b)
	}
	if st, b = e.Do("DELETE", "/v1/admin/categories/"+dairy, adm, map[string]any{"move_to": flowers}); st != 200 {
		t.Fatalf("move and delete: %d %v", st, b)
	}
	if n := e.Count(`select count(*) from products where category = 'flowers'`); n != 1 {
		t.Fatalf("products moved: %d", n)
	}
	if st, b = e.Do("PUT", "/v1/admin/categories/order", adm, map[string]any{"ids": []string{flowers}}); st != 422 {
		t.Fatalf("partial order: %d %v", st, b)
	}
}

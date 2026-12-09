package httpapi_test

import (
	"encoding/json"
	"fmt"
	"net/url"
	"testing"
)

type productPage struct {
	Items []struct {
		ID, Name, Category string
	} `json:"items"`
	NextCursor *string `json:"next_cursor"`
}

func (f *fx) page(query string) productPage {
	f.t.Helper()
	st, raw := f.e.DoRaw("GET", "/v1/merchant/"+f.m+"/products/page?"+query, f.owner, nil)
	if st != 200 {
		f.t.Fatalf("page %q: %d %s", query, st, raw)
	}
	var p productPage
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		f.t.Fatal(err)
	}
	return p
}

func TestProductPages_WalkEveryProductOnceInOrder_FilterAndSearchInSQL(t *testing.T) {
	f := newShop(t) // "Rice", category c, stock 10, active
	for i := range 6 {
		f.e.Product(f.m, fmt.Sprintf("Item %02d", i), "10.00", i, i != 5) // stocks 0..5, Item 05 hidden
	}
	f.e.Exec(`update products set category = 'veg' where name in ('Item 00', 'Item 01')`)
	f.e.Product(f.m, "50%_off", "1.00", 9, true)

	// Pages of 3 visit all 8 products exactly once, in (category, name) order, and stop.
	var names []string
	cursor := ""
	for pages := 0; ; pages++ {
		if pages > 5 {
			t.Fatal("paging never ended")
		}
		p := f.page("limit=3&cursor=" + url.QueryEscape(cursor))
		for _, it := range p.Items {
			names = append(names, it.Name)
		}
		if p.NextCursor == nil {
			break
		}
		cursor = *p.NextCursor
	}
	want := "[50%_off Item 02 Item 03 Item 04 Item 05 Rice Item 00 Item 01]"
	if fmt.Sprint(names) != want {
		t.Fatalf("walk: %v, want %s", names, want)
	}

	if p := f.page("category=veg"); len(p.Items) != 2 || p.NextCursor != nil {
		t.Fatalf("category filter: %+v", p)
	}
	if p := f.page("q=ITEM%200"); len(p.Items) != 6 {
		t.Fatalf("search is case-insensitive substring: %+v", p)
	}
	if p := f.page("q=" + url.QueryEscape("%_")); len(p.Items) != 1 || p.Items[0].Name != "50%_off" {
		t.Fatalf("%% and _ are literal in search: %+v", p)
	}
	if st, _ := f.e.DoRaw("GET", "/v1/merchant/"+f.m+"/products/page?cursor=garbage", f.owner, nil); st != 422 {
		t.Fatalf("bad cursor: %d", st)
	}

	// The summary counts everything, loaded or not; Item 05 is hidden so it is not active.
	st, s := f.mer("GET", "/products/summary", nil)
	f.ok(st, s, 200)
	if s["total"] != 8.0 || s["active"] != 7.0 || s["out"] != 1.0 || s["low"] != 4.0 || s["in_stock"] != 2.0 {
		t.Fatalf("summary: %v", s)
	}
	if cats := s["categories"].([]any); len(cats) != 2 {
		t.Fatalf("categories: %v", cats)
	}

	if st, b := f.mer("GET", "/products/"+f.p, nil); st != 200 || b["name"] != "Rice" {
		t.Fatalf("one product: %d %v", st, b)
	}
	if st, _ := f.mer("GET", "/products/not-a-uuid", nil); st != 404 {
		t.Fatalf("bad id: %d", st)
	}
}

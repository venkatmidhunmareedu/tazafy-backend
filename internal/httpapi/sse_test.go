package httpapi_test

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type stream struct {
	t     *testing.T
	lines chan string
	resp  *http.Response
}

// openSSE connects and returns once the response headers have arrived.
func openSSE(t *testing.T, srv *httptest.Server, path, tok string) *stream {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+path, nil)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	s := &stream{t: t, lines: make(chan string, 256), resp: resp}
	go func() {
		defer close(s.lines)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			s.lines <- sc.Text()
		}
	}()
	return s
}

// next returns the next line containing want, skipping others (pings, blanks); "" if none arrives in time.
func (s *stream) next(want string, within time.Duration) string {
	timeout := time.After(within)
	for {
		select {
		case l, ok := <-s.lines:
			if !ok {
				return ""
			}
			if strings.Contains(l, want) {
				return l
			}
		case <-timeout:
			return ""
		}
	}
}

func (s *stream) closed(within time.Duration) bool {
	timeout := time.After(within)
	for {
		select {
		case _, ok := <-s.lines:
			if !ok {
				return true
			}
		case <-timeout:
			return false
		}
	}
}

func TestSSE_MerchantStreamSeesOrderPlacedAndPings_ButNotOtherShopsEvents(t *testing.T) {
	f := newShop(t)
	f.e.StartHub()
	srv := httptest.NewServer(f.e.Handler)
	t.Cleanup(srv.Close) // registered before the streams' cancels, so it runs after them

	other := f.e.Merchant("Other")
	_, otherTok := f.e.Member(other, "9000000021", "owner")
	mine := openSSE(t, srv, "/v1/merchant/"+f.m+"/events", f.owner)
	theirs := openSSE(t, srv, "/v1/merchant/"+other+"/events", otherTok)
	if ct := mine.resp.Header.Get("Content-Type"); ct != "text/event-stream" || mine.resp.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("headers: %v", mine.resp.Header)
	}

	oid := f.order(1)
	if l := mine.next("event: order_placed", 5*time.Second); l == "" {
		t.Fatal("no order_placed")
	}
	data := mine.next("data:", time.Second)
	if !strings.Contains(data, `"order_id":"`+oid+`"`) || !strings.Contains(data, `"order_number":1`) {
		t.Fatalf("data: %s", data)
	}
	if mine.next(": ping", 3*time.Second) == "" {
		t.Fatal("no ping")
	}
	f.act(oid, "accept", nil)
	if mine.next("event: order_updated", 5*time.Second) == "" {
		t.Fatal("no order_updated")
	}
	if l := theirs.next("event:", 500*time.Millisecond); l != "" {
		t.Fatalf("other shop's stream got %q", l)
	}
}

func TestSSE_RiderStreamGetsOnlyItsOwnDeliveries_AndReassignedRiderIsToldOnce(t *testing.T) {
	f := newShop(t)
	f.e.StartHub()
	srv := httptest.NewServer(f.e.Handler)
	t.Cleanup(srv.Close) // registered before the streams' cancels, so it runs after them
	rider2, _, tok2 := f.e.Rider("9000000022")

	r1 := openSSE(t, srv, "/v1/rider/events", f.rtok)
	r2 := openSSE(t, srv, "/v1/rider/events", tok2)
	mer := openSSE(t, srv, "/v1/merchant/"+f.m+"/events", f.owner)

	oid := f.order(1)
	f.ready(oid)
	did := f.assign(oid)
	if r1.next("event: delivery_assigned", 5*time.Second) == "" {
		t.Fatal("rider 1 not told of assignment")
	}
	if l := r1.next("data:", time.Second); !strings.Contains(l, `{"delivery_id":"`+did+`"}`) {
		t.Fatalf("data: %s", l)
	}
	if l := r2.next("event: delivery_", 500*time.Millisecond); l != "" {
		t.Fatalf("rider 2 got %q", l)
	}
	if mer.next("event: delivery_updated", 5*time.Second) == "" {
		t.Fatal("merchant not told of delivery change")
	}

	f.act(oid, "assign", map[string]any{"rider_id": rider2}) // reassign away from rider 1
	if r1.next("event: delivery_updated", 5*time.Second) == "" {
		t.Fatal("rider 1 not told it lost the delivery")
	}
	if r2.next("event: delivery_assigned", 5*time.Second) == "" {
		t.Fatal("rider 2 not told of assignment")
	}
}

func TestSSE_RequiresAuthAndMembershipBeforeStreaming(t *testing.T) {
	f := newShop(t)
	f.e.StartHub()
	srv := httptest.NewServer(f.e.Handler)
	t.Cleanup(srv.Close) // registered before the streams' cancels, so it runs after them
	for _, c := range []struct {
		path, tok string
		want      int
	}{
		{"/v1/merchant/" + f.m + "/events", "", 401},
		{"/v1/merchant/" + f.m + "/events", "garbage", 401},
		{"/v1/merchant/" + f.m + "/events", f.cust, 403},
		{"/v1/rider/events", "", 401},
		{"/v1/rider/events", f.cust, 403},
	} {
		req, _ := http.NewRequest("GET", srv.URL+c.path, nil)
		if c.tok != "" {
			req.Header.Set("Authorization", "Bearer "+c.tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Fatalf("%s tok=%q: %d, want %d", c.path, c.tok, resp.StatusCode, c.want)
		}
	}
}

func TestSSE_StreamClosesWhenTheAccessTokenExpires(t *testing.T) {
	f := newShop(t)
	f.e.StartHub()
	srv := httptest.NewServer(f.e.Handler)
	t.Cleanup(srv.Close) // registered before the streams' cancels, so it runs after them
	f.e.Svc.Tokens.TTL = 2 * time.Second
	short, err := f.e.Svc.Tokens.Sign(f.ownerID)
	if err != nil {
		t.Fatal(err)
	}
	s := openSSE(t, srv, "/v1/merchant/"+f.m+"/events", short)
	if !s.closed(6 * time.Second) {
		t.Fatal("stream outlived its token")
	}
}

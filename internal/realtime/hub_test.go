package realtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func startHub(t *testing.T) (*Hub, *pgx.Conn) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := NewHub(url, "t_hub_"+randomSuffix())
	done := make(chan struct{})
	go func() { h.Run(ctx); close(done) }()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); <-done; conn.Close(context.Background()) })
	select {
	case <-h.Ready():
	case <-time.After(10 * time.Second):
		t.Fatal("hub not ready")
	}
	return h, conn
}

func randomSuffix() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func send(t *testing.T, conn *pgx.Conn, h *Hub, payload string) {
	t.Helper()
	if _, err := conn.Exec(context.Background(), `select pg_notify($1, $2)`, h.channel, payload); err != nil {
		t.Fatal(err)
	}
}

func forMerchant(m string) func(Event) bool { return func(e Event) bool { return e.MerchantID == m } }

func TestHub_DeliversRealNotifyToTheMatchingSubscriberOnly(t *testing.T) {
	h, conn := startHub(t)
	a, b := h.Subscribe(forMerchant("m1")), h.Subscribe(forMerchant("m2"))
	send(t, conn, h, `{"event":"order_placed","merchant_id":"m1","order_id":"o1","order_number":7}`)
	select {
	case e := <-a.C:
		if e.Event != "order_placed" || e.OrderID != "o1" || e.OrderNumber != 7 {
			t.Fatalf("%+v", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("m1 got nothing")
	}
	select {
	case e := <-b.C:
		t.Fatalf("m2 received %+v", e)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestHub_ReconnectsAfterItsListenConnectionIsKilled(t *testing.T) {
	h, conn := startHub(t)
	if _, err := conn.Exec(context.Background(), `select pg_terminate_backend(pid) from pg_stat_activity where application_name = $1`, h.AppName()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		s := h.Subscribe(forMerchant("m1")) // subscribers are dropped on a lost connection, so subscribe afresh each try
		send(t, conn, h, `{"event":"order_updated","merchant_id":"m1","order_id":"o2"}`)
		select {
		case e, ok := <-s.C:
			if ok && e.OrderID == "o2" {
				return
			}
		case <-time.After(300 * time.Millisecond):
		}
		s.Close()
	}
	t.Fatal("hub never recovered")
}

func TestHub_DropsASlowSubscriberWithoutBlockingOthers(t *testing.T) {
	h, conn := startHub(t)
	slow := h.Subscribe(forMerchant("m1"))
	fast := h.Subscribe(forMerchant("m1"))
	got := 0
	for i := 0; i < 100; i++ {
		send(t, conn, h, `{"event":"order_updated","merchant_id":"m1","order_id":"o"}`)
		for drained := false; !drained; {
			select {
			case <-fast.C:
				got++
			case <-time.After(5 * time.Millisecond):
				drained = true
			}
		}
	}
	if got != 100 {
		t.Fatalf("fast subscriber got %d of 100", got)
	}
	n := 0
	for range slow.C { // closed by the hub once its buffer overflowed
		n++
	}
	if n > 32 {
		t.Fatalf("slow subscriber buffered %d", n)
	}
}

func TestHub_StopClosesSubscribers(t *testing.T) {
	h, _ := startHub(t)
	s := h.Subscribe(forMerchant("m1"))
	h.dropAll(true)
	if _, ok := <-s.C; ok {
		t.Fatal("not closed")
	}
	if _, ok := <-h.Subscribe(forMerchant("m1")).C; ok {
		t.Fatal("subscribing after stop must give a closed channel")
	}
}

package realtime

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
)

// AdminNotice mirrors service.AdminNotice, the NOTIFY payload of the admin channel: ids only.
type AdminNotice struct {
	ID         int64  `json:"id"`
	Kind       string `json:"kind"`
	Action     string `json:"action"`
	EntityType string `json:"entity_type,omitempty"`
	EntityID   string `json:"entity_id,omitempty"`
	MerchantID string `json:"merchant_id,omitempty"`
}

// AdminListener is one dedicated LISTEN connection on the admin channel. Admins are few, so each SSE stream owns one
// instead of sharing a hub; a lost connection ends the stream and the client reconnects with its last activity id.
type AdminListener struct {
	conn *pgx.Conn
	C    chan AdminNotice // closed when the connection ends; Err then says why
	err  error
	stop context.CancelFunc
	done chan struct{}
}

// ListenAdmin connects with cfg, LISTENs on channel and returns once the LISTEN is active (nothing slips in after it).
func ListenAdmin(ctx context.Context, cfg *pgx.ConnConfig, channel string) (*AdminListener, error) {
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, "listen "+pgx.Identifier{channel}.Sanitize()); err != nil {
		_ = conn.Close(ctx)
		return nil, err
	}
	lctx, cancel := context.WithCancel(ctx)
	l := &AdminListener{conn: conn, C: make(chan AdminNotice, 64), stop: cancel, done: make(chan struct{})}
	go l.run(lctx)
	return l, nil
}

func (l *AdminListener) run(ctx context.Context) {
	defer close(l.done)
	defer close(l.C)
	for {
		n, err := l.conn.WaitForNotification(ctx)
		if err != nil {
			l.err = err
			return
		}
		var a AdminNotice
		if json.Unmarshal([]byte(n.Payload), &a) != nil {
			continue
		}
		select {
		case l.C <- a:
		case <-ctx.Done():
			return
		default: // a reader this slow is gone; end the stream so the client reconnects and replays
			l.err = context.DeadlineExceeded
			return
		}
	}
}

// Err is valid after C is closed.
func (l *AdminListener) Err() error { return l.err }

// Close stops the listener and releases the connection.
func (l *AdminListener) Close() {
	l.stop()
	<-l.done
	cctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = l.conn.Close(cctx)
}

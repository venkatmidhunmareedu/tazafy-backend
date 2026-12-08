// Package ratelimit has small in-memory limiters keyed by string (single process only).
package ratelimit

import (
	"sync"
	"time"

	"golang.org/x/time/rate"
)

const sweepEvery = 10 * time.Minute

// Keyed is a token bucket per key. Idle entries are swept lazily.
type Keyed struct {
	every time.Duration
	burst int
	mu    sync.Mutex
	m     map[string]*entry
	swept time.Time
}

type entry struct {
	l    *rate.Limiter
	seen time.Time
}

// NewKeyed allows `burst` events at once, refilling one per `every`.
func NewKeyed(every time.Duration, burst int) *Keyed {
	return &Keyed{every: every, burst: burst, m: map[string]*entry{}, swept: time.Now()}
}

func (k *Keyed) Allow(key string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := time.Now()
	if now.Sub(k.swept) > sweepEvery {
		idle := time.Duration(k.burst) * k.every // a bucket idle this long is full again
		for key, e := range k.m {
			if now.Sub(e.seen) > idle {
				delete(k.m, key)
			}
		}
		k.swept = now
	}
	e, ok := k.m[key]
	if !ok {
		e = &entry{l: rate.NewLimiter(rate.Every(k.every), k.burst)}
		k.m[key] = e
	}
	e.seen = now
	return e.l.Allow()
}

// Failures counts failures per key inside a fixed window.
type Failures struct {
	max    int
	window time.Duration
	mu     sync.Mutex
	m      map[string]*failure
	swept  time.Time
}

type failure struct {
	n     int
	until time.Time
}

func NewFailures(max int, window time.Duration) *Failures {
	return &Failures{max: max, window: window, m: map[string]*failure{}, swept: time.Now()}
}

// Blocked reports whether the key has used up its failures.
func (f *Failures) Blocked(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.m[key]
	return ok && time.Now().Before(e.until) && e.n >= f.max
}

func (f *Failures) Fail(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	if now.Sub(f.swept) > sweepEvery {
		for k, e := range f.m {
			if now.After(e.until) {
				delete(f.m, k)
			}
		}
		f.swept = now
	}
	e, ok := f.m[key]
	if !ok || now.After(e.until) {
		e = &failure{until: now.Add(f.window)}
		f.m[key] = e
	}
	e.n++
}

func (f *Failures) Reset(key string) {
	f.mu.Lock()
	delete(f.m, key)
	f.mu.Unlock()
}

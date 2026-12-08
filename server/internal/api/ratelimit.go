package api

import (
	"sync"
	"time"
)

// rateLimiter is a fixed-window limiter keyed by client (usually IP). It is
// safe for concurrent use; expired windows are swept as time moves on so the
// map cannot grow without bound.
type rateLimiter struct {
	mu      sync.Mutex
	limit   int
	window  time.Duration
	now     func() time.Time
	clients map[string]*rateWindow
	lastGC  time.Time
}

type rateWindow struct {
	start time.Time
	count int
}

func newRateLimiter(limit int, window time.Duration, now func() time.Time) *rateLimiter {
	if now == nil {
		now = time.Now
	}
	return &rateLimiter{limit: limit, window: window, now: now, clients: map[string]*rateWindow{}}
}

// allow records one request for key and reports whether it stays within the
// limit for the current window. Blocked requests still count, so a client that
// keeps hammering stays blocked until the window rolls over.
func (l *rateLimiter) allow(key string) bool {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.lastGC) >= l.window {
		for k, w := range l.clients {
			if now.Sub(w.start) >= l.window {
				delete(l.clients, k)
			}
		}
		l.lastGC = now
	}
	w := l.clients[key]
	if w == nil || now.Sub(w.start) >= l.window {
		w = &rateWindow{start: now}
		l.clients[key] = w
	}
	w.count++
	return w.count <= l.limit
}

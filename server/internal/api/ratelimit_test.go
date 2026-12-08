package api

import (
	"testing"
	"time"
)

func TestRateLimiter(t *testing.T) {
	now := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	l := newRateLimiter(2, time.Minute, func() time.Time { return now })

	for i := 1; i <= 2; i++ {
		if !l.allow("a") {
			t.Fatalf("request %d should be allowed", i)
		}
	}
	if l.allow("a") {
		t.Fatal("third request in the window should be blocked")
	}
	if !l.allow("b") {
		t.Fatal("other clients are independent")
	}
	now = now.Add(time.Minute)
	if !l.allow("a") {
		t.Fatal("a new window should allow again")
	}
}

func TestRateLimiterSweepsExpiredClients(t *testing.T) {
	now := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	l := newRateLimiter(1, time.Minute, func() time.Time { return now })
	l.allow("a")
	l.allow("b")
	now = now.Add(2 * time.Minute)
	l.allow("c")
	if _, ok := l.clients["a"]; ok {
		t.Fatal("expired client a should be swept")
	}
	if _, ok := l.clients["b"]; ok {
		t.Fatal("expired client b should be swept")
	}
	if _, ok := l.clients["c"]; !ok {
		t.Fatal("active client c should stay")
	}
}

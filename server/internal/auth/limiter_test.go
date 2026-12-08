package auth

import (
	"testing"
	"time"
)

func TestLoginLimiterBlocksAfterFailures(t *testing.T) {
	now := time.Unix(0, 0)
	l := newLoginLimiter(func() time.Time { return now })
	for i := 0; i < loginMaxFailures; i++ {
		if !l.Allow("alice") {
			t.Fatalf("attempt %d blocked too early", i+1)
		}
		l.Fail("alice")
	}
	if l.Allow("alice") {
		t.Fatal("alice should be blocked after the failure threshold")
	}
	if !l.Allow("bob") {
		t.Fatal("bob must not be affected by alice's failures")
	}
}

func TestLoginLimiterBlockExpiresAndDoubles(t *testing.T) {
	now := time.Unix(0, 0)
	l := newLoginLimiter(func() time.Time { return now })
	for i := 0; i < loginMaxFailures; i++ {
		l.Fail("alice")
	}
	now = now.Add(loginBaseBlock - time.Second)
	if l.Allow("alice") {
		t.Fatal("alice should still be blocked one second before expiry")
	}
	now = now.Add(time.Second)
	if !l.Allow("alice") {
		t.Fatal("alice should be unblocked after the first block expires")
	}
	l.Fail("alice")
	now = now.Add(loginBaseBlock)
	if l.Allow("alice") {
		t.Fatal("the second block should be twice as long")
	}
}

func TestLoginLimiterCapsBlock(t *testing.T) {
	if got := blockFor(loginMaxFailures + 100); got != loginMaxBlock {
		t.Fatalf("blockFor = %v, want cap %v", got, loginMaxBlock)
	}
}

func TestLoginLimiterReset(t *testing.T) {
	now := time.Unix(0, 0)
	l := newLoginLimiter(func() time.Time { return now })
	for i := 0; i < loginMaxFailures; i++ {
		l.Fail("alice")
	}
	l.Reset("alice")
	if !l.Allow("alice") {
		t.Fatal("reset should clear the block")
	}
}

package auth

import (
	"context"
	"sync"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/ids"
)

const (
	// loginMaxFailures is how many failed attempts a key may make before it
	// is blocked.
	loginMaxFailures = 5
	// loginBaseBlock is the first block, doubled on every further failure.
	loginBaseBlock = 30 * time.Second
	// loginMaxBlock caps the exponential block.
	loginMaxBlock = 15 * time.Minute
	// loginIdleAge is when a quiet entry is forgotten.
	loginIdleAge = time.Hour
	// loginMaxEntries bounds the map so unique keys cannot grow it without
	// limit.
	loginMaxEntries = 4096
)

// loginLimiter throttles failed logins per key (an account name or a 2FA
// user). It replaces the fixed sleeps that used to stall request goroutines:
// once a key failed too often, further attempts are refused immediately until
// its block expires.
type loginLimiter struct {
	mu      sync.Mutex
	now     func() time.Time
	entries map[string]*limitEntry
	// db, when set, backs the limiter in login_attempts so every replica
	// shares one throttle instead of multiplying the budget by the
	// replica count.
	db *database.DB
}

func (l *loginLimiter) dbCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 2*time.Second)
}

type limitEntry struct {
	failures     int
	lastFailure  time.Time
	blockedUntil time.Time
}

func newLoginLimiter(now func() time.Time) *loginLimiter {
	return &loginLimiter{now: now, entries: map[string]*limitEntry{}}
}

// Allow reports whether an attempt for key may proceed.
func (l *loginLimiter) Allow(key string) bool {
	if l.db != nil {
		now := l.now()
		ctx, cancel := l.dbCtx()
		defer cancel()
		var blockedUntil, lastAt string
		err := l.db.QueryRowContext(ctx, `SELECT blocked_until, last_at FROM login_attempts WHERE key = ?`, key).Scan(&blockedUntil, &lastAt)
		if err != nil {
			return true // fail open on a transient DB error; password check still runs
		}
		if blockedUntil != "" {
			if t, perr := ids.Parse(blockedUntil); perr == nil && now.Before(t) {
				return false
			}
		}
		if lastAt != "" {
			if t, perr := ids.Parse(lastAt); perr == nil && now.Sub(t) > loginIdleAge {
				_, _ = l.db.ExecContext(ctx, `DELETE FROM login_attempts WHERE key = ?`, key)
			}
		}
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[key]
	if !ok {
		return true
	}
	now := l.now()
	if now.Before(e.blockedUntil) {
		return false
	}
	if now.Sub(e.lastFailure) > loginIdleAge {
		delete(l.entries, key)
	}
	return true
}

// Fail records a failed attempt for key. At loginMaxFailures the key gets
// blocked, and each later failure doubles the block up to loginMaxBlock.
func (l *loginLimiter) Fail(key string) {
	if l.db != nil {
		now := l.now()
		ctx, cancel := l.dbCtx()
		defer cancel()
		var failures int
		var lastAt string
		err := l.db.QueryRowContext(ctx, `SELECT failures, last_at FROM login_attempts WHERE key = ?`, key).Scan(&failures, &lastAt)
		failures++
		if err == nil && lastAt != "" {
			if t, perr := ids.Parse(lastAt); perr == nil && now.Sub(t) > loginIdleAge {
				failures = 1
			}
		}
		blocked := ""
		if failures >= loginMaxFailures {
			blocked = ids.Format(now.Add(blockFor(failures)))
		}
		_, _ = l.db.ExecContext(ctx, `INSERT INTO login_attempts (key, failures, blocked_until, last_at, updated_at) VALUES (?,?,?,?,?)
			ON CONFLICT(key) DO UPDATE SET failures = excluded.failures, blocked_until = excluded.blocked_until,
			last_at = excluded.last_at, updated_at = excluded.updated_at`,
			key, failures, blocked, ids.Format(now), ids.Format(now))
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if len(l.entries) >= loginMaxEntries {
		l.sweepLocked(now)
	}
	e, ok := l.entries[key]
	if !ok {
		e = &limitEntry{}
		l.entries[key] = e
	}
	e.failures++
	e.lastFailure = now
	if e.failures >= loginMaxFailures {
		e.blockedUntil = now.Add(blockFor(e.failures))
	}
}

// Reset forgets key after a successful login.
func (l *loginLimiter) Reset(key string) {
	if l.db != nil {
		ctx, cancel := l.dbCtx()
		defer cancel()
		_, _ = l.db.ExecContext(ctx, `DELETE FROM login_attempts WHERE key = ?`, key)
		return
	}
	l.mu.Lock()
	delete(l.entries, key)
	l.mu.Unlock()
}

func blockFor(failures int) time.Duration {
	block := loginBaseBlock
	for i := loginMaxFailures; i < failures && block < loginMaxBlock; i++ {
		block *= 2
	}
	if block > loginMaxBlock {
		block = loginMaxBlock
	}
	return block
}

// sweepLocked drops idle entries and, if the map is still full, the oldest
// unblocked ones so memory stays bounded.
func (l *loginLimiter) sweepLocked(now time.Time) {
	for k, e := range l.entries {
		if now.Sub(e.lastFailure) > loginIdleAge && !now.Before(e.blockedUntil) {
			delete(l.entries, k)
		}
	}
	for len(l.entries) >= loginMaxEntries {
		var oldestKey string
		var oldest time.Time
		for k, e := range l.entries {
			if now.Before(e.blockedUntil) {
				continue
			}
			if oldestKey == "" || e.lastFailure.Before(oldest) {
				oldestKey, oldest = k, e.lastFailure
			}
		}
		if oldestKey == "" {
			return
		}
		delete(l.entries, oldestKey)
	}
}

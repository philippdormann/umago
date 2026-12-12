// Package leader elects a single worker among Umago replicas sharing one
// database. Only the leader runs rollups, pruning, mail, search-console
// and Polar syncs, and rollup-triggered notifications; every replica still
// serves collect and reads, and every replica writes its own ingested
// events to the shared database.
//
// The lease is a row in instance_leases, claimed atomically and renewed
// well inside its TTL, so a crashed leader loses leadership within one
// TTL and a delayed renewal can never produce two leaders at once: the
// conditional UPDATE only succeeds while we hold the row or it expired.
package leader

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/ids"
)

// LeaseName is the single lease every replica competes for.
const LeaseName = "background"

const (
	DefaultTTL    = 30 * time.Second
	renewInterval = 10 * time.Second
)

// Lease is one replica's claim on the background work.
type Lease struct {
	db     *database.DB
	holder string
	ttl    time.Duration
	leader atomic.Bool
}

// New returns a Lease for holder (random when empty).
func New(db *database.DB, holder string) *Lease {
	if holder == "" {
		var b [12]byte
		if _, err := rand.Read(b[:]); err == nil {
			holder = "umago-" + hex.EncodeToString(b[:])
		} else {
			holder = "umago-" + ids.Now()
		}
	}
	return &Lease{db: db, holder: holder, ttl: DefaultTTL}
}

// Holder is this replica's lease identity.
func (l *Lease) Holder() string { return l.holder }

// IsLeader reports the last known leadership state. It never blocks and
// never touches the database, so request handlers can call it cheaply.
func (l *Lease) IsLeader() bool { return l != nil && l.leader.Load() }

// Acquire tries to claim or renew the lease now.
func (l *Lease) Acquire(ctx context.Context) (bool, error) {
	now := time.Now().UTC()
	expires := ids.Format(now.Add(l.ttl))
	// Fast path: insert when free.
	res, err := l.db.ExecContext(ctx, `INSERT INTO instance_leases (name, holder, expires_at, updated_at)
		VALUES (?,?,?,?) ON CONFLICT(name) DO NOTHING`, LeaseName, l.holder, expires, ids.Format(now))
	if err == nil {
		if n, _ := res.RowsAffected(); n == 1 {
			l.leader.Store(true)
			return true, nil
		}
		// Row exists: take over only if we already hold it or it expired.
		res, err = l.db.ExecContext(ctx, `UPDATE instance_leases SET expires_at = ?, updated_at = ?
			WHERE name = ? AND (holder = ? OR expires_at < ?)`, expires, ids.Format(now), LeaseName, l.holder, ids.Format(now))
		if err != nil {
			return false, err
		}
		n, _ := res.RowsAffected()
		l.leader.Store(n == 1)
		return n == 1, nil
	}
	return false, fmt.Errorf("claim leader lease: %w", err)
}

// Release gives the lease up on shutdown so a peer can take over at once
// instead of waiting out the TTL.
func (l *Lease) Release(ctx context.Context) error {
	l.leader.Store(false)
	_, err := l.db.ExecContext(ctx, `DELETE FROM instance_leases WHERE name = ? AND holder = ?`, LeaseName, l.holder)
	return err
}

// Run renews the lease until ctx is cancelled, then releases it.
func (l *Lease) Run(ctx context.Context) {
	if _, err := l.Acquire(ctx); err != nil {
		l.leader.Store(false)
	}
	t := time.NewTicker(renewInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			// Best-effort release with a fresh short context.
			rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = l.Release(rctx)
			cancel()
			return
		case <-t.C:
			if _, err := l.Acquire(ctx); err != nil && ctx.Err() == nil {
				l.leader.Store(false)
			}
		}
	}
}

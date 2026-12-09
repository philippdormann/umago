package rollup

import (
	"context"
	"testing"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
)

func TestPruneDropsOldRollups(t *testing.T) {
	db, err := database.OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	old, edge, recent := "2024-01-01", "2025-12-08", "2026-12-08"
	for _, day := range []string{old, edge, recent} {
		exec(`INSERT INTO hourly_stats (site_id, hour) VALUES ('s1', ?)`, day+"T05")
		exec(`INSERT INTO daily_stats (site_id, day, dim, key) VALUES ('s1', ?, 'total', '')`, day)
		exec(`INSERT INTO visit_stats (site_id, day) VALUES ('s1', ?)`, day)
	}

	n, err := Prune(ctx, db, 365, now)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("pruned %d rows, want 3 (one per table)", n)
	}
	for _, q := range []string{
		`SELECT COUNT(*) FROM hourly_stats WHERE hour < ?`,
		`SELECT COUNT(*) FROM daily_stats WHERE day < ?`,
		`SELECT COUNT(*) FROM visit_stats WHERE day < ?`,
	} {
		var left int
		if err := db.QueryRowContext(ctx, q, edge).Scan(&left); err != nil {
			t.Fatal(err)
		}
		if left != 0 {
			t.Fatalf("%s left %d old rows", q, left)
		}
	}
	var kept int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM daily_stats`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != 2 {
		t.Fatalf("kept %d daily rows, want the cutoff day and today", kept)
	}

	// A zero or negative retention keeps everything.
	if n, err := Prune(ctx, db, 0, now); err != nil || n != 0 {
		t.Fatalf("zero retention: n=%d err=%v", n, err)
	}
}

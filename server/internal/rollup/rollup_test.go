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
		exec(`INSERT INTO daily_event_props (site_id, day, event_name, prop_key, prop_value) VALUES ('s1', ?, 'signup', 'plan', 'pro')`, day)
		exec(`INSERT INTO daily_users (site_id, day, distinct_id) VALUES ('s1', ?, 'user-1')`, day)
	}

	n, err := Prune(ctx, db, 365, now)
	if err != nil {
		t.Fatal(err)
	}
	if n != 5 {
		t.Fatalf("pruned %d rows, want 5 (one per table)", n)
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

func TestDayBehaviorRollups(t *testing.T) {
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
	exec(`INSERT INTO sites (id, name, domain, created_at, updated_at) VALUES ('s1', 'S', 's.example.com', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	day := time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)
	ev := func(id int64, ts, kind, name, visitor, distinct, visit string) {
		t.Helper()
		exec(`INSERT INTO events (id, site_id, ts, kind, name, path, visitor, distinct_id, visit_id) VALUES (?,?,?,?,?, '', ?, ?, ?)`,
			id, "s1", ts, kind, name, visitor, distinct, visit)
	}
	ev(1, "2026-03-04T10:00:00", "pageview", "", "v1", "user-1", "vis-a")
	ev(2, "2026-03-04T10:05:00", "event", "signup", "v1", "user-1", "vis-a")
	ev(3, "2026-03-04T11:00:00", "event", "signup", "v2", "user-2", "vis-b")
	ev(4, "2026-03-04T12:00:00", "event", "signup", "v3", "", "vis-c")
	exec(`INSERT INTO event_data (id, site_id, event_id, key, sval) VALUES ('ed1', 's1', 2, 'plan', 'pro')`)
	exec(`INSERT INTO event_data (id, site_id, event_id, key, sval) VALUES ('ed2', 's1', 3, 'plan', 'pro')`)
	exec(`INSERT INTO event_data (id, site_id, event_id, key, sval) VALUES ('ed3', 's1', 4, 'plan', 'free')`)

	if err := Day(ctx, db, "s1", day); err != nil {
		t.Fatal(err)
	}
	var events, visitors, users int
	if err := db.QueryRowContext(ctx, `SELECT events, visitors, users FROM daily_event_props
		WHERE site_id='s1' AND day='2026-03-04' AND event_name='signup' AND prop_key='plan' AND prop_value='pro'`).Scan(&events, &visitors, &users); err != nil {
		t.Fatal(err)
	}
	if events != 2 || visitors != 2 || users != 2 {
		t.Fatalf("plan=pro: events=%d visitors=%d users=%d, want 2/2/2", events, visitors, users)
	}
	// The anonymous signup (user 3, no distinct_id) counts as an event but
	// never as a user row.
	var pv, evCount, visits int
	if err := db.QueryRowContext(ctx, `SELECT pageviews, events, visits FROM daily_users
		WHERE site_id='s1' AND day='2026-03-04' AND distinct_id='user-1'`).Scan(&pv, &evCount, &visits); err != nil {
		t.Fatal(err)
	}
	if pv != 1 || evCount != 1 || visits != 1 {
		t.Fatalf("user-1: pv=%d events=%d visits=%d, want 1/1/1", pv, evCount, visits)
	}
	var userRows int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM daily_users WHERE site_id='s1' AND day='2026-03-04'`).Scan(&userRows); err != nil {
		t.Fatal(err)
	}
	if userRows != 2 {
		t.Fatalf("daily_users rows = %d, want 2 (identified only)", userRows)
	}

	// Opting out clears the day's behavior rows on rebuild.
	exec(`UPDATE sites SET behavior_rollups_enabled = 0 WHERE id = 's1'`)
	if err := Day(ctx, db, "s1", day); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM daily_event_props WHERE site_id='s1'`).Scan(&userRows); err != nil {
		t.Fatal(err)
	}
	if userRows != 0 {
		t.Fatalf("after opt-out props rows = %d, want 0", userRows)
	}
}

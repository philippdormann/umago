package stats

import (
	"context"
	"testing"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
)

func TestEventPropsRollup(t *testing.T) {
	db, err := database.OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	ins := func(day, value string, events, visitors, users int) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `INSERT INTO daily_event_props (site_id, day, event_name, prop_key, prop_value, events, visitors, users)
			VALUES ('s1', ?, 'signup', 'plan', ?, ?, ?, ?)`, day, value, events, visitors, users); err != nil {
			t.Fatal(err)
		}
	}
	ins("2026-01-01", "pro", 3, 2, 2)
	ins("2026-01-02", "pro", 1, 1, 1)
	ins("2026-01-02", "free", 5, 4, 0)
	s := New(db)
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)

	keys, err := s.EventKeysRollup(ctx, "s1", "signup", from, to, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0].Key != "plan" || keys[0].Events != 9 {
		t.Fatalf("keys: %+v", keys)
	}
	vals, total, err := s.EventValuesRollup(ctx, "s1", "signup", "plan", from, to, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 9 || len(vals) != 2 {
		t.Fatalf("vals=%+v total=%d, want 2 rows totalling 9", vals, total)
	}
	if vals[0].Value != "free" || vals[0].Count != 5 || vals[0].Visitors != 4 || vals[0].Users != 0 {
		t.Fatalf("free row: %+v", vals[0])
	}
	if vals[1].Value != "pro" || vals[1].Count != 4 || vals[1].Visitors != 3 || vals[1].Users != 3 {
		t.Fatalf("pro row: %+v", vals[1])
	}
}

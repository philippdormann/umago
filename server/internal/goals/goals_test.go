package goals

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/ids"
)

func newTestStore(t *testing.T) (*Store, *database.DB) {
	t.Helper()
	db, err := database.OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ddl := `CREATE TABLE IF NOT EXISTS goals (
		id TEXT PRIMARY KEY, site_id TEXT NOT NULL, name TEXT NOT NULL, type TEXT NOT NULL,
		event_name TEXT NOT NULL DEFAULT '', path TEXT NOT NULL DEFAULT '',
		enabled INTEGER NOT NULL DEFAULT 1, position INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
		CREATE INDEX IF NOT EXISTS goals_site_position ON goals(site_id, position);
		CREATE TABLE IF NOT EXISTS events (
		id INTEGER PRIMARY KEY, site_id TEXT NOT NULL, ts TEXT NOT NULL, kind TEXT NOT NULL,
		name TEXT NOT NULL DEFAULT '', path TEXT NOT NULL DEFAULT '', visitor TEXT NOT NULL DEFAULT '')`
	if _, err := db.ExecContext(context.Background(), ddl); err != nil {
		t.Fatal(err)
	}
	return New(db), db
}

func boolp(b bool) *bool       { return &b }
func intp(i int) *int          { return &i }
func approx(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestGoalCreateValidation(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := context.Background()
	bad := []Input{
		{Name: "", Type: "event", EventName: "signup"},
		{Name: strings.Repeat("n", 81), Type: "event", EventName: "signup"},
		{Name: "Ok", Type: "click", EventName: "signup"},
		{Name: "Ok", Type: "event"},
		{Name: "Ok", Type: "event", EventName: strings.Repeat("e", 51)},
		{Name: "Ok", Type: "page"},
		{Name: "Ok", Type: "page", Path: "pricing"},
		{Name: "Ok", Type: "page", Path: "/" + strings.Repeat("p", 200)},
		{Name: "Ok", Type: "event", EventName: "signup", Position: intp(-1)},
	}
	for _, in := range bad {
		if _, err := s.Create(ctx, "site_1", in); !errors.Is(err, ErrInvalid) {
			t.Fatalf("create %+v: expected ErrInvalid, got %v", in, err)
		}
	}
	if list, err := s.List(ctx, "site_1"); err != nil || len(list) != 0 {
		t.Fatalf("invalid creates must not persist: %+v %v", list, err)
	}
}

func TestGoalCRUD(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := context.Background()

	first, err := s.Create(ctx, "site_1", Input{Name: "Signups", Type: "event", EventName: "signup"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(first.ID, "gol_") || !first.Enabled || first.Position != 0 {
		t.Fatalf("defaults: %+v", first)
	}
	second, err := s.Create(ctx, "site_1", Input{Name: "Pricing", Type: "page", Path: "/pricing", Enabled: boolp(false), Position: intp(5)})
	if err != nil {
		t.Fatal(err)
	}
	if second.Enabled || second.Position != 5 {
		t.Fatalf("explicit enabled/position: %+v", second)
	}
	third, err := s.Create(ctx, "site_1", Input{Name: "Middle", Type: "page", Path: "/about", Position: intp(3)})
	if err != nil {
		t.Fatal(err)
	}

	list, err := s.List(ctx, "site_1")
	if err != nil || len(list) != 3 {
		t.Fatalf("list: %+v %v", list, err)
	}
	wantOrder := []string{first.ID, third.ID, second.ID}
	for i, id := range wantOrder {
		if list[i].ID != id {
			t.Fatalf("list order[%d] = %s, want %s (all: %+v)", i, list[i].ID, id, list)
		}
	}
	if list[2].Enabled {
		t.Fatal("disabled goal must appear in List as disabled")
	}
	// Default position continues past the site max.
	fourth, err := s.Create(ctx, "site_1", Input{Name: "Last", Type: "event", EventName: "click"})
	if err != nil || fourth.Position != 6 {
		t.Fatalf("default position past max: %+v %v", fourth, err)
	}

	got, err := s.Get(ctx, "site_1", first.ID)
	if err != nil || got.Name != "Signups" {
		t.Fatalf("get: %+v %v", got, err)
	}
	if _, err := s.Get(ctx, "site_1", "gol_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing get: %v", err)
	}
	if _, err := s.Get(ctx, "site_2", first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other-site get: %v", err)
	}

	// Patch: name only keeps the rest.
	patched, err := s.Update(ctx, "site_1", second.ID, Input{Name: "Pricing v2"})
	if err != nil {
		t.Fatal(err)
	}
	if patched.Name != "Pricing v2" || patched.Path != "/pricing" || patched.Enabled {
		t.Fatalf("patch name: %+v", patched)
	}
	// Patch: empty input changes nothing but updated_at.
	again, err := s.Update(ctx, "site_1", second.ID, Input{})
	if err != nil || again.Name != "Pricing v2" || again.Path != "/pricing" {
		t.Fatalf("empty patch: %+v %v", again, err)
	}
	// Switching type without the new type's field fails validation.
	if _, err := s.Update(ctx, "site_1", second.ID, Input{Type: "event"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("type switch without event_name: %v", err)
	}
	switched, err := s.Update(ctx, "site_1", second.ID, Input{Type: "event", EventName: "checkout", Enabled: boolp(true)})
	if err != nil {
		t.Fatal(err)
	}
	if switched.Type != "event" || switched.EventName != "checkout" || !switched.Enabled {
		t.Fatalf("type switch: %+v", switched)
	}
	if _, err := s.Update(ctx, "site_1", "gol_missing", Input{Name: "X"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing update: %v", err)
	}

	if err := s.Delete(ctx, "site_1", third.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, "site_1", third.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted get: %v", err)
	}
	if err := s.Delete(ctx, "site_1", third.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}

func insertEvent(t *testing.T, db *database.DB, siteID string, ts time.Time, kind, name, path, visitor string) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(),
		`INSERT INTO events (site_id, ts, kind, name, path, visitor) VALUES (?,?,?,?,?,?)`,
		siteID, ids.Format(ts), kind, name, path, visitor); err != nil {
		t.Fatal(err)
	}
}

func TestGoalEvaluate(t *testing.T) {
	s, db := newTestStore(t)
	ctx := context.Background()
	at := func(day, hour int) time.Time { return time.Date(2026, 1, day, hour, 0, 0, 0, time.UTC) }

	// Signup events: 4 conversions, 3 visitor-days (v1 twice on Jan 1
	// counts once; v1 again on Jan 2 counts again).
	insertEvent(t, db, "site_1", at(1, 10), "event", "signup", "", "v1")
	insertEvent(t, db, "site_1", at(1, 11), "event", "signup", "", "v1")
	insertEvent(t, db, "site_1", at(1, 12), "event", "signup", "", "v2")
	insertEvent(t, db, "site_1", at(2, 10), "event", "signup", "", "v1")
	// Excluded: at the exclusive `to`, and on another site.
	insertEvent(t, db, "site_1", time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC), "event", "signup", "", "v9")
	insertEvent(t, db, "site_2", at(1, 10), "event", "signup", "", "v1")

	// /pricing pageviews: 4 conversions, 3 visitor-days. The event-kind
	// row with the same path must not count toward the page goal.
	insertEvent(t, db, "site_1", at(1, 10), "pageview", "", "/pricing", "v3")
	insertEvent(t, db, "site_1", at(1, 11), "pageview", "", "/pricing", "v3")
	insertEvent(t, db, "site_1", at(1, 12), "pageview", "", "/pricing", "v1")
	insertEvent(t, db, "site_1", at(2, 10), "pageview", "", "/pricing", "v3")
	insertEvent(t, db, "site_1", at(1, 13), "event", "click", "/pricing", "v8")
	insertEvent(t, db, "site_1", at(1, 14), "pageview", "", "/about", "v5")

	signup, err := s.Create(ctx, "site_1", Input{Name: "Signups", Type: "event", EventName: "signup"})
	if err != nil {
		t.Fatal(err)
	}
	pricing, err := s.Create(ctx, "site_1", Input{Name: "Pricing", Type: "page", Path: "/pricing"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, "site_1", Input{Name: "Old signups", Type: "event", EventName: "signup", Enabled: boolp(false)}); err != nil {
		t.Fatal(err)
	}

	from, to := at(1, 0), time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	results, err := s.Evaluate(ctx, "site_1", from, to, 12)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("disabled goal excluded from Evaluate: %+v", results)
	}
	byID := map[string]Result{}
	for _, r := range results {
		byID[r.Goal.ID] = r
	}
	for id, want := range map[string]struct {
		conv, vis int
		rate      float64
	}{
		signup.ID:  {4, 3, 0.25},
		pricing.ID: {4, 3, 0.25},
	} {
		r, ok := byID[id]
		if !ok {
			t.Fatalf("missing result for %s", id)
		}
		if r.Conversions != want.conv || r.Visitors != want.vis || !approx(r.ConversionRate, want.rate) || r.Truncated {
			t.Fatalf("goal %s: got %+v, want conversions=%d visitors=%d rate=%v", id, r, want.conv, want.vis, want.rate)
		}
		// 12 total visitors is below the honesty base: the Wilson interval
		// must bracket the rate and Reliable must be false.
		if r.Reliable || !(r.RateLow < want.rate && want.rate < r.RateHigh) {
			t.Fatalf("goal %s: CI/reliable = %.4f..%.4f reliable=%v for rate %v", id, r.RateLow, r.RateHigh, r.Reliable, want.rate)
		}
	}

	// No site visitors: rate stays 0 rather than dividing by zero.
	results, err = s.Evaluate(ctx, "site_1", from, to, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results {
		if r.ConversionRate != 0 {
			t.Fatalf("zero totalVisitors rate: %+v", r)
		}
	}
}

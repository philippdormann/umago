package people

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/ids"
)

func newPeopleStore(t *testing.T) (*Store, *database.DB) {
	t.Helper()
	db, err := database.OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return New(db), db
}

func seedUserDay(t *testing.T, db *database.DB, site, user, day string, pv, ev, visits int) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(),
		`INSERT INTO daily_users (site_id, day, distinct_id, pageviews, events, visits) VALUES (?,?,?,?,?,?)`,
		site, day, user, pv, ev, visits); err != nil {
		t.Fatal(err)
	}
}

func TestListAndProfile(t *testing.T) {
	s, db := newPeopleStore(t)
	ctx := context.Background()
	seedUserDay(t, db, "site_1", "user-1", "2026-01-05", 3, 1, 1)
	seedUserDay(t, db, "site_1", "user-1", "2026-01-12", 2, 4, 2)
	seedUserDay(t, db, "site_1", "user-2", "2026-01-20", 9, 0, 1)

	rows, err := s.List(ctx, "site_1", "", SortActive, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].DistinctID != "user-1" {
		t.Fatalf("list active: %+v", rows)
	}
	if rows[0].ActiveDays != 2 || rows[0].Events != 5 || rows[0].FirstSeen != "2026-01-05" || rows[0].LastSeen != "2026-01-12" {
		t.Fatalf("user-1 row: %+v", rows[0])
	}
	rows, err = s.List(ctx, "site_1", "ser-2", "", 10, 0)
	if err != nil || len(rows) != 1 || rows[0].DistinctID != "user-2" {
		t.Fatalf("query list: %+v err=%v", rows, err)
	}

	// Recent raw activity + goal hit for user-1.
	at := time.Date(2026, 1, 12, 10, 0, 0, 0, time.UTC)
	var evID int64
	if err := db.QueryRowContext(ctx, `INSERT INTO events (site_id, ts, kind, name, path, visitor, distinct_id, visit_id)
		VALUES ('site_1', ?, 'event', 'signup', '', 'v1', 'user-1', 'vis1') RETURNING id`, ids.Format(at)).Scan(&evID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO event_data (id, site_id, event_id, key, sval) VALUES ('ed1', 'site_1', ?, 'plan', 'pro')`, evID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO goals (id, site_id, name, type, event_name, path, enabled, position, created_at, updated_at)
		VALUES ('gol_1', 'site_1', 'Signups', 'event', 'signup', '', 1, 0, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	prof, err := s.Profile(ctx, "site_1", "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(prof.RecentEvents) != 1 || prof.RecentEvents[0].Name != "signup" ||
		len(prof.RecentEvents[0].Props) != 1 || prof.RecentEvents[0].Props[0].Value != "pro" {
		t.Fatalf("profile events: %+v", prof.RecentEvents)
	}
	if len(prof.GoalHits) != 1 || prof.GoalHits[0].Conversions != 1 {
		t.Fatalf("goal hits: %+v", prof.GoalHits)
	}
	if _, err := s.Profile(ctx, "site_1", "ghost"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing profile err = %v, want ErrNotFound", err)
	}
}

func TestCohorts(t *testing.T) {
	s, db := newPeopleStore(t)
	ctx := context.Background()
	// 2026-01-05 and 2026-01-12 are Mondays.
	seedUserDay(t, db, "site_1", "a", "2026-01-05", 2, 1, 1)
	seedUserDay(t, db, "site_1", "a", "2026-01-12", 1, 0, 1)
	seedUserDay(t, db, "site_1", "a", "2026-01-19", 1, 2, 1)
	seedUserDay(t, db, "site_1", "b", "2026-01-05", 4, 0, 1)
	seedUserDay(t, db, "site_1", "c", "2026-01-12", 1, 1, 1)
	seedUserDay(t, db, "site_1", "c", "2026-01-19", 1, 0, 1)
	if _, err := db.ExecContext(ctx, `INSERT INTO daily_stats (site_id, day, dim, key, pageviews, visitors)
		VALUES ('site_1', '2026-01-05', 'total', '', 20, 5), ('site_1', '2026-01-12', 'total', '', 10, 3), ('site_1', '2026-01-19', 'total', '', 10, 3)`); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 26, 9, 0, 0, 0, time.UTC) // a Monday
	rep, err := s.Cohorts(ctx, "site_1", now)
	if err != nil {
		t.Fatal(err)
	}
	if rep.IdentifiedUsers != 3 {
		t.Fatalf("identified users = %d, want 3", rep.IdentifiedUsers)
	}
	// Identified pageviews 10 of 40 total in span.
	if rep.IdentifiedPageviewsShare != 0.25 {
		t.Fatalf("share = %v, want 0.25", rep.IdentifiedPageviewsShare)
	}
	if len(rep.Cohorts) != 2 {
		t.Fatalf("cohorts = %+v, want 2", rep.Cohorts)
	}
	// Newest first: Jan 12 cohort (user c alone).
	c12 := rep.Cohorts[0]
	if c12.Week != "2026-01-12" || c12.Users != 1 || c12.Reliable {
		t.Fatalf("jan12 cohort: %+v", c12)
	}
	if c12.Retention[0].Rate != 1 || c12.Retention[1].Rate != 1 || c12.Retention[2].Rate != 0 {
		t.Fatalf("jan12 retention: %+v", c12.Retention[:3])
	}
	c05 := rep.Cohorts[1]
	if c05.Week != "2026-01-05" || c05.Users != 2 {
		t.Fatalf("jan05 cohort: %+v", c05)
	}
	if c05.Retention[0].Rate != 1 || c05.Retention[1].Rate != 0.5 || c05.Retention[2].Rate != 0.5 {
		t.Fatalf("jan05 retention: %+v", c05.Retention[:3])
	}
	// Week 2 (Jan 19 week elapsed by Jan 26) observable; week 3 not.
	if !c05.Retention[2].Observable || c05.Retention[3].Observable {
		t.Fatalf("observability: %+v", c05.Retention[:4])
	}
	if c05.PageviewsPerUser != 4 { // (4 + 6) / 2
		t.Fatalf("pv/user = %v, want 4", c05.PageviewsPerUser)
	}
}

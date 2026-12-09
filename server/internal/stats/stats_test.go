package stats

import (
	"context"
	"testing"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/ids"
)

func TestWindow(t *testing.T) {
	now := time.Date(2026, 3, 4, 15, 42, 0, 0, time.UTC)
	for _, c := range []struct {
		rng    string
		from   string
		to     string
		bucket string
	}{
		// The hour-bucketed short ranges end at the current hour.
		{"24h", "2026-03-03T16:00:00Z", "2026-03-04T16:00:00Z", "hour"},
		{"48h", "2026-03-02T16:00:00Z", "2026-03-04T16:00:00Z", "hour"},
		// The rest run to the end of today.
		{"7d", "2026-02-26T00:00:00Z", "2026-03-05T00:00:00Z", "hour"},
		{"30d", "2026-02-03T00:00:00Z", "2026-03-05T00:00:00Z", "day"},
		{"90d", "2025-12-05T00:00:00Z", "2026-03-05T00:00:00Z", "day"},
		{"180d", "2025-09-06T00:00:00Z", "2026-03-05T00:00:00Z", "day"},
	} {
		from, to, bucket := Window(c.rng, now)
		if from.Format(time.RFC3339) != c.from || to.Format(time.RFC3339) != c.to || bucket != c.bucket {
			t.Errorf("%s: got %s..%s/%s, want %s..%s/%s", c.rng, from.Format(time.RFC3339), to.Format(time.RFC3339), bucket, c.from, c.to, c.bucket)
		}
	}
}

func TestValidRange(t *testing.T) {
	for _, r := range Ranges {
		if !ValidRange(r) {
			t.Errorf("%s should be valid", r)
		}
	}
	for _, r := range []string{"", "12h", "1y", "48H"} {
		if ValidRange(r) {
			t.Errorf("%s should not be valid", r)
		}
	}
}

func TestAllSites(t *testing.T) {
	db, err := database.OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Date(2026, 3, 4, 15, 42, 0, 0, time.UTC)
	s := New(db)
	s.clock = func() time.Time { return now }
	day := func(d string, site string, dim string, views, visitors int) {
		t.Helper()
		if _, err := db.Exec(`INSERT INTO daily_stats (site_id, day, dim, key, pageviews, visitors) VALUES (?, ?, ?, ?, ?, ?)`, site, d, dim, "", views, visitors); err != nil {
			t.Fatal(err)
		}
	}
	// Current window: 2026-02-26 .. 2026-03-05. Only total rows count.
	day("2026-03-03", "site_a", "total", 10, 3)
	day("2026-03-03", "site_b", "total", 5, 2)
	day("2026-03-03", "site_a", "page", 99, 99)
	day("2026-02-18", "site_a", "total", 99, 99) // before both windows
	day("2026-03-05", "site_a", "total", 99, 99) // after the window
	// Previous window: 2026-02-19 .. 2026-02-26.
	day("2026-02-20", "site_a", "total", 4, 1)
	day("2026-02-24", "site_b", "total", 2, 1)

	from, to := AllSitesWindow(now)
	got, err := s.AllSites(context.Background(), []string{"site_a", "site_b"}, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if got.From != "2026-02-26T00:00:00Z" || got.To != "2026-03-05T00:00:00Z" {
		t.Fatalf("window: %+v", got)
	}
	if got.Totals.Pageviews != 15 || got.Totals.Visitors != 5 {
		t.Fatalf("totals: %+v", got.Totals)
	}
	if got.Previous.Pageviews != 6 || got.Previous.Visitors != 2 {
		t.Fatalf("previous: %+v", got.Previous)
	}
	empty, err := s.AllSites(context.Background(), nil, from, to)
	if err != nil || empty.Totals.Pageviews != 0 || empty.Previous.Visitors != 0 {
		t.Fatalf("no sites: %+v %v", empty, err)
	}
}

func TestActivity(t *testing.T) {
	db, err := database.OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Date(2026, 3, 4, 15, 42, 0, 0, time.UTC)
	s := New(db)
	s.clock = func() time.Time { return now }
	hour := func(key string, views, visitors int) {
		t.Helper()
		if _, err := db.Exec(`INSERT INTO hourly_stats (site_id, hour, pageviews, visitors) VALUES (?, ?, ?, ?)`, "site_a", key, views, visitors); err != nil {
			t.Fatal(err)
		}
	}
	from, to := AllSitesWindow(now)
	hour("2026-02-26T00", 2, 1) // Thursday 00 UTC
	hour("2026-03-03T14", 5, 3) // Tuesday 14 UTC
	hour("2026-03-04T14", 8, 6) // Wednesday 14 UTC
	hour("2026-02-25T14", 99, 99) // same weekday, previous window: excluded
	hour("2026-03-05T00", 99, 99) // after the window: excluded

	got, err := s.Activity(context.Background(), "site_a", from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Cells) != 7*24 || len(got.Days) != 7 || got.Days[3] != "Wed" {
		t.Fatalf("grid: %+v", got)
	}
	if c := got.Cells[3*24+14]; c.Weekday != 3 || c.Hour != 14 || c.Visitors != 6 || c.Pageviews != 8 {
		t.Fatalf("Wed 14: %+v", c)
	}
	if c := got.Cells[2*24+14]; c.Visitors != 3 || c.Pageviews != 5 {
		t.Fatalf("Tue 14: %+v", c)
	}
	if c := got.Cells[4*24]; c.Visitors != 1 || c.Pageviews != 2 {
		t.Fatalf("Thu 00: %+v", c)
	}
	if got.TotalVisitors != 10 || got.TotalPageviews != 15 || got.PeakVisitors != 6 || got.PeakWeekday != "Wed" || got.PeakHour != 14 {
		t.Fatalf("totals/peak: %+v", got)
	}
	// One cell per weekday/hour: every other bucket stays zero.
	if c := got.Cells[3*24+15]; c.Visitors != 0 || c.Pageviews != 0 {
		t.Fatalf("empty neighbour: %+v", c)
	}
}

func TestSessionsEntryExit(t *testing.T) {
	db, err := database.OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	base := time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)
	at := func(m int) string { return ids.Format(base.Add(time.Duration(m) * time.Minute)) }
	hit := func(visit string, m int, kind, path, country, browser, device string) {
		t.Helper()
		_, err := db.Exec(`INSERT INTO events (site_id, ts, kind, path, country, browser, device, visitor, visit_id)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			"site_1", at(m), kind, path, country, browser, device, "visitor_1", visit)
		if err != nil {
			t.Fatal(err)
		}
	}
	// Visit a starts before the window: its entry still comes from the first
	// pageview of the visit. Visit b has an event but no pageview.
	hit("visit_a", -10, "pageview", "/early", "GB", "Chrome", "Desktop")
	hit("visit_a", 0, "pageview", "/a", "GB", "Chrome", "Desktop")
	hit("visit_a", 5, "event", "/a", "GB", "Chrome", "Desktop")
	hit("visit_a", 10, "pageview", "/b", "GB", "Chrome", "Desktop")
	hit("visit_b", 20, "event", "/x", "US", "Safari", "Mobile")

	rows, err := New(db).Sessions(context.Background(), "site_1", base.Add(-5*time.Minute), base.Add(time.Hour), 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows: %+v", rows)
	}
	b, a := rows[0], rows[1] // newest first
	if a.VisitID != "visit_a" || a.Entry != "/early" || a.Exit != "/b" || a.Pageviews != 2 || a.Events != 1 || a.Duration != 10*60 {
		t.Fatalf("visit a: %+v", a)
	}
	if a.Country != "GB" || a.Browser != "Chrome" || a.Device != "Desktop" {
		t.Fatalf("visit a attributes: %+v", a)
	}
	if b.VisitID != "visit_b" || b.Entry != "" || b.Exit != "" || b.Pageviews != 0 || b.Events != 1 || b.Duration != 0 {
		t.Fatalf("visit b: %+v", b)
	}
}

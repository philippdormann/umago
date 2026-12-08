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

func TestSessionsEntryExit(t *testing.T) {
	db, err := database.Open(":memory:")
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

	rows, err := New(db).Sessions(context.Background(), "site_1", base.Add(-5*time.Minute), base.Add(time.Hour), 10)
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

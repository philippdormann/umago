package stats

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/events"
)

func TestCompareWindowsWithFixedClock(t *testing.T) {
	fixed := time.Date(2026, 9, 3, 12, 30, 0, 0, time.UTC) // Thursday

	from, to, bucket := Window("7d", fixed)
	if bucket != "hour" || from.Weekday() != to.Weekday() {
		t.Fatalf("7d window: %s %s %s", from, to, bucket)
	}
	prev, ok := CompareWindow(ComparePrev, from, to, nil)
	if !ok || prev.From != from.Add(-7*24*time.Hour) || prev.To != from {
		t.Fatalf("prev: %+v %v", prev, ok)
	}
	week, ok := CompareWindow(CompareWeek, from, to, nil)
	if !ok || week.From != prev.From || week.To != prev.To {
		t.Fatalf("week on 7d should equal prev: %+v %v", week, ok)
	}

	from30, to30, _ := Window("30d", fixed)
	week, ok = CompareWindow(CompareWeek, from30, to30, nil)
	if !ok || week.From.Weekday() != from30.Weekday() || week.To != from30 || !week.From.Add(30*24*time.Hour).Before(from30) {
		t.Fatalf("week on 30d must be a non-overlapping whole number of weeks: %+v", week)
	}

	year, ok := CompareWindow(CompareYear, from30, to30, nil)
	if !ok || year.From != from30.AddDate(-1, 0, 0) || year.To != to30.AddDate(-1, 0, 0) {
		t.Fatalf("year: %+v %v", year, ok)
	}

	custom, ok := CompareWindow(CompareCustom, from, to, map[string]string{
		"compare_from": "2026-08-20", "compare_to": "2026-08-27",
	})
	if !ok || custom.From.Format("2006-01-02") != "2026-08-20" || custom.To.Format("2006-01-02") != "2026-08-28" {
		t.Fatalf("custom dates: %+v %v", custom, ok)
	}
	custom, ok = CompareWindow(CompareCustom, from, to, map[string]string{
		"compare_from": "2026-08-25T10:30:00Z", "compare_to": "2026-08-25T11:00:00Z",
	})
	if !ok || custom.To.Sub(custom.From) != 30*time.Minute {
		t.Fatalf("custom timestamps: %+v %v", custom, ok)
	}
	if _, ok := CompareWindow("nope", from, to, nil); ok {
		t.Fatal("unknown compare mode must fail")
	}
	if _, ok := CompareWindow(CompareCustom, from, to, map[string]string{"compare_from": "nope", "compare_to": "2026-08-27"}); ok {
		t.Fatal("bad custom window must fail")
	}
	if _, ok := CompareWindow(CompareCustom, from, to, map[string]string{"compare_from": "2026-09-01", "compare_to": "2026-08-01"}); ok {
		t.Fatal("reversed custom window must fail")
	}

	minFrom, minTo, minBucket := Window("90m", fixed)
	if minBucket != "minute" || minTo.Sub(minFrom) != 90*time.Minute || !minTo.Equal(minTo.Truncate(time.Minute)) {
		t.Fatalf("90m window: %s %s %s", minFrom, minTo, minBucket)
	}
}

func TestMinuteSeriesAndCompareOverlay(t *testing.T) {
	ctx := context.Background()
	db, err := database.OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	fixed := time.Date(2026, 9, 3, 12, 0, 30, 0, time.UTC)
	siteID := "site_minutes"
	stamp := fixed.Format(time.RFC3339)
	if _, err := db.ExecContext(ctx, `INSERT INTO sites (id, name, domain, created_at, updated_at) VALUES (?,?,?,?,?)`,
		siteID, "Minutes", "minutes.example", stamp, stamp); err != nil {
		t.Fatal(err)
	}
	w := events.NewWriter(db, log)
	for _, hit := range []struct {
		at      time.Time
		visitor string
	}{
		{fixed.Add(-2 * time.Minute), "a"},
		{fixed.Add(-1 * time.Minute), "b"},
		{fixed.Add(-92 * time.Minute), "c"}, // in the previous 90m window
	} {
		w.Enqueue(events.Event{SiteID: siteID, At: hit.at, Kind: "pageview", Path: "/", Visitor: hit.visitor, VisitID: "v"})
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}

	st := New(db)
	sum, err := st.Summary(ctx, siteID, "90m", fixed, 10)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Bucket != "minute" || len(sum.Series) != 90 {
		t.Fatalf("minute series: bucket=%s len=%d", sum.Bucket, len(sum.Series))
	}
	if sum.Totals.Pageviews != 2 || sum.Totals.Visitors != 2 {
		t.Fatalf("minute totals: %+v", sum.Totals)
	}

	from, _ := time.Parse(time.RFC3339, sum.From)
	to, _ := time.Parse(time.RFC3339, sum.To)
	cmp, ok := CompareWindow(ComparePrev, from, to, nil)
	if !ok {
		t.Fatal("prev window")
	}
	if err := st.CompareOverlay(ctx, siteID, &sum, cmp, 10); err != nil {
		t.Fatal(err)
	}
	if len(sum.PreviousSeries) != len(sum.Series) || sum.CompareKind != ComparePrev {
		t.Fatalf("overlay: kind=%s len=%d", sum.CompareKind, len(sum.PreviousSeries))
	}
	var last int
	for _, p := range sum.PreviousSeries {
		last += p.Pageviews
	}
	if last != 1 {
		t.Fatalf("previous overlay views: %d", last)
	}
	for i, p := range sum.PreviousSeries {
		if p.T != sum.Series[i].T {
			t.Fatalf("overlay labels not aligned at %d: %s != %s", i, p.T, sum.Series[i].T)
		}
	}
}

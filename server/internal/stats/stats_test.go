package stats

import (
	"context"
	"testing"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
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

// newCacheTestStore returns a Store over an empty in-memory database whose
// clock the test controls.
func newCacheTestStore(t *testing.T) (*Store, *time.Time) {
	t.Helper()
	db, err := database.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	st := New(db)
	now := time.Date(2026, 9, 3, 12, 30, 0, 0, time.UTC)
	st.clock = func() time.Time { return now }
	return st, &now
}

// setPageviews replaces the total rollup of 2026-09-03, the day both the
// 30d range and the custom window below cover.
func setPageviews(t *testing.T, st *Store, n int) {
	t.Helper()
	if _, err := st.db.Exec(`DELETE FROM daily_stats`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT INTO daily_stats (site_id, day, dim, key, pageviews, visitors) VALUES (?, ?, 'total', '', ?, ?)`, "site-1", "2026-09-03", n, n); err != nil {
		t.Fatal(err)
	}
}

func TestSummaryCache(t *testing.T) {
	ctx := context.Background()
	st, now := newCacheTestStore(t)

	setPageviews(t, st, 3)
	sum, err := st.Summary(ctx, "site-1", "30d", *now, 10)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Totals.Pageviews != 3 {
		t.Fatalf("first summary: %+v", sum.Totals)
	}

	// A rollup written inside the TTL is not visible yet: the Summary is reused.
	setPageviews(t, st, 5)
	if sum, err = st.Summary(ctx, "site-1", "30d", *now, 10); err != nil {
		t.Fatal(err)
	}
	if sum.Totals.Pageviews != 3 {
		t.Fatalf("summary should come from cache, got %+v", sum.Totals)
	}

	// After the TTL the aggregation runs again and sees the new rollup.
	*now = now.Add(SummaryCacheTTL + time.Second)
	if sum, err = st.Summary(ctx, "site-1", "30d", *now, 10); err != nil {
		t.Fatal(err)
	}
	if sum.Totals.Pageviews != 5 {
		t.Fatalf("expired summary should be rebuilt, got %+v", sum.Totals)
	}
}

func TestSummaryCustomCache(t *testing.T) {
	ctx := context.Background()
	st, now := newCacheTestStore(t)
	from := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 9, 4, 0, 0, 0, 0, time.UTC)

	setPageviews(t, st, 9)
	if sum, err := st.SummaryCustom(ctx, "site-1", from, to, "day", 10); err != nil || sum.Totals.Pageviews != 9 {
		t.Fatalf("custom summary: %+v %v", sum.Totals, err)
	}
	setPageviews(t, st, 11)
	if sum, err := st.SummaryCustom(ctx, "site-1", from, to, "day", 10); err != nil || sum.Totals.Pageviews != 9 {
		t.Fatalf("custom summary should come from cache: %+v %v", sum.Totals, err)
	}
	*now = now.Add(SummaryCacheTTL + time.Second)
	if sum, err := st.SummaryCustom(ctx, "site-1", from, to, "day", 10); err != nil || sum.Totals.Pageviews != 11 {
		t.Fatalf("custom summary should be rebuilt: %+v %v", sum.Totals, err)
	}
}

func TestSummaryCacheKeyIncludesTop(t *testing.T) {
	ctx := context.Background()
	st, now := newCacheTestStore(t)
	for i, p := range []string{"/a", "/b", "/c", "/d"} {
		if _, err := st.db.Exec(`INSERT INTO daily_stats (site_id, day, dim, key, pageviews, visitors) VALUES (?, ?, 'page', ?, ?, ?)`, "site-1", "2026-09-03", p, 10-i, 1); err != nil {
			t.Fatal(err)
		}
	}
	full, err := st.Summary(ctx, "site-1", "30d", *now, 10)
	if err != nil || len(full.Breakdowns["page"]) != 4 {
		t.Fatalf("full breakdown: %d %v", len(full.Breakdowns["page"]), err)
	}
	// The MCP overview asks for 3 rows; it must not get the cached 10-row view.
	short, err := st.Summary(ctx, "site-1", "30d", *now, 3)
	if err != nil || len(short.Breakdowns["page"]) != 3 {
		t.Fatalf("short breakdown: %d %v", len(short.Breakdowns["page"]), err)
	}
}

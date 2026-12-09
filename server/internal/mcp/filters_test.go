package mcp

import (
	"context"
	"testing"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/events"
	"github.com/philippdormann/umago/server/internal/sites"
	"github.com/philippdormann/umago/server/internal/stats"
	"io"
	"log/slog"
)

func TestFilterInputs(t *testing.T) {
	ctx := context.Background()
	db, err := database.OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	base := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	site, err := sites.New(db).Create(ctx, sites.Input{Domain: strp("filters.example")})
	if err != nil {
		t.Fatal(err)
	}
	w := events.NewWriter(db, log)
	w.Enqueue(events.Event{SiteID: site.ID, At: base, Kind: "pageview", Path: "/pricing", RefHost: "google.com", Country: "GB", Browser: "Chrome", Visitor: "a", VisitID: "v1"})
	w.Enqueue(events.Event{SiteID: site.ID, At: base, Kind: "pageview", Path: "/blog", RefHost: "", Country: "US", Browser: "Safari", Visitor: "b", VisitID: "v2"})
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	tl := &tools{st: Stores{Sites: sites.New(db), Stats: stats.New(db), Now: func() time.Time { return base },
		RetentionDays: func(context.Context) int { return 30 }}}

	visitors := func(in SiteStatsIn) int {
		t.Helper()
		in.Site, in.Range = site.ID, "24h"
		_, out, err := tl.siteStats(ctx, nil, in)
		if err != nil {
			t.Fatal(err)
		}
		return out.Stats.Totals.Visitors
	}

	// The flat map keeps working exactly as before.
	if got := visitors(SiteStatsIn{Filters: map[string]string{"browser": "Chrome"}}); got != 1 {
		t.Fatalf("flat filters: %d", got)
	}
	// Operator-aware clauses, several values and negation.
	if got := visitors(SiteStatsIn{Conditions: []ConditionIn{{Dim: "ref", Op: "contains", Values: []string{"google"}}}}); got != 1 {
		t.Fatalf("contains: %d", got)
	}
	if got := visitors(SiteStatsIn{Conditions: []ConditionIn{{Dim: "ref", Op: "not_contains", Values: []string{"google"}}}}); got != 1 {
		t.Fatalf("not_contains: %d", got)
	}
	if got := visitors(SiteStatsIn{Conditions: []ConditionIn{{Dim: "country", Op: "is", Values: []string{"GB", "US"}}}}); got != 2 {
		t.Fatalf("multiple values: %d", got)
	}
	if got := visitors(SiteStatsIn{Filters: map[string]string{"country": "US"}, Conditions: []ConditionIn{{Dim: "page", Op: "contains", Values: []string{"blog"}}}}); got != 1 {
		t.Fatalf("mixed flat and advanced: %d", got)
	}
	if _, _, err := tl.siteStats(ctx, nil, SiteStatsIn{Site: site.ID, Conditions: []ConditionIn{{Dim: "ref", Op: "starts with", Values: []string{"x"}}}}); err == nil {
		t.Fatal("unknown operator should error")
	}

	// breakdown takes the same shapes.
	in := BreakdownIn{Site: site.ID, Dim: "country", Range: "24h", Conditions: []ConditionIn{{Dim: "browser", Op: "is_not", Values: []string{"Chrome"}}}}
	_, out, err := tl.breakdown(ctx, nil, in)
	if err != nil || len(out.Rows) != 1 || out.Rows[0].Key != "US" {
		t.Fatalf("breakdown conditions: %+v %v", out, err)
	}
	in.Conditions = nil
	in.Filters = map[string]string{"browser": "Chrome"}
	_, out, err = tl.breakdown(ctx, nil, in)
	if err != nil || len(out.Rows) != 1 || out.Rows[0].Key != "GB" {
		t.Fatalf("breakdown flat: %+v %v", out, err)
	}
}

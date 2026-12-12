package stats

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/ids"
)

func TestConditionQueryGeneration(t *testing.T) {
	from := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 0, 7)

	sql, args := Conditions{{Dim: "ref", Op: OpIs, Values: []string{"google.com"}}}.matching("site_1", from, to)
	if !strings.Contains(sql, "ref_host IN (?)") || strings.Count(sql, "INTERSECT") != 0 {
		t.Fatalf("is query: %s", sql)
	}
	if len(args) != 5 || args[4] != "google.com" {
		t.Fatalf("is args: %v", args)
	}

	sql, args = Conditions{{Dim: "ref", Op: OpContains, Values: []string{"a%b_c\\d"}}}.matching("site_1", from, to)
	if !strings.Contains(sql, `ESCAPE '\'`) || !strings.Contains(sql, "LOWER(ref_host) LIKE ?") {
		t.Fatalf("contains query: %s", sql)
	}
	if len(args) != 5 || args[4] != `%a\%b\_c\\d%` {
		t.Fatalf("LIKE value must treat wildcards literally: %v", args)
	}

	sql, args = Conditions{
		{Dim: "ref", Op: OpIsNot, Values: []string{"google.com"}},
		{Dim: "page", Op: OpNotContains, Values: []string{"admin"}},
	}.matching("site_1", from, to)
	if strings.Count(sql, "NOT IN") != 2 || strings.Count(sql, "INTERSECT") != 1 {
		t.Fatalf("negated clauses should exclude matching visitor-days and intersect: %s", sql)
	}
	if len(args) != 18 {
		t.Fatalf("two negated clauses: %d args %v", len(args), args)
	}

	// Unknown dimensions and operators never reach the SQL string.
	invalid := Conditions{{Dim: "bogus", Op: OpIs, Values: []string{"x"}}, {Dim: "ref", Op: "drop table", Values: []string{"x"}}}
	if sql, args := invalid.matching("site_1", from, to); sql != "" || len(args) != 0 {
		t.Fatalf("invalid conditions must be dropped: %s %v", sql, args)
	}
}

func TestParseConditionsBackwardCompat(t *testing.T) {
	flat := url.Values{}
	flat.Set("ref", "google.com")
	flat.Set("page", "Other")
	c, err := ParseConditions(flat)
	if err != nil {
		t.Fatalf("flat link err: %v", err)
	}
	if len(c) != 1 || c[0].Dim != "ref" || c[0].Op != OpIs || c[0].Values[0] != "google.com" {
		t.Fatalf("flat link: %+v", c)
	}
	encoded := c.Query()
	if encoded.Get("ref") != "google.com" || encoded.Get("f") != "" {
		t.Fatalf("flat encoding: %s", encoded.Encode())
	}
	if got, err := ParseConditions(encoded); err != nil || len(got) != 1 || got[0].Values[0] != "google.com" {
		t.Fatalf("roundtrip: %+v", got)
	}

	adv := Conditions{{Dim: "ref", Op: OpContains, Values: []string{"google", "bing"}}}
	q := adv.Query()
	if q.Get("f") == "" {
		t.Fatal("advanced conditions need the f parameter")
	}
	got, err := ParseConditions(q)
	if err != nil {
		t.Fatalf("advanced parse err: %v", err)
	}
	if len(got) != 1 || got[0].Op != OpContains || len(got[0].Values) != 2 {
		t.Fatalf("advanced roundtrip: %+v", got)
	}
	flatMap := Filters{"ref": "google.com"}
	if len(flatMap.Conditions().Filters()) != 1 || flatMap.Conditions().Filters()["ref"] != "google.com" {
		t.Fatal("flat filters must survive the conditions conversion")
	}
}

func TestSegmentedSummaryOperators(t *testing.T) {
	db, err := database.OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	now := time.Date(2026, 3, 4, 15, 0, 0, 0, time.UTC)
	hit := func(visitor, path, ref, country, browser string) {
		t.Helper()
		_, err := db.Exec(`INSERT INTO events (site_id, ts, kind, path, ref_host, country, browser, visitor, visit_id)
			VALUES (?, ?, 'pageview', ?, ?, ?, ?, ?, ?)`,
			"site_1", ids.Format(now.Add(-time.Hour)), path, ref, country, browser, visitor, visitor)
		if err != nil {
			t.Fatal(err)
		}
	}
	hit("v1", "/pricing", "google.com", "GB", "Chrome")
	hit("v2", "/blog", "", "US", "Safari")
	hit("v3", "/pricing-pro", "news.example.org", "DE", "Chrome")
	hit("v4", "/docs", "google.co.uk", "FR", "Firefox")
	hit("v5", "/sale", "100%off.example", "ES", "Chrome")

	s := New(db)
	count := func(c Conditions) (int, int, Summary) {
		t.Helper()
		sum, err := s.SegmentedSummary(ctx, "site_1", "7d", now, 5, c, 7)
		if err != nil {
			t.Fatal(err)
		}
		return sum.Totals.Visitors, sum.Totals.Pageviews, sum
	}
	check := func(name string, c Conditions, visitors int) {
		t.Helper()
		v, _, _ := count(c)
		if v != visitors {
			t.Errorf("%s: %d visitors, want %d", name, v, visitors)
		}
	}

	check("is", Conditions{{Dim: "ref", Op: OpIs, Values: []string{"google.com"}}}, 1)
	check("is multi", Conditions{{Dim: "ref", Op: OpIs, Values: []string{"google.com", "news.example.org"}}}, 2)
	check("is not", Conditions{{Dim: "ref", Op: OpIsNot, Values: []string{"google.com"}}}, 4)
	check("contains", Conditions{{Dim: "ref", Op: OpContains, Values: []string{"google"}}}, 2)
	check("contains multi", Conditions{{Dim: "ref", Op: OpContains, Values: []string{"example"}}}, 2)
	check("not contains", Conditions{{Dim: "ref", Op: OpNotContains, Values: []string{"google"}}}, 3)
	check("contains literal percent", Conditions{{Dim: "ref", Op: OpContains, Values: []string{"100%"}}}, 1)
	check("contains page", Conditions{{Dim: "page", Op: OpContains, Values: []string{"pricing"}}}, 2)
	check("and", Conditions{
		{Dim: "browser", Op: OpIs, Values: []string{"Chrome"}},
		{Dim: "page", Op: OpContains, Values: []string{"pricing"}},
	}, 2)

	// Flat filters produce byte-identical results to their "is" form, and the
	// summary still carries the flat map for existing clients.
	flat := Filters{"ref": "google.com"}
	fv, fp, sum := count(flat.Conditions())
	sv, sp, _ := count(Conditions{{Dim: "ref", Op: OpIs, Values: []string{"google.com"}}})
	if fv != sv || fp != sp || sum.Filters["ref"] != "google.com" || len(sum.Conditions) != 1 {
		t.Fatalf("flat compatibility: %d/%d vs %d/%d, filters=%v conditions=%+v", fv, fp, sv, sp, sum.Filters, sum.Conditions)
	}
	// Every breakdown is narrowed through the same visitor-day path.
	rows, err := s.SegmentedBreakdown(ctx, "site_1", "country", "7d", now, 10, 0, Conditions{{Dim: "browser", Op: OpIs, Values: []string{"Chrome"}}}, 7)
	if err != nil || len(rows) != 3 {
		t.Fatalf("breakdown: %+v %v", rows, err)
	}

	// Retention signalling survives the operator path.
	sum, err = s.SegmentedSummary(ctx, "site_1", "30d", now, 5, Conditions{{Dim: "ref", Op: OpContains, Values: []string{"google"}}}, 1)
	if err != nil || !sum.Truncated || sum.RetentionDays != 1 {
		t.Fatalf("truncation: truncated=%v days=%d %v", sum.Truncated, sum.RetentionDays, err)
	}
}

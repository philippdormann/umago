package stats

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"
)

// Compare modes accepted by the stats endpoint. "prev" keeps its original
// meaning: the equal window immediately before the current one.
const (
	ComparePrev   = "prev"
	CompareWeek   = "week"
	CompareYear   = "year"
	CompareCustom = "custom"
)

// CompareKinds lists the supported comparison modes.
var CompareKinds = []string{ComparePrev, CompareWeek, CompareYear, CompareCustom}

// Comparison is an explicit window to overlay on the chart.
type Comparison struct {
	Kind     string
	From, To time.Time
}

// CompareWindow resolves a comparison mode into a window. from/to are the
// current window (normally half-open), and q carries compare_from/compare_to
// for mode "custom". It is pure so the range math can be tested with a fixed
// clock. Unknown modes and malformed custom windows are rejected.
func CompareWindow(kind string, from, to time.Time, q map[string]string) (Comparison, bool) {
	if from.IsZero() || to.IsZero() || !to.After(from) {
		return Comparison{}, false
	}
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "", ComparePrev, "true", "1":
		return Comparison{Kind: ComparePrev, From: from.Add(-to.Sub(from)), To: from}, true
	case CompareWeek:
		// Move back a whole number of weeks so the weekdays line up and the
		// comparison never overlaps the current window.
		weeks := math.Ceil(to.Sub(from).Hours() / (7 * 24))
		c := from.Add(-time.Duration(weeks) * 7 * 24 * time.Hour)
		return Comparison{Kind: CompareWeek, From: c, To: from}, true
	case CompareYear:
		c := from.AddDate(-1, 0, 0)
		return Comparison{Kind: CompareYear, From: c, To: to.AddDate(-1, 0, 0)}, true
	case CompareCustom:
		f, okf := parseInstant(q["compare_from"])
		t, okt := parseInstant(q["compare_to"])
		// Date-only ends are inclusive, like range=custom's to parameter.
		if end := parseDay(q["compare_to"]); !end.IsZero() {
			t, okt = end.AddDate(0, 0, 1), true
		}
		if !okf || !okt || !t.After(f) || t.Sub(f) > 2*366*24*time.Hour {
			return Comparison{}, false
		}
		return Comparison{Kind: CompareCustom, From: f, To: t}, true
	}
	return Comparison{}, false
}

// parseInstant accepts both the dashboard's YYYY-MM-DD dates and full RFC
// 3339 timestamps, so custom windows can be narrowed to a minute.
func parseInstant(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	if d := parseDay(s); !d.IsZero() {
		return d, true
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// CompareOverlay fills the previous-series and breakdown fields for compare
// mode. The overlay is aligned to the current series: it always has one point
// per current bucket, even when the comparison window is a different length
// (a week- or year-shifted window, or an explicit custom window).
func (s *Store) CompareOverlay(ctx context.Context, siteID string, sum *Summary, cmp Comparison, top int) error {
	from, err := time.Parse(time.RFC3339, sum.From)
	if err != nil {
		return err
	}
	to, err := time.Parse(time.RFC3339, sum.To)
	if err != nil {
		return err
	}
	sum.CompareKind = cmp.Kind
	sum.CompareFrom = cmp.From.Format(time.RFC3339)
	sum.CompareTo = cmp.To.Format(time.RFC3339)

	n := len(sum.Series)
	span := to.Sub(from)
	overlayFrom := cmp.To.Add(-span)
	if cmp.To.Sub(cmp.From) < span {
		overlayFrom = cmp.From
	}
	series, err := s.series(ctx, siteID, overlayFrom, cmp.To, sum.Bucket)
	if err != nil {
		return err
	}
	if len(series) > n {
		series = series[len(series)-n:]
	}
	out := make([]Point, 0, n)
	for i := 0; i < n; i++ {
		p := Point{T: sum.Series[i].T}
		if i >= n-len(series) {
			p.Pageviews = series[i-(n-len(series))].Pageviews
			p.Visitors = series[i-(n-len(series))].Visitors
		}
		out = append(out, p)
	}
	sum.PreviousSeries = out
	sum.PreviousBreakdowns = map[string][]Row{}
	for _, dim := range Dims {
		rows, err := s.breakdown(ctx, siteID, dim, cmp.From, cmp.To, top, 0)
		if err != nil {
			return err
		}
		sum.PreviousBreakdowns[dim] = rows
	}
	return nil
}

// Compare fills the overlay for the original compare=prev mode.
func (s *Store) Compare(ctx context.Context, siteID string, sum *Summary, now time.Time, top int) error {
	from, err := time.Parse(time.RFC3339, sum.From)
	if err != nil {
		return fmt.Errorf("compare window: %w", err)
	}
	to, err := time.Parse(time.RFC3339, sum.To)
	if err != nil {
		return fmt.Errorf("compare window: %w", err)
	}
	cmp, ok := CompareWindow(ComparePrev, from, to, nil)
	if !ok {
		return fmt.Errorf("compare window: invalid range")
	}
	return s.CompareOverlay(ctx, siteID, sum, cmp, top)
}

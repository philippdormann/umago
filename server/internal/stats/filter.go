package stats

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/philippdormann/umago/server/internal/ids"
	"github.com/philippdormann/umago/server/internal/rollup"
)

const (
	OpIs           = "is"
	OpIsNot        = "is_not"
	OpContains     = "contains"
	OpNotContains  = "not_contains"
	maxCondValues  = 25
	maxCondPerSeg  = 20
	maxValueLength = 500
)

// Filters is the original, flat filter shape: a dimension name to the key
// clicked in its card. An empty key is a real value (direct traffic, unknown
// country), so presence matters, not emptiness. It stays the public shape of
// dashboard links and of the MCP filters map; internally it is just the "is"
// case of a Condition.
type Filters map[string]string

// ParseFilters reads one query parameter per dimension. "Other" is a fold
// the rollup makes, not a value, so it is never a filter.
func ParseFilters(q url.Values) Filters {
	f := Filters{}
	for _, dim := range Dims {
		if !q.Has(dim) {
			continue
		}
		v := q.Get(dim)
		if v == "Other" {
			continue
		}
		f[dim] = v
	}
	return f
}

// Keys lists the active dimensions in a stable order.
func (f Filters) Keys() []string {
	keys := make([]string, 0, len(f))
	for k := range f {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Query encodes the filters as URL parameters.
func (f Filters) Query() url.Values {
	q := url.Values{}
	for _, k := range f.Keys() {
		q.Set(k, f[k])
	}
	return q
}

// Conditions turns the flat map into operator-aware conditions. Every flat
// entry is an "is" with one value.
func (f Filters) Conditions() Conditions {
	out := Conditions{}
	for _, dim := range f.Keys() {
		if f[dim] == "Other" {
			continue
		}
		out = append(out, Condition{Dim: dim, Op: OpIs, Values: []string{f[dim]}})
	}
	return out.normalize()
}

// Condition is one filter clause: a dimension, an operator and one or more
// values. Values of the same clause are alternatives (OR); clauses are
// combined with AND across matched visitors.
type Condition struct {
	Dim    string   `json:"dim"`
	Op     string   `json:"op"`
	Values []string `json:"values"`
}

// Conditions is a reusable segment's filter definition.
type Conditions []Condition

// ParseConditions reads the advanced "f" query parameter (JSON conditions,
// so shareable URLs keep operators and multiple values) and falls back to
// the flat dimension parameters used by the original dashboard links.
func ParseConditions(q url.Values) Conditions {
	if raw := q.Get("f"); raw != "" {
		var c Conditions
		if json.Unmarshal([]byte(raw), &c) == nil {
			if c = c.normalize(); len(c) > 0 {
				return c
			}
		}
	}
	return ParseFilters(q).Conditions()
}

// Query encodes conditions as URL parameters. Flat links stay readable; a
// segment with operators or multiple values travels in one JSON parameter.
func (c Conditions) Query() url.Values {
	q := url.Values{}
	c = c.normalize()
	for _, cond := range c {
		if cond.Op == OpIs && len(cond.Values) == 1 {
			q.Set(cond.Dim, cond.Values[0])
			continue
		}
		b, _ := json.Marshal(c)
		q.Set("f", string(b))
		break
	}
	return q
}

// Filters is the flat projection used by older clients and by the summary's
// filters field: only a single-valued "is" can be represented there.
func (c Conditions) Filters() Filters {
	out := Filters{}
	for _, cond := range c {
		if cond.Op == OpIs && len(cond.Values) == 1 {
			out[cond.Dim] = cond.Values[0]
		}
	}
	return out
}

// NormalizeOp accepts the words used in the UI as well as the stored form.
func NormalizeOp(op string) string {
	op = strings.ToLower(strings.TrimSpace(op))
	op = strings.NewReplacer(" ", "_", "-", "_").Replace(op)
	switch op {
	case "", "is", "equal", "equals", "=":
		return OpIs
	case "is_not", "isnot", "not", "!=":
		return OpIsNot
	case "contains", "include", "includes":
		return OpContains
	case "not_contains", "does_not_contain", "does_not_contains", "not_contain", "exclude", "excludes":
		return OpNotContains
	}
	return ""
}

// ValidOp reports whether op is one of the four supported operators.
func ValidOp(op string) bool { return NormalizeOp(op) != "" }

// Normalize trims, deduplicates and bounds a condition list so it is safe to
// turn into SQL and to store as JSON. Stored segments go through it on write.
func (c Conditions) Normalize() Conditions { return c.normalize() }

// normalize trims, deduplicates and bounds a condition list so it is safe to
// turn into SQL and to store as JSON.
func (c Conditions) normalize() Conditions {
	out := make(Conditions, 0, len(c))
	seen := map[string]bool{}
	for _, cond := range c {
		if len(out) >= maxCondPerSeg {
			break
		}
		dim := strings.ToLower(strings.TrimSpace(cond.Dim))
		if !ValidDim(dim) || seen[dim] {
			continue
		}
		op := NormalizeOp(cond.Op)
		if op == "" {
			continue
		}
		vals := make([]string, 0, len(cond.Values))
		uniq := map[string]bool{}
		for _, v := range cond.Values {
			if v == "Other" || len(v) > maxValueLength || uniq[v] {
				continue
			}
			uniq[v] = true
			vals = append(vals, v)
			if len(vals) >= maxCondValues {
				break
			}
		}
		if len(vals) == 0 {
			continue
		}
		seen[dim] = true
		out = append(out, Condition{Dim: dim, Op: op, Values: vals})
	}
	return out
}

// escapeLike treats %, _ and \ in a value as literal text.
func escapeLike(v string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(v)
}

// positivePredicate builds the SQL matching any of a condition's values.
// Negated operators reuse it inside a NOT EXISTS, so one helper covers them.
func positivePredicate(col, op string, values []string) (string, []any) {
	args := make([]any, 0, len(values))
	if op == OpContains {
		parts := make([]string, 0, len(values))
		for _, v := range values {
			parts = append(parts, fmt.Sprintf(`LOWER(%s) LIKE ? ESCAPE '\'`, col))
			args = append(args, "%"+escapeLike(strings.ToLower(v))+"%")
		}
		return strings.Join(parts, " OR "), args
	}
	marks := make([]string, 0, len(values))
	for _, v := range values {
		marks = append(marks, "?")
		args = append(args, v)
	}
	return col + " IN (" + strings.Join(marks, ", ") + ")", args
}

// matching builds a CTE naming the (day, visitor) pairs that satisfy every
// condition within [from, to). Referrers only appear on a visitor's landing
// view, so filtering rows directly would hide the rest of their visit;
// filtering visitors keeps it.
//
// Positive clauses select visitor-days with a matching row. Negated clauses
// select visitor-days with no matching row at all, which is what "is not"
// and "does not contain" mean for a visitor-scoped view.
func (c Conditions) matching(siteID string, from, to time.Time) (string, []any) {
	norm := c.normalize()
	if len(norm) == 0 {
		return "", nil
	}
	var parts []string
	var args []any
	for _, cond := range norm {
		col := rollup.DimColumn[cond.Dim]
		kind := "pageview"
		if cond.Dim == "event" {
			kind = "event"
		}
		positiveOp := cond.Op
		if cond.Op == OpNotContains {
			positiveOp = OpContains
		}
		pred, predArgs := positivePredicate(col, positiveOp, cond.Values)
		switch cond.Op {
		case OpIs, OpContains:
			parts = append(parts, fmt.Sprintf(`SELECT DISTINCT substr(ts, 1, 10) AS d, visitor AS v FROM events
				WHERE site_id = ? AND ts >= ? AND ts < ? AND kind = ? AND (%s)`, pred))
			args = append(args, siteID, ids.Format(from), ids.Format(to), kind)
		case OpIsNot, OpNotContains:
			// A visitor-day is kept only when none of its rows match. The key
			// is never NULL (all columns are NOT NULL), so NOT IN is safe.
			parts = append(parts, fmt.Sprintf(`SELECT DISTINCT substr(ts, 1, 10) AS d, visitor AS v FROM events
				WHERE site_id = ? AND ts >= ? AND ts < ? AND kind = ?
				AND (substr(ts, 1, 10) || '|' || visitor) NOT IN (
					SELECT substr(ts, 1, 10) || '|' || visitor FROM events
					WHERE site_id = ? AND ts >= ? AND ts < ? AND kind = ? AND (%s))`, pred))
			args = append(args, siteID, ids.Format(from), ids.Format(to), kind, siteID, ids.Format(from), ids.Format(to), kind)
		}
		args = append(args, predArgs...)
	}
	return "WITH matched AS (" + strings.Join(parts, " INTERSECT ") + ")", args
}

// matching keeps the original helper available for callers on the flat map.
func (f Filters) matching(siteID string, from, to time.Time) (string, []any) {
	return f.Conditions().matching(siteID, from, to)
}

// filteredEvents is the page-view rows of matching visitors.
const filteredEvents = ` FROM events e JOIN matched m ON substr(e.ts, 1, 10) = m.d AND e.visitor = m.v
	WHERE e.site_id = ? AND e.ts >= ? AND e.ts < ? AND e.kind = 'pageview'`

// SegmentedSummary is Summary computed from raw events for the visitors
// matching c. It only reaches as far back as raw events are kept, so the
// caller clips from to the retention window and flags the truncation.
func (s *Store) SegmentedSummary(ctx context.Context, siteID, rng string, now time.Time, top int, c Conditions, retentionDays int) (Summary, error) {
	from, to, bucket := Window(rng, now)
	return s.segmentedSummary(ctx, siteID, rng, from, to, bucket, now, top, c, retentionDays)
}

// SegmentedSummaryCustom is SegmentedSummary for an explicit window.
func (s *Store) SegmentedSummaryCustom(ctx context.Context, siteID, rng string, from, to time.Time, bucket string, now time.Time, top int, c Conditions, retentionDays int) (Summary, error) {
	return s.segmentedSummary(ctx, siteID, rng, from, to, bucket, now, top, c, retentionDays)
}

// FilteredSummary is the flat-filter form of SegmentedSummary, kept so
// dashboard links and existing MCP clients keep working unchanged.
func (s *Store) FilteredSummary(ctx context.Context, siteID, rng string, now time.Time, top int, f Filters, retentionDays int) (Summary, error) {
	return s.SegmentedSummary(ctx, siteID, rng, now, top, f.Conditions(), retentionDays)
}

// FilteredSummaryCustom is FilteredSummary for an explicit window.
func (s *Store) FilteredSummaryCustom(ctx context.Context, siteID, rng string, from, to time.Time, bucket string, now time.Time, top int, f Filters, retentionDays int) (Summary, error) {
	return s.SegmentedSummaryCustom(ctx, siteID, rng, from, to, bucket, now, top, f.Conditions(), retentionDays)
}

func (s *Store) segmentedSummary(ctx context.Context, siteID, rng string, from, to time.Time, bucket string, now time.Time, top int, c Conditions, retentionDays int) (Summary, error) {
	c = c.normalize()
	out := Summary{Range: rng, From: from.Format(time.RFC3339), To: to.Format(time.RFC3339), Bucket: bucket, Breakdowns: map[string][]Row{}, Filters: c.Filters(), Conditions: c, RetentionDays: retentionDays}
	floor := now.UTC().AddDate(0, 0, -retentionDays).Truncate(24 * time.Hour)
	if floor.After(from) {
		out.Truncated = true
		from = floor
		out.From = from.Format(time.RFC3339)
	}
	var err error
	if out.Series, err = s.segmentedSeries(ctx, siteID, from, to, bucket, c); err != nil {
		return out, err
	}
	if out.Totals, err = s.segmentedTotals(ctx, siteID, from, to, c); err != nil {
		return out, err
	}
	// The previous window is only comparable when it is fully retained.
	span := to.Sub(from)
	if from.Add(-span).Before(floor) {
		out.PreviousUnavailable = true
	} else if out.Previous, err = s.segmentedTotals(ctx, siteID, from.Add(-span), from, c); err != nil {
		return out, err
	}
	for _, dim := range Dims {
		if out.Breakdowns[dim], err = s.segmentedBreakdown(ctx, siteID, dim, from, to, top, 0, c); err != nil {
			return out, err
		}
	}
	out.Markers = []Marker{}
	return out, nil
}

// SegmentedBreakdown is Breakdown for the visitors matching c.
func (s *Store) SegmentedBreakdown(ctx context.Context, siteID, dim, rng string, now time.Time, limit, offset int, c Conditions, retentionDays int) ([]Row, error) {
	from, to, _ := Window(rng, now)
	if floor := now.UTC().AddDate(0, 0, -retentionDays).Truncate(24 * time.Hour); floor.After(from) {
		from = floor
	}
	return s.SegmentedBreakdownCustom(ctx, siteID, dim, from, to, limit, offset, c)
}

// SegmentedBreakdownCustom is SegmentedBreakdown for an explicit window.
func (s *Store) SegmentedBreakdownCustom(ctx context.Context, siteID, dim string, from, to time.Time, limit, offset int, c Conditions) ([]Row, error) {
	return s.segmentedBreakdown(ctx, siteID, dim, from, to, limit, offset, c)
}

// FilteredBreakdown is the flat-filter form of SegmentedBreakdown.
func (s *Store) FilteredBreakdown(ctx context.Context, siteID, dim, rng string, now time.Time, limit, offset int, f Filters, retentionDays int) ([]Row, error) {
	return s.SegmentedBreakdown(ctx, siteID, dim, rng, now, limit, offset, f.Conditions(), retentionDays)
}

// FilteredBreakdownCustom is FilteredBreakdown for an explicit window.
func (s *Store) FilteredBreakdownCustom(ctx context.Context, siteID, dim string, from, to time.Time, limit, offset int, f Filters) ([]Row, error) {
	return s.SegmentedBreakdownCustom(ctx, siteID, dim, from, to, limit, offset, f.Conditions())
}

func (s *Store) segmentedTotals(ctx context.Context, siteID string, from, to time.Time, c Conditions) (Totals, error) {
	cte, args := c.matching(siteID, from, to)
	args = append(args, siteID, ids.Format(from), ids.Format(to))
	var t Totals
	err := s.db.QueryRowContext(ctx, cte+` SELECT COUNT(*), COUNT(DISTINCT m.d || m.v), COUNT(DISTINCT e.visit_id)`+filteredEvents, args...).Scan(&t.Pageviews, &t.Visitors, &t.Visits)
	return t, err
}

func (s *Store) segmentedSeries(ctx context.Context, siteID string, from, to time.Time, bucket string, c Conditions) ([]Point, error) {
	width := 10
	step, layout := 24*time.Hour, "2006-01-02"
	if bucket == "hour" {
		width, step, layout = 13, time.Hour, "2006-01-02T15"
	}
	cte, args := c.matching(siteID, from, to)
	args = append(args, siteID, ids.Format(from), ids.Format(to))
	rows, err := s.db.QueryContext(ctx, cte+fmt.Sprintf(` SELECT substr(e.ts, 1, %d), COUNT(*), COUNT(DISTINCT e.visitor)`, width)+filteredEvents+
		fmt.Sprintf(` GROUP BY substr(e.ts, 1, %d)`, width), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	got := map[string]Point{}
	for rows.Next() {
		var k string
		var p Point
		if err := rows.Scan(&k, &p.Pageviews, &p.Visitors); err != nil {
			return nil, err
		}
		got[k] = p
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []Point{}
	for t := from; t.Before(to); t = t.Add(step) {
		p := got[t.Format(layout)]
		p.T = t.Format(time.RFC3339)
		out = append(out, p)
	}
	return out, nil
}

func (s *Store) segmentedBreakdown(ctx context.Context, siteID, dim string, from, to time.Time, top, offset int, c Conditions) ([]Row, error) {
	col := rollup.DimColumn[dim]
	cte, args := c.matching(siteID, from, to)
	args = append(args, siteID, ids.Format(from), ids.Format(to))
	query := cte + ` SELECT e.` + col + `, COUNT(*), COUNT(DISTINCT m.d || m.v)` + filteredEvents
	if dim == "event" {
		// Custom events by the matching visitors, counted like the rollup does.
		query = cte + ` SELECT e.name, COUNT(*), COUNT(DISTINCT m.d || m.v) FROM events e JOIN matched m ON substr(e.ts, 1, 10) = m.d AND e.visitor = m.v
			WHERE e.site_id = ? AND e.ts >= ? AND e.ts < ? AND e.kind = 'event'`
	} else if dim == "entry" || dim == "exit" {
		// First/last page per visit, like the rollup's entry/exit dims.
		order := "m2.ts, m2.id"
		if dim == "exit" {
			order = "m2.ts DESC, m2.id DESC"
		}
		query = cte + fmt.Sprintf(` SELECT e.path, COUNT(*), COUNT(DISTINCT m.d || m.v) FROM events e JOIN matched m ON substr(e.ts, 1, 10) = m.d AND e.visitor = m.v
			WHERE e.site_id = ? AND e.ts >= ? AND e.ts < ? AND e.kind = 'pageview'
			AND e.id = (SELECT m2.id FROM events m2 WHERE m2.site_id = e.site_id AND m2.visit_id = e.visit_id AND m2.kind = 'pageview' ORDER BY %s LIMIT 1)`, order)
	}
	if rollup.NonemptyDims[dim] {
		query += ` AND e.` + col + ` != ''`
	}
	query += ` GROUP BY 1 ORDER BY 2 DESC, 1 ASC LIMIT ? OFFSET ?`
	args = append(args, top, offset)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Row{}
	for rows.Next() {
		var r Row
		if err := rows.Scan(&r.Key, &r.Pageviews, &r.Visitors); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Package stats answers dashboard queries from the rollup tables only.
package stats

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/rollup"
	"sort"
	"time"
)

// Ranges the dashboard supports. Short ranges use minute buckets read from
// raw events; the longer ones use hourly or daily rollups.
var Ranges = []string{"90m", "24h", "48h", "7d", "30d", "90d", "180d"}

// DefaultRange is used when a request, or a site, names no range.
const DefaultRange = "7d"

// Point is one bucket of the time series.
type Point struct {
	T         string `json:"t"` // bucket start, RFC 3339 UTC
	Pageviews int    `json:"pageviews"`
	Visitors  int    `json:"visitors"`
}

// Row is one breakdown entry.
type Row struct {
	Key       string `json:"key"`
	Pageviews int    `json:"pageviews"`
	Visitors  int    `json:"visitors"`
}

// Totals for a window.
type Totals struct {
	Pageviews int `json:"pageviews"`
	Visitors  int `json:"visitors"`
	Visits    int `json:"visits,omitempty"`
	Bounces   int `json:"bounces,omitempty"`
	// Duration is total visit time in seconds.
	Duration int `json:"duration,omitempty"`
}

// Marker is a notable referrer in one bucket, drawn as a favicon above the
// chart. Only available while the raw events are still retained.
type Marker struct {
	T        string `json:"t"`
	Ref      string `json:"ref"`
	Visitors int    `json:"visitors"`
}

// Summary is the dashboard payload for one site and range.
type Summary struct {
	Range      string           `json:"range"`
	From       string           `json:"from"`
	To         string           `json:"to"`
	Bucket     string           `json:"bucket"` // minute | hour | day
	Totals     Totals           `json:"totals"`
	Previous   Totals           `json:"previous"` // the equal window before From
	Series     []Point          `json:"series"`
	Markers    []Marker         `json:"markers"`
	Breakdowns map[string][]Row `json:"breakdowns"`
	// Set on filtered views, which come from raw events rather than rollups.
	// Filters is the flat projection for older clients; Conditions carries the
	// full operator-aware definition (saved segments and multi-value filters).
	Filters    Filters    `json:"filters,omitempty"`
	Conditions Conditions `json:"conditions,omitempty"`
	Truncated  bool       `json:"truncated,omitempty"` // range reached past retained raw events
	// PreviousUnavailable means the comparison window fell outside retained
	// raw events, so Previous is not a real zero.
	PreviousUnavailable bool `json:"previous_unavailable,omitempty"`
	RetentionDays       int  `json:"retention_days,omitempty"`
	// Set with a compare mode: the comparison window for overlay mode. The
	// JSON names stay as prev_* for clients written before week/year/custom
	// comparisons existed.
	CompareKind        string           `json:"compare_kind,omitempty"`
	CompareFrom        string           `json:"compare_from,omitempty"`
	CompareTo          string           `json:"compare_to,omitempty"`
	PreviousSeries     []Point          `json:"prev_series,omitempty"`
	PreviousBreakdowns map[string][]Row `json:"prev_breakdowns,omitempty"`
	// Change versus Previous, with uncertainty. Pct is null when the base
	// window is too small to headline.
	VisitorsChange  Change   `json:"visitors_change"`
	PageviewsChange Change   `json:"pageviews_change"`
	Fidelity        Fidelity `json:"fidelity"`
}

// Window returns [from, to) for a range ending now, plus the bucket size.
func Window(rng string, now time.Time) (from, to time.Time, bucket string) {
	now = now.UTC()
	switch rng {
	case "90m":
		to = now.Truncate(time.Minute).Add(time.Minute)
		return to.Add(-90 * time.Minute), to, "minute"
	case "24h":
		to = now.Truncate(time.Hour).Add(time.Hour)
		return to.Add(-24 * time.Hour), to, "hour"
	case "48h":
		to = now.Truncate(time.Hour).Add(time.Hour)
		return to.Add(-48 * time.Hour), to, "hour"
	case "7d":
		to = now.Truncate(24*time.Hour).AddDate(0, 0, 1)
		return to.AddDate(0, 0, -7), to, "hour"
	case "90d":
		to = now.Truncate(24*time.Hour).AddDate(0, 0, 1)
		return to.AddDate(0, 0, -90), to, "day"
	case "180d":
		to = now.Truncate(24*time.Hour).AddDate(0, 0, 1)
		return to.AddDate(0, 0, -180), to, "day"
	default:
		to = now.Truncate(24*time.Hour).AddDate(0, 0, 1)
		return to.AddDate(0, 0, -30), to, "day"
	}
}

// ValidRange reports whether r is supported.
func ValidRange(r string) bool {
	if r == "custom" {
		return true
	}
	for _, x := range Ranges {
		if x == r {
			return true
		}
	}
	return false
}

// ParseCustom reads from/to for range=custom. Dates are YYYY-MM-DD with an
// inclusive to (whole days); RFC 3339 timestamps mark exact instants. Short
// windows get finer buckets, down to minutes.
func ParseCustom(q map[string]string) (from, to time.Time, bucket string, ok bool) {
	f, okf := parseInstant(q["from"])
	t, okt := parseInstant(q["to"])
	if d := parseDay(q["to"]); !d.IsZero() {
		t, okt = d.AddDate(0, 0, 1), true // date-only ends are inclusive
	}
	if !okf || !okt || !t.After(f) || t.Sub(f) > 366*24*time.Hour {
		return time.Time{}, time.Time{}, "", false
	}
	bucket = "day"
	switch span := t.Sub(f); {
	case span <= 3*time.Hour:
		bucket = "minute"
	case span <= 3*24*time.Hour:
		bucket = "hour"
	}
	return f, t, bucket, true
}

func parseDay(s string) time.Time {
	t, err := time.Parse("2006-01-02", strings.TrimSpace(s))
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

// SummaryCacheTTL is how long a built Summary is reused. Rollups are
// refreshed at most every 30s on request, so a short TTL keeps the dashboard
// fresh while collapsing the ~30 aggregation queries behind reloads, range
// switches and concurrent viewers into one run.
const SummaryCacheTTL = 30 * time.Second

// maxCachedSummaries bounds the cache; one Summary is only a few KB.
const maxCachedSummaries = 256

// summaryKey identifies a cached Summary. Site and range are the natural key,
// but the resolved window, bucket and top-N are included too because they all
// change the payload: a site can have a custom default range, and MCP asks for
// fewer breakdown rows than the dashboard.
type summaryKey struct {
	siteID string
	rng    string
	from   string
	to     string
	bucket string
	top    int
	// Segmented (filtered) summaries key on their normalized conditions
	// and the retention window that clipped them; zero/empty for the
	// plain rollup path.
	conditions string
	retention  int
}

type summaryEntry struct {
	sum Summary
	exp time.Time
}

// Store queries rollups.
type Store struct {
	db *database.DB

	mu    sync.Mutex
	cache map[summaryKey]summaryEntry
	clock func() time.Time // time.Now; tests replace it
}

// New returns a Store.
func New(db *database.DB) *Store {
	return &Store{db: db, cache: map[summaryKey]summaryEntry{}, clock: time.Now}
}

func (s *Store) now() time.Time {
	if s.clock == nil {
		return time.Now()
	}
	return s.clock()
}

// cached returns a Summary built less than SummaryCacheTTL ago. The returned
// value shares its slices and maps with the cache, so callers must treat them
// as read-only.
func (s *Store) cached(k summaryKey) (Summary, bool) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.cache[k]
	if !ok {
		return Summary{}, false
	}
	if !now.Before(e.exp) {
		delete(s.cache, k)
		return Summary{}, false
	}
	return e.sum, true
}

// remember caches sum under k, pruning expired entries when the cache is full.
func (s *Store) remember(k summaryKey, sum Summary) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cache == nil {
		s.cache = map[summaryKey]summaryEntry{}
	}
	if len(s.cache) >= maxCachedSummaries {
		for key, e := range s.cache {
			if !now.Before(e.exp) {
				delete(s.cache, key)
			}
		}
	}
	if len(s.cache) >= maxCachedSummaries {
		var drop summaryKey
		var exp time.Time
		first := true
		for key, e := range s.cache {
			if first || e.exp.Before(exp) {
				drop, exp, first = key, e.exp, false
			}
		}
		delete(s.cache, drop)
	}
	s.cache[k] = summaryEntry{sum: sum, exp: now.Add(SummaryCacheTTL)}
}

// Summary builds the dashboard payload.
func (s *Store) Summary(ctx context.Context, siteID, rng string, now time.Time, top int) (Summary, error) {
	from, to, bucket := Window(rng, now)
	return s.summary(ctx, siteID, rng, from, to, bucket, top)
}

// SummaryCustom builds the payload for an explicit window (range=custom).
func (s *Store) SummaryCustom(ctx context.Context, siteID string, from, to time.Time, bucket string, top int) (Summary, error) {
	return s.summary(ctx, siteID, "custom", from, to, bucket, top)
}

func (s *Store) summary(ctx context.Context, siteID, rng string, from, to time.Time, bucket string, top int) (Summary, error) {
	key := summaryKey{
		siteID: siteID, rng: rng,
		from: from.Format(time.RFC3339), to: to.Format(time.RFC3339),
		bucket: bucket, top: top,
	}
	if sum, ok := s.cached(key); ok {
		return sum, nil
	}
	out := Summary{Range: rng, From: from.Format(time.RFC3339), To: to.Format(time.RFC3339), Bucket: bucket, Breakdowns: map[string][]Row{}}

	series, err := s.series(ctx, siteID, from, to, bucket)
	if err != nil {
		return out, err
	}
	out.Series = series
	for _, p := range series {
		out.Totals.Pageviews += p.Pageviews
		out.Totals.Visitors += p.Visitors
	}
	span := to.Sub(from)
	prev, err := s.series(ctx, siteID, from.Add(-span), from, bucket)
	if err != nil {
		return out, err
	}
	for _, p := range prev {
		out.Previous.Pageviews += p.Pageviews
		out.Previous.Visitors += p.Visitors
	}
	if err := s.visitTotals(ctx, siteID, from, to, &out.Totals); err != nil {
		return out, err
	}
	if err := s.visitTotals(ctx, siteID, from.Add(-span), from, &out.Previous); err != nil {
		return out, err
	}
	for _, dim := range Dims {
		rows, err := s.breakdown(ctx, siteID, dim, from, to, top, 0)
		if err != nil {
			return out, err
		}
		out.Breakdowns[dim] = rows
	}
	out.Markers, err = s.markers(ctx, siteID, from, to, bucket)
	if err != nil {
		return out, err
	}
	out.attachChanges("rollup", bucket, true)
	out.Fidelity.FoldedOtherPct = s.foldedOtherPct(ctx, siteID, from, to)
	s.remember(key, out)
	return out, nil
}

// TotalVisitors sums daily-total visitors over [from, to): the same
// number a day-bucketed Summary reports as Totals.Visitors, without
// building the whole summary (series, previous window, 27 breakdowns)
// just for a denominator such as goal conversion rates.
func (s *Store) TotalVisitors(ctx context.Context, siteID string, from, to time.Time) (int, error) {
	var total int
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(visitors),0) FROM daily_stats
		WHERE site_id = ? AND dim = 'total' AND day >= ? AND day < ?`,
		siteID, from.Format("2006-01-02"), to.Format("2006-01-02")).Scan(&total)
	return total, err
}

// visitTotals fills Visits, Bounces and Duration from visit_stats days
// covering [from, to).
func (s *Store) visitTotals(ctx context.Context, siteID string, from, to time.Time, t *Totals) error {
	return s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(visits),0), COALESCE(SUM(bounces),0), COALESCE(SUM(duration),0)
		FROM visit_stats WHERE site_id = ? AND day >= ? AND day <= ?`,
		siteID, from.Format("2006-01-02"), to.Add(-time.Second).Format("2006-01-02")).Scan(&t.Visits, &t.Bounces, &t.Duration)
}

// markers finds, per bucket, the referrer that brought the most visitors,
// keeping only those worth pointing at: at least two visitors, or the whole
// bucket when it is small. Reads raw events, so it only covers the retained
// window; buckets older than that simply have no marker. Capped at eight.
func (s *Store) markers(ctx context.Context, siteID string, from, to time.Time, bucket string) ([]Marker, error) {
	keyLen := 13
	layout := "2006-01-02T15"
	stepD := time.Hour
	switch bucket {
	case "day":
		keyLen, layout, stepD = 10, "2006-01-02", 24*time.Hour
	case "minute":
		keyLen, layout, stepD = 16, "2006-01-02T15:04", time.Minute
	}
	rows, err := s.db.QueryContext(ctx, fmt.Sprintf(`SELECT substr(ts, 1, %d), ref_host, COUNT(DISTINCT visitor) AS v FROM events
		WHERE site_id = ? AND ts >= ? AND ts < ? AND kind = 'pageview' AND ref_host != ''
		GROUP BY substr(ts, 1, %d), ref_host ORDER BY v DESC`, keyLen, keyLen), siteID, from.Format("2006-01-02T15:04:05"), to.Format("2006-01-02T15:04:05"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	var all []Marker
	for rows.Next() {
		var k, ref string
		var v int
		if err := rows.Scan(&k, &ref, &v); err != nil {
			return nil, err
		}
		if seen[k] || v < 2 {
			continue
		}
		t, err := time.Parse(layout, k)
		if err != nil {
			continue
		}
		seen[k] = true
		all = append(all, Marker{T: t.Format(time.RFC3339), Ref: ref, Visitors: v})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Rows arrived strongest first. Drop a marker when a stronger one for the
	// same referrer sits in the neighbouring bucket, so icons never touch.
	out := []Marker{}
	for _, m := range all {
		mt, _ := time.Parse(time.RFC3339, m.T)
		adjacent := false
		for _, k := range out {
			kt, _ := time.Parse(time.RFC3339, k.T)
			if k.Ref == m.Ref && kt.Sub(mt).Abs() <= stepD {
				adjacent = true
				break
			}
		}
		if adjacent {
			continue
		}
		out = append(out, m)
		if len(out) >= 8 {
			break
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].T < out[j].T })
	return out, nil
}

// series returns one point per bucket in [from, to), zero-filled.
func (s *Store) series(ctx context.Context, siteID string, from, to time.Time, bucket string) ([]Point, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if bucket == "minute" {
		// There is no minute rollup: short windows read the retained raw
		// events directly, counting pageviews like the hourly rollup does.
		rows, err = s.db.QueryContext(ctx, `SELECT substr(ts, 1, 16),
			SUM(CASE WHEN kind = 'pageview' THEN 1 ELSE 0 END), COUNT(DISTINCT visitor)
			FROM events WHERE site_id = ? AND ts >= ? AND ts < ? GROUP BY substr(ts, 1, 16)`,
			siteID, from.Format("2006-01-02T15:04:05"), to.Format("2006-01-02T15:04:05"))
	} else if bucket == "hour" {
		rows, err = s.db.QueryContext(ctx, `SELECT hour, pageviews, visitors FROM hourly_stats WHERE site_id = ? AND hour >= ? AND hour < ?`,
			siteID, from.Format("2006-01-02T15"), to.Format("2006-01-02T15"))
	} else {
		rows, err = s.db.QueryContext(ctx, `SELECT day, pageviews, visitors FROM daily_stats WHERE site_id = ? AND dim = 'total' AND day >= ? AND day < ?`,
			siteID, from.Format("2006-01-02"), to.Format("2006-01-02"))
	}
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
	var out []Point
	step, layout := 24*time.Hour, "2006-01-02"
	if bucket == "hour" {
		step, layout = time.Hour, "2006-01-02T15"
	} else if bucket == "minute" {
		step, layout = time.Minute, "2006-01-02T15:04"
	}
	for t := from; t.Before(to); t = t.Add(step) {
		p := got[t.Format(layout)]
		p.T = t.Format(time.RFC3339)
		out = append(out, p)
	}
	return out, nil
}

// breakdown sums a dimension over whole days covering [from, to), best
// first, skipping the first offset rows.
func (s *Store) breakdown(ctx context.Context, siteID, dim string, from, to time.Time, top, offset int) ([]Row, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, SUM(pageviews), SUM(visitors) FROM daily_stats
		WHERE site_id = ? AND dim = ? AND day >= ? AND day <= ? GROUP BY key ORDER BY SUM(pageviews) DESC, key ASC LIMIT ? OFFSET ?`,
		siteID, dim, from.Format("2006-01-02"), to.Add(-time.Second).Format("2006-01-02"), top, offset)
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

// Breakdown returns one page of a dimension over a range, best first.
func (s *Store) Breakdown(ctx context.Context, siteID, dim, rng string, now time.Time, limit, offset int) ([]Row, error) {
	from, to, _ := Window(rng, now)
	return s.BreakdownCustom(ctx, siteID, dim, from, to, limit, offset)
}

// BreakdownCustom is Breakdown for an explicit window.
func (s *Store) BreakdownCustom(ctx context.Context, siteID, dim string, from, to time.Time, limit, offset int) ([]Row, error) {
	return s.breakdown(ctx, siteID, dim, from, to, limit, offset)
}

// Dims are the breakdown dimensions the dashboard can ask for: the full
// rollup set, so API, filters and MCP stay in sync with what is stored.
var Dims = rollup.Dims

// ValidDim reports whether dim is a stored breakdown dimension.
func ValidDim(dim string) bool {
	for _, d := range Dims {
		if d == dim {
			return true
		}
	}
	return false
}

// SiteCard is the per-site summary on the index page.
type SiteCard struct {
	Visitors  int     `json:"visitors"`  // last 7 days
	Previous  int     `json:"previous"`  // the 7 days before
	Pageviews int     `json:"pageviews"` // last 7 days
	Visits    int     `json:"visits"`    // last 7 days
	Spark     []Point `json:"spark"`     // daily, last 14 days
}

// Card returns the index-page numbers for a site.
func (s *Store) Card(ctx context.Context, siteID string, now time.Time) (SiteCard, error) {
	to := now.UTC().Truncate(24*time.Hour).AddDate(0, 0, 1)
	pts, err := s.series(ctx, siteID, to.AddDate(0, 0, -14), to, "day")
	if err != nil {
		return SiteCard{}, err
	}
	var c SiteCard
	c.Spark = pts
	for i, p := range pts {
		if i < 7 {
			c.Previous += p.Visitors
		} else {
			c.Visitors += p.Visitors
			c.Pageviews += p.Pageviews
		}
	}
	_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(visits),0) FROM visit_stats WHERE site_id = ? AND day >= ?`,
		siteID, to.AddDate(0, 0, -7).Format("2006-01-02")).Scan(&c.Visits)
	return c, nil
}

// AllSites is the index rollup: visitors and page views summed across every
// visible site for a window and the equal window before it. Counts come from
// daily total rollups, so no raw event is ever read.
type AllSites struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Totals   Totals `json:"totals"`
	Previous Totals `json:"previous"` // the equal window before From
}

// allSitesBatch bounds the number of site ids in one query, well under
// SQLite's parameter limit; larger installations are summed in batches.
const allSitesBatch = 400

// AllSitesWindow returns the seven whole UTC days used by the index rollup.
func AllSitesWindow(now time.Time) (from, to time.Time) {
	from, to, _ = Window("7d", now)
	return from, to
}

// AllSites sums the daily total rollups of siteIDs over [from, to) and the
// preceding window of the same length. Visitors are daily uniques, so a
// visitor active on several sites counts once per site and day.
func (s *Store) AllSites(ctx context.Context, siteIDs []string, from, to time.Time) (AllSites, error) {
	out := AllSites{From: from.Format(time.RFC3339), To: to.Format(time.RFC3339)}
	if len(siteIDs) == 0 {
		return out, nil
	}
	span := to.Sub(from)
	for _, w := range []struct {
		from, to time.Time
		into     *Totals
	}{
		{from, to, &out.Totals},
		{from.Add(-span), from, &out.Previous},
	} {
		for start := 0; start < len(siteIDs); start += allSitesBatch {
			end := min(start+allSitesBatch, len(siteIDs))
			args := make([]any, 0, end-start+2)
			for _, id := range siteIDs[start:end] {
				args = append(args, id)
			}
			args = append(args, w.from.Format("2006-01-02"), w.to.Format("2006-01-02"))
			q := `SELECT COALESCE(SUM(pageviews),0), COALESCE(SUM(visitors),0) FROM daily_stats
				WHERE dim = 'total' AND site_id IN (` + strings.TrimSuffix(strings.Repeat("?,", end-start), ",") + `)
				AND day >= ? AND day < ?`
			var pageviews, visitors int
			if err := s.db.QueryRowContext(ctx, q, args...).Scan(&pageviews, &visitors); err != nil {
				return AllSites{}, err
			}
			w.into.Pageviews += pageviews
			w.into.Visitors += visitors
		}
	}
	return out, nil
}

// ActivityCell is one weekday/hour bucket of the activity heatmap. Hour is
// the UTC hour; visitors are distinct within that hour, per hourly rollup.
type ActivityCell struct {
	Weekday   int `json:"weekday"` // 0 = Sunday, 6 = Saturday
	Hour      int `json:"hour"`    // 0-23 UTC
	Visitors  int `json:"visitors"`
	Pageviews int `json:"pageviews"`
}

// Activity is a weekday x hour grid built from hourly_stats. Cells are
// weekday-major: index weekday*24 + hour.
type Activity struct {
	Range          string         `json:"range"`
	From           string         `json:"from"`
	To             string         `json:"to"`
	Days           []string       `json:"days"`  // Sunday..Saturday
	Cells          []ActivityCell `json:"cells"` // 7*24, weekday-major
	TotalVisitors  int            `json:"total_visitors"`
	TotalPageviews int            `json:"total_pageviews"`
	PeakVisitors   int            `json:"peak_visitors"`
	PeakWeekday    string         `json:"peak_weekday,omitempty"`
	PeakHour       int            `json:"peak_hour"`
}

var activityDays = []string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}

// Activity builds the weekday x hour heatmap for [from, to). It reads at most
// one row per hour in the window from the hourly rollups, never raw events.
func (s *Store) Activity(ctx context.Context, siteID string, from, to time.Time) (Activity, error) {
	out := Activity{
		Range: fmt.Sprintf("%dd", int(to.Sub(from)/(24*time.Hour))),
		From:  from.Format(time.RFC3339), To: to.Format(time.RFC3339),
		Days:  activityDays,
		Cells: make([]ActivityCell, 7*24),
	}
	for i := range out.Cells {
		out.Cells[i].Weekday, out.Cells[i].Hour = i/24, i%24
	}
	rows, err := s.db.QueryContext(ctx, `SELECT hour, pageviews, visitors FROM hourly_stats
		WHERE site_id = ? AND hour >= ? AND hour < ?`,
		siteID, from.Format("2006-01-02T15"), to.Format("2006-01-02T15"))
	if err != nil {
		return Activity{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var pageviews, visitors int
		if err := rows.Scan(&key, &pageviews, &visitors); err != nil {
			return Activity{}, err
		}
		t, err := time.Parse("2006-01-02T15", key)
		if err != nil || t.Before(from) || !t.Before(to) {
			continue // malformed or out-of-window bucket
		}
		c := &out.Cells[int(t.Weekday())*24+t.Hour()]
		c.Visitors += visitors
		c.Pageviews += pageviews
		out.TotalVisitors += visitors
		out.TotalPageviews += pageviews
	}
	if err := rows.Err(); err != nil {
		return Activity{}, err
	}
	for _, c := range out.Cells {
		if c.Visitors > out.PeakVisitors {
			out.PeakVisitors, out.PeakWeekday, out.PeakHour = c.Visitors, activityDays[c.Weekday], c.Hour
		}
	}
	return out, nil
}

// Live is the realtime picture: distinct visitors in the last five minutes,
// by country, plus the most recent hits so the UI can animate arrivals.
type Live struct {
	Total     int       `json:"total"`
	Countries []Row     `json:"countries"`
	Recent    []LiveHit `json:"recent"`
	// Pages holds the top pages right now (last five minutes), most
	// pageviews first, so the Pages card can show live visits/visitors.
	Pages []Row `json:"pages"`
	// Minutes holds distinct visitors per minute for the last 30 minutes,
	// oldest first, and Total30 the distinct visitors across them.
	Minutes []int `json:"minutes"`
	Total30 int   `json:"total_30m"`
}

// LiveHit is one recent page view.
type LiveHit struct {
	At      string `json:"at"`
	Country string `json:"country"`
	Path    string `json:"path"`
}

// LiveSnapshot reads the last five minutes of raw events for a site.
func (s *Store) LiveSnapshot(ctx context.Context, siteID string, now time.Time) (Live, error) {
	since := now.UTC().Add(-5 * time.Minute).Format("2006-01-02T15:04:05")
	out := Live{Countries: []Row{}, Recent: []LiveHit{}}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT visitor) FROM events WHERE site_id = ? AND ts >= ?`, siteID, since).Scan(&out.Total); err != nil {
		return out, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT country, COUNT(DISTINCT visitor), COUNT(*) FROM events WHERE site_id = ? AND ts >= ? GROUP BY country ORDER BY COUNT(DISTINCT visitor) DESC`, siteID, since)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var r Row
		if err := rows.Scan(&r.Key, &r.Visitors, &r.Pageviews); err != nil {
			rows.Close()
			return out, err
		}
		out.Countries = append(out.Countries, r)
	}
	rows.Close()
	rows, err = s.db.QueryContext(ctx, `SELECT ts, country, path FROM events WHERE site_id = ? AND ts >= ? AND kind = 'pageview' ORDER BY ts DESC LIMIT 20`, siteID, since)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var h LiveHit
		if err := rows.Scan(&h.At, &h.Country, &h.Path); err != nil {
			rows.Close()
			return out, err
		}
		out.Recent = append(out.Recent, h)
	}
	rows.Close()

	// Top pages right now: pageviews and distinct visitors per path over
	// the same five minutes, most pageviews first.
	out.Pages = []Row{}
	rows, err = s.db.QueryContext(ctx, `SELECT path, COUNT(*), COUNT(DISTINCT visitor) FROM events WHERE site_id = ? AND ts >= ? AND kind = 'pageview' GROUP BY path ORDER BY COUNT(*) DESC, path ASC LIMIT 10`, siteID, since)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var r Row
		if err := rows.Scan(&r.Key, &r.Pageviews, &r.Visitors); err != nil {
			rows.Close()
			return out, err
		}
		out.Pages = append(out.Pages, r)
	}
	rows.Close()

	// Per-minute visitors for the last 30 minutes.
	start := now.UTC().Truncate(time.Minute).Add(-29 * time.Minute)
	out.Minutes = make([]int, 30)
	rows, err = s.db.QueryContext(ctx, `SELECT substr(ts, 1, 16), COUNT(DISTINCT visitor) FROM events WHERE site_id = ? AND ts >= ? GROUP BY substr(ts, 1, 16)`, siteID, start.Format("2006-01-02T15:04:05"))
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			rows.Close()
			return out, err
		}
		if t, err := time.Parse("2006-01-02T15:04", k); err == nil {
			if i := int(t.Sub(start) / time.Minute); i >= 0 && i < 30 {
				out.Minutes[i] = n
			}
		}
	}
	rows.Close()
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT visitor) FROM events WHERE site_id = ? AND ts >= ?`, siteID, start.Format("2006-01-02T15:04:05")).Scan(&out.Total30); err != nil {
		return out, err
	}
	return out, nil
}

// LiveVisitors counts distinct visitors seen in the last five minutes from raw events.
func (s *Store) LiveVisitors(ctx context.Context, siteID string, now time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT visitor) FROM events WHERE site_id = ? AND ts >= ?`, siteID, now.UTC().Add(-5*time.Minute).Format("2006-01-02T15:04:05")).Scan(&n)
	return n, err
}

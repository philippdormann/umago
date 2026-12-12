// Package people is the identified-user explorer: profiles and weekly
// cohort retention for visitors who explicitly called umago.identify().
// Everything here is built on the forever daily_users rollup, so profiles
// and cohorts reach back past raw-event retention; recent activity reads
// raw events and is bounded by retention, which the responses say.
//
// Anonymous visitors are never reconstructed across days: the daily salt
// makes that impossible by design, and this package does not try.
package people

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/stats"
)

// ErrNotFound is returned when no identified user matches.
var ErrNotFound = errors.New("identified user not found")

// RetentionWeeks is how many weekly offsets each cohort reports.
const RetentionWeeks = 12

// maxCohortRows caps the daily_users rows folded into one cohort report.
const maxCohortRows = 500000

// Sort orders for List.
const (
	SortRecent  = "recent"  // last seen first
	SortActive  = "active"  // most events first
	SortNewest  = "newest"  // first seen first
	SortLongest = "longest" // most active days first
)

// PersonRow is one identified user in a list view.
type PersonRow struct {
	DistinctID string `json:"distinct_id"`
	FirstSeen  string `json:"first_seen"` // YYYY-MM-DD (UTC day)
	LastSeen   string `json:"last_seen"`
	ActiveDays int    `json:"active_days"`
	Pageviews  int    `json:"pageviews"`
	Events     int    `json:"events"`
	Visits     int    `json:"visits"`
}

// PropKV is one flattened event property on a recent-activity row.
type PropKV struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// RecentEvent is one raw event of the user, newest first.
type RecentEvent struct {
	TS      string   `json:"ts"`
	Kind    string   `json:"kind"` // pageview | event
	Name    string   `json:"name,omitempty"`
	Path    string   `json:"path,omitempty"`
	Country string   `json:"country,omitempty"`
	Browser string   `json:"browser,omitempty"`
	Props   []PropKV `json:"props,omitempty"`
}

// GoalHit is how often this user converted a goal within raw retention.
type GoalHit struct {
	GoalID      string `json:"goal_id"`
	GoalName    string `json:"goal_name"`
	Conversions int    `json:"conversions"`
}

// Profile is the full identified-user view for one site.
type Profile struct {
	PersonRow
	// RecentEvents comes from raw events, so it only reaches back as far
	// as retention; totals above come from the forever rollups.
	RecentEvents []RecentEvent `json:"recent_events"`
	GoalHits     []GoalHit     `json:"goal_hits"`
}

// Store reads daily_users and raw events for identified users.
type Store struct{ db *database.DB }

// New returns a Store.
func New(db *database.DB) *Store { return &Store{db: db} }

// List returns one page of identified users for a site, ordered by sort
// (recent | active | newest | longest; anything else is recent). query, when
// set, keeps users whose distinct_id contains it.
func (s *Store) List(ctx context.Context, siteID, query, sort string, limit, offset int) ([]PersonRow, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	order := "last_seen DESC, distinct_id ASC"
	switch sort {
	case SortActive:
		order = "events DESC, pageviews DESC, distinct_id ASC"
	case SortNewest:
		order = "first_seen DESC, distinct_id ASC"
	case SortLongest:
		order = "active_days DESC, events DESC, distinct_id ASC"
	}
	q := `SELECT distinct_id, MIN(day) AS first_seen, MAX(day) AS last_seen, COUNT(*) AS active_days,
		SUM(pageviews), SUM(events), SUM(visits)
		FROM daily_users WHERE site_id = ?`
	args := []any{siteID}
	if query != "" {
		// LOWER() on both sides: bare LIKE is case-insensitive on
		// SQLite but case-sensitive on Postgres.
		q += ` AND LOWER(distinct_id) LIKE ? ESCAPE '\'`
		args = append(args, "%"+escapeLike(strings.ToLower(query))+"%")
	}
	q += ` GROUP BY distinct_id ORDER BY ` + order + ` LIMIT ? OFFSET ?`
	args = append(args, limit, offset)

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PersonRow{}
	for rows.Next() {
		var p PersonRow
		if err := rows.Scan(&p.DistinctID, &p.FirstSeen, &p.LastSeen, &p.ActiveDays, &p.Pageviews, &p.Events, &p.Visits); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// Profile returns one identified user's rollup totals plus recent raw
// activity and per-goal conversions within retention.
func (s *Store) Profile(ctx context.Context, siteID, distinctID string) (Profile, error) {
	var p Profile
	p.DistinctID = distinctID
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MIN(day),''), COALESCE(MAX(day),''), COUNT(*),
		COALESCE(SUM(pageviews),0), COALESCE(SUM(events),0), COALESCE(SUM(visits),0)
		FROM daily_users WHERE site_id = ? AND distinct_id = ?`, siteID, distinctID).
		Scan(&p.FirstSeen, &p.LastSeen, &p.ActiveDays, &p.Pageviews, &p.Events, &p.Visits)
	if errors.Is(err, sql.ErrNoRows) {
		return Profile{}, ErrNotFound
	}
	if err != nil {
		return Profile{}, err
	}
	if p.ActiveDays == 0 {
		return Profile{}, ErrNotFound
	}
	// Recent raw activity, newest first, with event properties attached.
	rows, err := s.db.QueryContext(ctx, `SELECT id, ts, kind, name, path, country, browser FROM events
		WHERE site_id = ? AND distinct_id = ? ORDER BY ts DESC, id DESC LIMIT 50`, siteID, distinctID)
	if err != nil {
		return Profile{}, err
	}
	var ids []int64
	for rows.Next() {
		var e RecentEvent
		var id int64
		if err := rows.Scan(&id, &e.TS, &e.Kind, &e.Name, &e.Path, &e.Country, &e.Browser); err != nil {
			rows.Close()
			return Profile{}, err
		}
		ids = append(ids, id)
		p.RecentEvents = append(p.RecentEvents, e)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return Profile{}, err
	}
	rows.Close()
	if len(ids) > 0 {
		props, err := s.propsFor(ctx, ids)
		if err != nil {
			return Profile{}, err
		}
		for i := range p.RecentEvents {
			p.RecentEvents[i].Props = props[ids[i]]
		}
	}
	if p.RecentEvents == nil {
		p.RecentEvents = []RecentEvent{}
	}
	// Goal conversions by this user within raw retention.
	grows, err := s.db.QueryContext(ctx, `SELECT id, name, type, event_name, path FROM goals
		WHERE site_id = ? AND enabled != 0 ORDER BY position, created_at`, siteID)
	if err != nil {
		return Profile{}, err
	}
	defer grows.Close()
	type goalDef struct{ id, name, typ, eventName, path string }
	var defs []goalDef
	for grows.Next() {
		var g goalDef
		if err := grows.Scan(&g.id, &g.name, &g.typ, &g.eventName, &g.path); err != nil {
			return Profile{}, err
		}
		defs = append(defs, g)
	}
	if err := grows.Err(); err != nil {
		return Profile{}, err
	}
	p.GoalHits = []GoalHit{}
	for _, g := range defs {
		cond, val := "kind = 'event' AND name = ?", g.eventName
		if g.typ == "page" {
			cond, val = "kind = 'pageview' AND path = ?", g.path
		} else if g.typ != "event" {
			continue
		}
		var n int
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM events WHERE site_id = ? AND distinct_id = ? AND (`+cond+`)`,
			siteID, distinctID, val).Scan(&n); err != nil {
			return Profile{}, err
		}
		if n > 0 {
			p.GoalHits = append(p.GoalHits, GoalHit{GoalID: g.id, GoalName: g.name, Conversions: n})
		}
	}
	return p, nil
}

func (s *Store) propsFor(ctx context.Context, ids []int64) (map[int64][]PropKV, error) {
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT event_id, key, sval FROM event_data WHERE event_id IN (`+placeholders+`) ORDER BY key`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]PropKV{}
	for rows.Next() {
		var eid int64
		var kv PropKV
		if err := rows.Scan(&eid, &kv.Key, &kv.Value); err != nil {
			return nil, err
		}
		out[eid] = append(out[eid], kv)
	}
	return out, rows.Err()
}

// RetentionPoint is one weekly offset of a cohort.
type RetentionPoint struct {
	WeekOffset  int     `json:"week_offset"`
	ActiveUsers int     `json:"active_users"`
	Rate        float64 `json:"rate"`       // share of the cohort active that week
	Observable  bool    `json:"observable"` // the week has fully elapsed
}

// Cohort is one weekly first-seen cohort of identified users.
type Cohort struct {
	Week             string           `json:"week"` // Monday, YYYY-MM-DD
	Users            int              `json:"users"`
	Reliable         bool             `json:"reliable"` // Users >= stats.MinBase
	ActiveDaysAvg    float64          `json:"active_days_avg"`
	PageviewsPerUser float64          `json:"pageviews_per_user"`
	EventsPerUser    float64          `json:"events_per_user"`
	Retention        []RetentionPoint `json:"retention"`
}

// CohortReport is the full retention picture for a site.
type CohortReport struct {
	Cohorts []Cohort `json:"cohorts"` // newest week first
	// IdentifiedUsers counts distinct identified users in the rollups.
	IdentifiedUsers int `json:"identified_users"`
	// IdentifiedPageviewsShare is the share of all rollup pageviews in the
	// same day span that came from identified users (0 when unknown).
	IdentifiedPageviewsShare float64 `json:"identified_pageviews_share"`
	Truncated                bool    `json:"truncated,omitempty"`
}

// Cohorts folds daily_users into weekly first-seen cohorts. A user belongs
// to the week of their first rollup day; retention at offset k is the share
// active in cohort week + k. Anonymous visitors never appear here.
func (s *Store) Cohorts(ctx context.Context, siteID string, now time.Time) (CohortReport, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT distinct_id, day, pageviews, events FROM daily_users
		WHERE site_id = ? ORDER BY distinct_id, day LIMIT ?`, siteID, maxCohortRows+1)
	if err != nil {
		return CohortReport{}, err
	}
	defer rows.Close()
	type userAgg struct {
		cohortMonday time.Time
		days         int
		pageviews    int
		events       int
		weeks        map[int]bool // week offsets with activity, from cohort Monday
	}
	users := map[string]*userAgg{}
	var order []string
	n := 0
	for rows.Next() {
		var id, day string
		var pv, ev int
		if err := rows.Scan(&id, &day, &pv, &ev); err != nil {
			return CohortReport{}, err
		}
		n++
		if n > maxCohortRows {
			break
		}
		d, err := time.Parse("2006-01-02", day)
		if err != nil {
			continue
		}
		u := users[id]
		if u == nil {
			// Rows arrive day-ascending per user, so the first row fixes
			// the cohort Monday.
			u = &userAgg{cohortMonday: mondayOf(d), weeks: map[int]bool{}}
			users[id] = u
			order = append(order, id)
		}
		u.days++
		u.pageviews += pv
		u.events += ev
		u.weeks[int(mondayOf(d).Sub(u.cohortMonday)/(7*24*time.Hour))] = true
	}
	if err := rows.Err(); err != nil {
		return CohortReport{}, err
	}
	rep := CohortReport{Cohorts: []Cohort{}, Truncated: n > maxCohortRows, IdentifiedUsers: len(users)}
	if len(users) == 0 {
		return rep, nil
	}
	currentMonday := mondayOf(now.UTC())
	byCohort := map[string]*Cohort{}
	// Retention numerators per cohort week + offset.
	activeAt := map[string][]int{}
	for _, id := range order {
		u := users[id]
		cw := u.cohortMonday
		key := cw.Format("2006-01-02")
		c := byCohort[key]
		if c == nil {
			c = &Cohort{Week: key, Retention: make([]RetentionPoint, RetentionWeeks)}
			for k := range c.Retention {
				c.Retention[k].WeekOffset = k
				// Observable once that week has fully elapsed.
				c.Retention[k].Observable = !cw.AddDate(0, 0, 7*(k+1)).After(currentMonday)
			}
			byCohort[key] = c
			activeAt[key] = make([]int, RetentionWeeks)
		}
		c.Users++
		c.ActiveDaysAvg += float64(u.days)
		c.PageviewsPerUser += float64(u.pageviews)
		c.EventsPerUser += float64(u.events)
		for k := range u.weeks {
			if k >= 0 && k < RetentionWeeks {
				activeAt[key][k]++
			}
		}
	}
	keys := make([]string, 0, len(byCohort))
	for k := range byCohort {
		keys = append(keys, k)
	}
	// Newest cohort first, string order works for YYYY-MM-DD.
	for i := 0; i < len(keys); i++ {
		for j := i + 1; j < len(keys); j++ {
			if keys[j] > keys[i] {
				keys[i], keys[j] = keys[j], keys[i]
			}
		}
	}
	var totalPV, identifiedPV int
	for _, key := range keys {
		c := byCohort[key]
		c.Reliable = c.Users >= stats.MinBase
		if c.Users > 0 {
			c.ActiveDaysAvg = round2(c.ActiveDaysAvg / float64(c.Users))
			c.PageviewsPerUser = round2(c.PageviewsPerUser / float64(c.Users))
			c.EventsPerUser = round2(c.EventsPerUser / float64(c.Users))
			for k := range c.Retention {
				c.Retention[k].ActiveUsers = activeAt[key][k]
				c.Retention[k].Rate = round2(float64(activeAt[key][k]) / float64(c.Users))
			}
		}
		rep.Cohorts = append(rep.Cohorts, *c)
	}
	// Identified share of pageviews over the rollup span.
	var minDay, maxDay string
	_ = s.db.QueryRowContext(ctx, `SELECT MIN(day), MAX(day) FROM daily_users WHERE site_id = ?`, siteID).Scan(&minDay, &maxDay)
	if minDay != "" {
		_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(pageviews),0) FROM daily_users WHERE site_id = ?`, siteID).Scan(&identifiedPV)
		_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(pageviews),0) FROM daily_stats
			WHERE site_id = ? AND dim = 'total' AND day >= ? AND day <= ?`, siteID, minDay, maxDay).Scan(&totalPV)
		if totalPV > 0 {
			rep.IdentifiedPageviewsShare = round2(float64(identifiedPV) / float64(totalPV))
		}
	}
	return rep, nil
}

// mondayOf returns the Monday of the week containing d (UTC).
func mondayOf(d time.Time) time.Time {
	d = d.UTC().Truncate(24 * time.Hour)
	// Weekday: Sunday=0..Saturday=6. Offset back to Monday:
	off := (int(d.Weekday()) + 6) % 7
	return d.AddDate(0, 0, -off)
}

func round2(v float64) float64 {
	return float64(int(v*100+0.5)) / 100
}

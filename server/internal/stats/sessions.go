package stats

import (
	"context"
	"time"

	"github.com/philippdormann/umago/server/internal/ids"
)

// VisitRow is one visit for the sessions view.
type VisitRow struct {
	VisitID   string `json:"visit_id"`
	Started   string `json:"started"`
	Duration  int    `json:"duration_secs"`
	Pageviews int    `json:"pageviews"`
	Events    int    `json:"events"`
	Entry     string `json:"entry"`
	Exit      string `json:"exit"`
	Country   string `json:"country"`
	Browser   string `json:"browser"`
	Device    string `json:"device"`
}

// Sessions lists one page of recent visits in [from, to), newest first,
// skipping the first offset visits. Reads raw events, so it only reaches as
// far back as retention.
func (s *Store) Sessions(ctx context.Context, siteID string, from, to time.Time, limit, offset int) ([]VisitRow, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	// One query for the whole page: aggregate each visit in the window, rank
	// its pageviews to find the entry (first) and exit (last) hit, and join
	// both back. The per-visit lookups this replaces ran twice per row.
	rows, err := s.db.QueryContext(ctx, `WITH visits AS (
			SELECT visit_id, MIN(ts) AS started, MAX(ts) AS ended,
				SUM(CASE WHEN kind = 'pageview' THEN 1 ELSE 0 END) AS pageviews,
				SUM(CASE WHEN kind = 'event' THEN 1 ELSE 0 END) AS events
			FROM events WHERE site_id = ? AND ts >= ? AND ts < ? AND visit_id != ''
			GROUP BY visit_id ORDER BY MAX(ts) DESC LIMIT ? OFFSET ?
		), ranked AS (
			SELECT e.visit_id, e.path, e.country, e.browser, e.device,
				ROW_NUMBER() OVER (PARTITION BY e.visit_id ORDER BY e.ts, e.id) AS entry_rank,
				ROW_NUMBER() OVER (PARTITION BY e.visit_id ORDER BY e.ts DESC, e.id DESC) AS exit_rank
			FROM events e JOIN visits v ON v.visit_id = e.visit_id
			WHERE e.site_id = ? AND e.kind = 'pageview'
		)
		SELECT v.visit_id, v.started, v.ended, v.pageviews, v.events,
			COALESCE(en.path, ''), COALESCE(en.country, ''), COALESCE(en.browser, ''), COALESCE(en.device, ''), COALESCE(ex.path, '')
		FROM visits v
		LEFT JOIN ranked en ON en.visit_id = v.visit_id AND en.entry_rank = 1
		LEFT JOIN ranked ex ON ex.visit_id = v.visit_id AND ex.exit_rank = 1`,
		siteID, from.Format("2006-01-02T15:04:05"), to.Format("2006-01-02T15:04:05"), limit, offset, siteID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VisitRow{}
	for rows.Next() {
		var r VisitRow
		var started, ended string
		if err := rows.Scan(&r.VisitID, &started, &ended, &r.Pageviews, &r.Events,
			&r.Entry, &r.Country, &r.Browser, &r.Device, &r.Exit); err != nil {
			return nil, err
		}
		r.Started = started
		if t0, e0 := ids.Parse(started); e0 == nil {
			if t1, e1 := ids.Parse(ended); e1 == nil {
				if d := int(t1.Sub(t0).Seconds()); d > 0 {
					r.Duration = d
				}
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

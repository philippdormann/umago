package stats

import (
	"context"
	"time"
)

// KeyCount is one property key of a custom event.
type KeyCount struct {
	Key    string `json:"key"`
	Events int    `json:"events"`
}

// ValueCount is one value of a property key.
type ValueCount struct {
	Value string `json:"value"`
	Count int    `json:"count"`
	// Visitors and Users are populated only on the rollup path; they are
	// distinct visitor-days and distinct identified users per day, summed
	// over the window.
	Visitors int `json:"visitors,omitempty"`
	Users    int `json:"users,omitempty"`
}

// EventKeysRollup is EventKeys over the forever behavior rollups, for
// windows that reach past raw retention. Rows exist only for days built
// since the behavior rollups shipped.
func (s *Store) EventKeysRollup(ctx context.Context, siteID, event string, from, to time.Time, limit, offset int) ([]KeyCount, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := s.db.QueryContext(ctx, `SELECT prop_key, SUM(events) FROM daily_event_props
		WHERE site_id = ? AND event_name = ? AND day >= ? AND day <= ?
		GROUP BY prop_key ORDER BY 2 DESC, 1 ASC LIMIT ? OFFSET ?`,
		siteID, event, from.Format("2006-01-02"), to.Add(-time.Second).Format("2006-01-02"), limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []KeyCount{}
	for rows.Next() {
		var k KeyCount
		if err := rows.Scan(&k.Key, &k.Events); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// EventValuesRollup is EventValues over the forever behavior rollups, with
// per-day distinct visitor and identified-user counts summed over the
// window. The returned total is the sum of events across all values.
func (s *Store) EventValuesRollup(ctx context.Context, siteID, event, key string, from, to time.Time, limit, offset int) ([]ValueCount, int, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := s.db.QueryContext(ctx, `SELECT prop_value, events, visitors, users, SUM(events) OVER() FROM (
		SELECT prop_value, SUM(events) AS events, SUM(visitors) AS visitors, SUM(users) AS users
		FROM daily_event_props WHERE site_id = ? AND event_name = ? AND prop_key = ? AND day >= ? AND day <= ?
		GROUP BY prop_value) ORDER BY events DESC, prop_value ASC LIMIT ? OFFSET ?`,
		siteID, event, key, from.Format("2006-01-02"), to.Add(-time.Second).Format("2006-01-02"), limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []ValueCount{}
	total := 0
	for rows.Next() {
		var v ValueCount
		if err := rows.Scan(&v.Value, &v.Count, &v.Visitors, &v.Users, &total); err != nil {
			return nil, 0, err
		}
		out = append(out, v)
	}
	return out, total, rows.Err()
}

// EventKeys lists one page of the property keys recorded for an event in
// [from, to), busiest first. Reads raw events, so it only reaches as far
// back as retention.
func (s *Store) EventKeys(ctx context.Context, siteID, event string, from, to time.Time, limit, offset int) ([]KeyCount, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := s.db.QueryContext(ctx, `SELECT ed.key, COUNT(DISTINCT ed.event_id) FROM event_data ed
		JOIN events e ON e.id = ed.event_id
		WHERE e.site_id = ? AND e.name = ? AND e.kind = 'event' AND e.ts >= ? AND e.ts < ?
		GROUP BY ed.key ORDER BY 2 DESC, 1 ASC LIMIT ? OFFSET ?`,
		siteID, event, from.Format("2006-01-02T15:04:05"), to.Format("2006-01-02T15:04:05"), limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []KeyCount{}
	for rows.Next() {
		var k KeyCount
		if err := rows.Scan(&k.Key, &k.Events); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// EventValues lists one page of values of one property key and the total
// count before the limit, so callers can account for the values left out.
func (s *Store) EventValues(ctx context.Context, siteID, event, key string, from, to time.Time, limit, offset int) ([]ValueCount, int, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := s.db.QueryContext(ctx, `SELECT ed.sval, COUNT(*), COUNT(*) OVER() FROM event_data ed
		JOIN events e ON e.id = ed.event_id
		WHERE e.site_id = ? AND e.name = ? AND e.kind = 'event' AND e.ts >= ? AND e.ts < ? AND ed.key = ?
		GROUP BY ed.sval ORDER BY 2 DESC, 1 ASC LIMIT ? OFFSET ?`,
		siteID, event, from.Format("2006-01-02T15:04:05"), to.Format("2006-01-02T15:04:05"), key, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []ValueCount{}
	total := 0
	for rows.Next() {
		var v ValueCount
		if err := rows.Scan(&v.Value, &v.Count, &total); err != nil {
			return nil, 0, err
		}
		out = append(out, v)
	}
	return out, total, rows.Err()
}

// Package goals stores conversion goals for a site and counts how many
// raw events match each one in a window.
package goals

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/ids"
	"github.com/philippdormann/umago/server/internal/stats"
)

// ErrNotFound is returned when a goal does not exist for the site.
var ErrNotFound = errors.New("goal not found")

// ErrInvalid wraps validation failures on a goal's fields.
var ErrInvalid = errors.New("invalid goal")

const (
	maxNameLen      = 80
	maxEventNameLen = 50
	maxPathLen      = 200
	// maxEvaluateRows caps the raw rows one goal may fold per evaluation;
	// beyond it the result is flagged truncated and based on the capped set.
	maxEvaluateRows = 200000
)

// Goal is a saved conversion definition.
type Goal struct {
	ID        string `json:"id"`
	SiteID    string `json:"site_id"`
	Name      string `json:"name"`
	Type      string `json:"type"` // event | page
	EventName string `json:"event_name"`
	Path      string `json:"path"`
	Enabled   bool   `json:"enabled"`
	Position  int    `json:"position"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

// Input is a create or patch payload. On update, empty string fields keep
// the stored value; Enabled and Position apply only when non-nil.
type Input struct {
	Name      string `json:"name"`
	Type      string `json:"type"`
	EventName string `json:"event_name"`
	Path      string `json:"path"`
	Enabled   *bool  `json:"enabled"`
	Position  *int   `json:"position"`
}

// Result is one goal's outcome over an evaluated window.
type Result struct {
	Goal           Goal    `json:"goal"`
	Conversions    int     `json:"conversions"`
	Visitors       int     `json:"visitors"` // distinct visitor-days
	ConversionRate float64 `json:"conversion_rate"`
	// RateLow and RateHigh bound the conversion rate with a 95% Wilson
	// interval. Reliable is false when the window's visitor total is below
	// stats.MinBase, where the rate itself should not be headlined.
	RateLow   float64 `json:"rate_low"`
	RateHigh  float64 `json:"rate_high"`
	Reliable  bool    `json:"reliable"`
	Truncated bool    `json:"truncated,omitempty"`
	// PropKey and PropBreakdown are filled only when a caller asks for a
	// property breakdown of an event goal (see the goal stats endpoint);
	// they come from the forever event-prop rollups.
	PropKey       string      `json:"prop_key,omitempty"`
	PropBreakdown []PropValue `json:"prop_breakdown,omitempty"`
}

// PropValue is one property value's share of an event goal over a window.
type PropValue struct {
	Value    string `json:"value"`
	Count    int    `json:"count"`
	Visitors int    `json:"visitors"`
	Users    int    `json:"users"`
}

// Store persists goals and reads raw events to evaluate them.
type Store struct{ db *database.DB }

// New returns a Store.
func New(db *database.DB) *Store { return &Store{db: db} }

const columns = `id, site_id, name, type, event_name, path, enabled, position, created_at, updated_at`

type scanner interface{ Scan(dest ...any) error }

func scan(s scanner) (Goal, error) {
	var g Goal
	var enabled int
	err := s.Scan(&g.ID, &g.SiteID, &g.Name, &g.Type, &g.EventName, &g.Path, &enabled, &g.Position, &g.CreatedAt, &g.UpdatedAt)
	g.Enabled = enabled != 0
	return g, err
}

func enabledInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func validateGoal(g Goal) error {
	if len(g.Name) == 0 || len(g.Name) > maxNameLen {
		return fmt.Errorf("%w: name must be 1-%d chars", ErrInvalid, maxNameLen)
	}
	switch g.Type {
	case "event":
		if g.EventName == "" || len(g.EventName) > maxEventNameLen {
			return fmt.Errorf("%w: event_name must be 1-%d chars for an event goal", ErrInvalid, maxEventNameLen)
		}
	case "page":
		if g.Path == "" || len(g.Path) > maxPathLen || !strings.HasPrefix(g.Path, "/") {
			return fmt.Errorf("%w: path must be 1-%d chars starting with / for a page goal", ErrInvalid, maxPathLen)
		}
	default:
		return fmt.Errorf("%w: type must be event or page", ErrInvalid)
	}
	if len(g.EventName) > maxEventNameLen {
		return fmt.Errorf("%w: event_name must be %d chars or fewer", ErrInvalid, maxEventNameLen)
	}
	if len(g.Path) > maxPathLen {
		return fmt.Errorf("%w: path must be %d chars or fewer", ErrInvalid, maxPathLen)
	}
	if g.Position < 0 {
		return fmt.Errorf("%w: position must be >= 0", ErrInvalid)
	}
	return nil
}

// List returns a site's goals, disabled ones included, ordered by
// position then creation time.
func (s *Store) List(ctx context.Context, siteID string) ([]Goal, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM goals WHERE site_id = ? ORDER BY position, created_at, id`, siteID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Goal{}
	for rows.Next() {
		g, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// Get returns one goal.
func (s *Store) Get(ctx context.Context, siteID, id string) (Goal, error) {
	g, err := scan(s.db.QueryRowContext(ctx, `SELECT `+columns+` FROM goals WHERE site_id = ? AND id = ?`, siteID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Goal{}, ErrNotFound
	}
	return g, err
}

// Create saves a new goal. Enabled defaults to true and Position to one
// past the site's current maximum.
func (s *Store) Create(ctx context.Context, siteID string, in Input) (Goal, error) {
	g := Goal{
		ID:        ids.New("gol"),
		SiteID:    siteID,
		Name:      strings.TrimSpace(in.Name),
		Type:      strings.TrimSpace(in.Type),
		EventName: strings.TrimSpace(in.EventName),
		Path:      strings.TrimSpace(in.Path),
		Enabled:   in.Enabled == nil || *in.Enabled,
	}
	if in.Position != nil {
		g.Position = *in.Position
	}
	if err := validateGoal(g); err != nil {
		return Goal{}, err
	}
	if in.Position == nil {
		if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(position), -1) + 1 FROM goals WHERE site_id = ?`, siteID).Scan(&g.Position); err != nil {
			return Goal{}, err
		}
	}
	g.CreatedAt, g.UpdatedAt = ids.Now(), ids.Now()
	_, err := s.db.ExecContext(ctx, `INSERT INTO goals (`+columns+`) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		g.ID, g.SiteID, g.Name, g.Type, g.EventName, g.Path, enabledInt(g.Enabled), g.Position, g.CreatedAt, g.UpdatedAt)
	if err != nil {
		return Goal{}, err
	}
	return g, nil
}

// Update patches a goal: non-empty string fields replace the stored ones,
// Enabled and Position apply when non-nil. The merged goal is validated,
// so switching type requires the new type's field in the same patch (or
// already stored).
func (s *Store) Update(ctx context.Context, siteID, id string, in Input) (Goal, error) {
	g, err := s.Get(ctx, siteID, id)
	if err != nil {
		return Goal{}, err
	}
	if v := strings.TrimSpace(in.Name); v != "" {
		g.Name = v
	}
	if v := strings.TrimSpace(in.Type); v != "" {
		g.Type = v
	}
	if v := strings.TrimSpace(in.EventName); v != "" {
		g.EventName = v
	}
	if v := strings.TrimSpace(in.Path); v != "" {
		g.Path = v
	}
	if in.Enabled != nil {
		g.Enabled = *in.Enabled
	}
	if in.Position != nil {
		g.Position = *in.Position
	}
	if err := validateGoal(g); err != nil {
		return Goal{}, err
	}
	g.UpdatedAt = ids.Now()
	_, err = s.db.ExecContext(ctx, `UPDATE goals SET name = ?, type = ?, event_name = ?, path = ?, enabled = ?, position = ?, updated_at = ? WHERE site_id = ? AND id = ?`,
		g.Name, g.Type, g.EventName, g.Path, enabledInt(g.Enabled), g.Position, g.UpdatedAt, siteID, id)
	if err != nil {
		return Goal{}, err
	}
	return g, nil
}

// Delete removes a goal.
func (s *Store) Delete(ctx context.Context, siteID, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM goals WHERE site_id = ? AND id = ?`, siteID, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Evaluate counts conversions for every enabled goal over raw events in
// [from, to): event goals match kind='event' by name, page goals match
// kind='pageview' by path. Visitors are distinct visitor-days, so the
// same visitor counts once per day. ConversionRate is visitors over
// totalVisitors (0 when totalVisitors is 0). Each goal folds at most
// maxEvaluateRows+1 matching rows; past that the result is truncated.
func (s *Store) Evaluate(ctx context.Context, siteID string, from, to time.Time, totalVisitors int) ([]Result, error) {
	list, err := s.List(ctx, siteID)
	if err != nil {
		return nil, err
	}
	out := []Result{}
	fromS, toS := ids.Format(from), ids.Format(to)
	for _, g := range list {
		if !g.Enabled {
			continue
		}
		var cond, value string
		switch g.Type {
		case "event":
			cond, value = `kind = 'event' AND name = ?`, g.EventName
		case "page":
			cond, value = `kind = 'pageview' AND path = ?`, g.Path
		default:
			out = append(out, Result{Goal: g})
			continue
		}
		args := []any{siteID, fromS, toS, value, maxEvaluateRows + 1}
		var conversions int
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM (SELECT 1 FROM events WHERE site_id = ? AND ts >= ? AND ts < ? AND (`+cond+`) LIMIT ?) capped`,
			args...).Scan(&conversions); err != nil {
			return nil, err
		}
		var visitors int
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM (SELECT DISTINCT substr(ts, 1, 10) AS day, visitor FROM (SELECT ts, visitor FROM events WHERE site_id = ? AND ts >= ? AND ts < ? AND (`+cond+`) LIMIT ?) capped) visitor_days`,
			args...).Scan(&visitors); err != nil {
			return nil, err
		}
		r := Result{Goal: g, Conversions: conversions, Visitors: visitors, Truncated: conversions > maxEvaluateRows}
		if totalVisitors > 0 {
			r.ConversionRate = float64(visitors) / float64(totalVisitors)
			r.RateLow, r.RateHigh = stats.Wilson(visitors, totalVisitors)
			r.Reliable = totalVisitors >= stats.MinBase
		}
		out = append(out, r)
	}
	return out, nil
}

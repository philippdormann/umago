// Package segments stores named, reusable filter definitions for a site.
// Personal segments belong to one user; site-wide segments are shared.
package segments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/ids"
	"github.com/philippdormann/umago/server/internal/stats"
)

var (
	// ErrNotFound is returned when a segment does not exist for the site.
	ErrNotFound = errors.New("segment not found")
	// ErrInvalid wraps validation failures.
	ErrInvalid = errors.New("invalid segment")
	// ErrForbidden means the caller may not change this segment.
	ErrForbidden = errors.New("segment belongs to another user")
)

const (
	ScopeUser = "user"
	ScopeSite = "site"
)

// Segment is a saved filter definition. Conditions are stored as JSON so the
// four operators and multiple values per dimension survive a round trip.
type Segment struct {
	ID         string           `json:"id"`
	SiteID     string           `json:"site_id"`
	Name       string           `json:"name"`
	Scope      string           `json:"scope"`
	UserID     string           `json:"user_id,omitempty"`
	Conditions stats.Conditions `json:"conditions"`
	CreatedAt  string           `json:"created_at"`
	UpdatedAt  string           `json:"updated_at"`
}

// Store persists segments in either database dialect.
type Store struct{ db *database.DB }

// New returns a Store backed by db.
func New(db *database.DB) *Store { return &Store{db: db} }

func check(name, scope string, conditions stats.Conditions) (string, stats.Conditions, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 80 {
		return "", nil, fmt.Errorf("%w: name must be 1-80 chars", ErrInvalid)
	}
	switch scope {
	case ScopeUser, ScopeSite:
	default:
		return "", nil, fmt.Errorf("%w: scope must be user or site", ErrInvalid)
	}
	c := conditions.Normalize()
	if len(c) == 0 {
		return "", nil, fmt.Errorf("%w: at least one dimension with a value is required", ErrInvalid)
	}
	return name, c, nil
}

func scan(row interface{ Scan(...any) error }) (Segment, error) {
	var s Segment
	var raw string
	if err := row.Scan(&s.ID, &s.SiteID, &s.Name, &s.Scope, &s.UserID, &raw, &s.CreatedAt, &s.UpdatedAt); err != nil {
		return Segment{}, ErrNotFound
	}
	if err := json.Unmarshal([]byte(raw), &s.Conditions); err != nil {
		return Segment{}, err
	}
	return s, nil
}

const columns = `id, site_id, name, scope, user_id, conditions, created_at, updated_at`

// List returns the site-wide segments plus the personal segments of userID.
func (s *Store) List(ctx context.Context, siteID, userID string) ([]Segment, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM segments WHERE site_id = ? AND (scope = ? OR user_id = ?) ORDER BY scope, name, id`, siteID, ScopeSite, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Segment{}
	for rows.Next() {
		seg, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, seg)
	}
	return out, rows.Err()
}

// Get returns one segment of a site.
func (s *Store) Get(ctx context.Context, siteID, id string) (Segment, error) {
	return scan(s.db.QueryRowContext(ctx, `SELECT `+columns+` FROM segments WHERE site_id = ? AND id = ?`, siteID, id))
}

// GetByID finds a segment without knowing its site, for routes that carry
// only the segment id.
func (s *Store) GetByID(ctx context.Context, id string) (Segment, error) {
	return scan(s.db.QueryRowContext(ctx, `SELECT `+columns+` FROM segments WHERE id = ?`, id))
}

// Create saves a new segment. userID owns personal segments; site-wide ones
// are created with an empty owner.
func (s *Store) Create(ctx context.Context, siteID, userID, name, scope string, conditions stats.Conditions) (Segment, error) {
	name, conditions, err := check(name, scope, conditions)
	if err != nil {
		return Segment{}, err
	}
	owner := ""
	if scope == ScopeUser {
		owner = userID
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM segments WHERE site_id = ? AND scope = ? AND user_id = ? AND name = ?`, siteID, scope, owner, name).Scan(&n); err != nil {
		return Segment{}, err
	}
	if n > 0 {
		return Segment{}, fmt.Errorf("%w: a segment named %q already exists", ErrInvalid, name)
	}
	b, _ := json.Marshal(conditions)
	now := ids.Now()
	seg := Segment{ID: ids.New("seg"), SiteID: siteID, Name: name, Scope: scope, UserID: owner, Conditions: conditions, CreatedAt: now, UpdatedAt: now}
	_, err = s.db.ExecContext(ctx, `INSERT INTO segments (`+columns+`) VALUES (?,?,?,?,?,?,?,?)`,
		seg.ID, seg.SiteID, seg.Name, seg.Scope, seg.UserID, string(b), seg.CreatedAt, seg.UpdatedAt)
	return seg, err
}

// Update replaces an existing segment's name and conditions. Scope is fixed
// after creation, so a personal segment cannot silently become shared.
func (s *Store) Update(ctx context.Context, siteID, id, name string, conditions stats.Conditions) (Segment, error) {
	seg, err := s.Get(ctx, siteID, id)
	if err != nil {
		return Segment{}, err
	}
	name, conditions, err = check(name, seg.Scope, conditions)
	if err != nil {
		return Segment{}, err
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM segments WHERE site_id = ? AND scope = ? AND user_id = ? AND name = ? AND id != ?`, siteID, seg.Scope, seg.UserID, name, id).Scan(&n); err != nil {
		return Segment{}, err
	}
	if n > 0 {
		return Segment{}, fmt.Errorf("%w: a segment named %q already exists", ErrInvalid, name)
	}
	b, _ := json.Marshal(conditions)
	seg.Name, seg.Conditions, seg.UpdatedAt = name, conditions, ids.Now()
	_, err = s.db.ExecContext(ctx, `UPDATE segments SET name = ?, conditions = ?, updated_at = ? WHERE id = ? AND site_id = ?`,
		name, string(b), seg.UpdatedAt, id, siteID)
	return seg, err
}

// Delete removes a segment.
func (s *Store) Delete(ctx context.Context, siteID, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM segments WHERE id = ? AND site_id = ?`, id, siteID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

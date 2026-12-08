// Package annotations stores notes pinned to an instant on a site's chart.
package annotations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/ids"
)

// ErrNotFound means the annotation does not exist for that site.
var ErrNotFound = errors.New("annotation not found")

// ErrInvalid wraps validation failures on an annotation's fields.
var ErrInvalid = errors.New("invalid annotation")

// Annotation is a note pinned to a point in time.
type Annotation struct {
	ID        string `json:"id"`
	SiteID    string `json:"site_id"`
	Ts        string `json:"ts"` // RFC 3339 UTC
	Text      string `json:"text"`
	Color     string `json:"color"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

// CreateInput is a new note. Ts is required; text and colour are optional.
type CreateInput struct {
	Ts    string `json:"ts"`
	Text  string `json:"text"`
	Color string `json:"color"`
}

// Patch changes only the fields that are present.
type Patch struct {
	Ts    *string `json:"ts"`
	Text  *string `json:"text"`
	Color *string `json:"color"`
}

var colorRE = regexp.MustCompile(`^#(?:[0-9a-fA-F]{3}|[0-9a-fA-F]{6})$`)

func checkTS(s string) (string, error) {
	t, err := ids.Parse(strings.TrimSpace(s))
	if err != nil || t.IsZero() {
		return "", fmt.Errorf("%w: ts must be an RFC 3339 timestamp", ErrInvalid)
	}
	return ids.Format(t), nil
}

func checkText(s string) (string, error) {
	s = strings.TrimSpace(s)
	if len(s) > 500 {
		return "", fmt.Errorf("%w: text must be 500 bytes or fewer", ErrInvalid)
	}
	return s, nil
}

func checkColor(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s != "" && !colorRE.MatchString(s) {
		return "", fmt.Errorf("%w: color must be a #RGB or #RRGGBB hex value", ErrInvalid)
	}
	return s, nil
}

// Store persists annotations.
type Store struct{ db *database.DB }

// New returns a Store.
func New(db *database.DB) *Store { return &Store{db: db} }

const columns = `id, site_id, ts, text, color, created_at, updated_at`

type scanner interface{ Scan(dest ...any) error }

func scan(s scanner) (Annotation, error) {
	var a Annotation
	err := s.Scan(&a.ID, &a.SiteID, &a.Ts, &a.Text, &a.Color, &a.CreatedAt, &a.UpdatedAt)
	return a, err
}

// List returns a site's notes ordered by time. An empty from/to returns all
// of them; otherwise only notes in the half-open window [from, to) are read.
func (s *Store) List(ctx context.Context, siteID string, from, to time.Time) ([]Annotation, error) {
	q := `SELECT ` + columns + ` FROM annotations WHERE site_id = ?`
	args := []any{siteID}
	if !from.IsZero() {
		q += ` AND ts >= ? AND ts < ?`
		args = append(args, ids.Format(from), ids.Format(to))
	}
	q += ` ORDER BY ts, created_at`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Annotation{}
	for rows.Next() {
		a, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Get returns one note.
func (s *Store) Get(ctx context.Context, siteID, id string) (Annotation, error) {
	a, err := scan(s.db.QueryRowContext(ctx, `SELECT `+columns+` FROM annotations WHERE site_id = ? AND id = ?`, siteID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Annotation{}, ErrNotFound
	}
	return a, err
}

// Create saves a new note.
func (s *Store) Create(ctx context.Context, siteID string, in CreateInput) (Annotation, error) {
	ts, err := checkTS(in.Ts)
	if err != nil {
		return Annotation{}, err
	}
	text, err := checkText(in.Text)
	if err != nil {
		return Annotation{}, err
	}
	color, err := checkColor(in.Color)
	if err != nil {
		return Annotation{}, err
	}
	now := ids.Now()
	a := Annotation{ID: ids.New("ann"), SiteID: siteID, Ts: ts, Text: text, Color: color, CreatedAt: now, UpdatedAt: now}
	_, err = s.db.ExecContext(ctx, `INSERT INTO annotations (`+columns+`) VALUES (?,?,?,?,?,?,?)`,
		a.ID, a.SiteID, a.Ts, a.Text, a.Color, a.CreatedAt, a.UpdatedAt)
	return a, err
}

// Update changes the supplied fields of a note and returns the new value.
func (s *Store) Update(ctx context.Context, siteID, id string, p Patch) (Annotation, error) {
	a, err := s.Get(ctx, siteID, id)
	if err != nil {
		return Annotation{}, err
	}
	if p.Ts != nil {
		if a.Ts, err = checkTS(*p.Ts); err != nil {
			return Annotation{}, err
		}
	}
	if p.Text != nil {
		if a.Text, err = checkText(*p.Text); err != nil {
			return Annotation{}, err
		}
	}
	if p.Color != nil {
		if a.Color, err = checkColor(*p.Color); err != nil {
			return Annotation{}, err
		}
	}
	a.UpdatedAt = ids.Now()
	_, err = s.db.ExecContext(ctx, `UPDATE annotations SET ts = ?, text = ?, color = ?, updated_at = ? WHERE site_id = ? AND id = ?`,
		a.Ts, a.Text, a.Color, a.UpdatedAt, siteID, id)
	return a, err
}

// Delete removes a note.
func (s *Store) Delete(ctx context.Context, siteID, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM annotations WHERE site_id = ? AND id = ?`, siteID, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

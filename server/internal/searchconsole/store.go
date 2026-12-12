// Package searchconsole connects a site to Google Search Console and pulls
// the search terms Google sends to it. The referrer never carries the
// query, so this is the only way to see keywords.
package searchconsole

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/ids"
	"github.com/philippdormann/umago/server/internal/secret"
)

// ErrNotConnected is returned when a site has no Google connection.
var ErrNotConnected = errors.New("site is not connected to Google Search Console")

// ErrReconnect means Google no longer accepts the stored refresh token
// (revoked, or expired because the OAuth app is still in testing mode).
var ErrReconnect = errors.New("google connection expired; connect again")

// Connection is a site's Google Search Console link.
type Connection struct {
	SiteID       string `json:"site_id"`
	Property     string `json:"property"`
	Email        string `json:"email"`
	RefreshToken string `json:"-"`
	ConnectedAt  string `json:"connected_at"`
	SyncedAt     string `json:"synced_at"`
	SyncError    string `json:"sync_error"`
}

// Term is one search query's totals over a range.
type Term struct {
	Query       string  `json:"query"`
	Clicks      int     `json:"clicks"`
	Impressions int     `json:"impressions"`
	Position    float64 `json:"position"`
}

// DayTerm is one query on one day, as Google reports it.
type DayTerm struct {
	Day         string
	Query       string
	Clicks      int
	Impressions int
	Position    float64
}

// Store persists connections and search terms. box encrypts refresh tokens
// before they are written; a nil box keeps them in plaintext.
type Store struct {
	db  *database.DB
	box *secret.Box
	// RequireEncryption refuses Save when no box is configured (set by
	// the server entrypoint), so refresh tokens never land in plaintext.
	RequireEncryption bool
}

// NewStore returns a Store. Pass a nil box when token encryption is not
// configured; plaintext rows written earlier stay readable either way.
func NewStore(db *database.DB, box *secret.Box) *Store { return &Store{db: db, box: box} }

const connCols = `site_id, property, email, refresh_token, connected_at, synced_at, sync_error`

func (s *Store) scanConn(row interface{ Scan(...any) error }) (Connection, error) {
	var c Connection
	if err := row.Scan(&c.SiteID, &c.Property, &c.Email, &c.RefreshToken, &c.ConnectedAt, &c.SyncedAt, &c.SyncError); err != nil {
		return c, err
	}
	tok, err := s.box.Open(c.RefreshToken)
	if err != nil {
		return Connection{}, fmt.Errorf("refresh token for site %s: %w", c.SiteID, err)
	}
	c.RefreshToken = tok
	return c, nil
}

// Get returns the site's connection or ErrNotConnected.
func (s *Store) Get(ctx context.Context, siteID string) (Connection, error) {
	c, err := s.scanConn(s.db.QueryRowContext(ctx, `SELECT `+connCols+` FROM google_connections WHERE site_id = ?`, siteID))
	if errors.Is(err, sql.ErrNoRows) {
		return Connection{}, ErrNotConnected
	}
	return c, err
}

// List returns every connection.
func (s *Store) List(ctx context.Context) ([]Connection, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+connCols+` FROM google_connections ORDER BY connected_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Connection
	for rows.Next() {
		c, err := s.scanConn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Save inserts or replaces a site's connection and clears its terms, since
// a new connection may point at a different property. The refresh token is
// sealed with the store's key when encryption is configured.
func (s *Store) Save(ctx context.Context, c Connection) error {
	if s.RequireEncryption && s.box == nil {
		return fmt.Errorf("UMAGO_ENCRYPTION_KEY is required before storing Google credentials")
	}
	if c.ConnectedAt == "" {
		c.ConnectedAt = ids.Now()
	}
	token, err := s.box.Seal(c.RefreshToken)
	if err != nil {
		return fmt.Errorf("seal refresh token: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM search_terms WHERE site_id = ?`, c.SiteID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO google_connections (`+connCols+`) VALUES (?,?,?,?,?,?,?)
		ON CONFLICT(site_id) DO UPDATE SET property=excluded.property, email=excluded.email, refresh_token=excluded.refresh_token,
		connected_at=excluded.connected_at, synced_at='', sync_error=''`,
		c.SiteID, c.Property, c.Email, token, c.ConnectedAt, "", "")
	if err != nil {
		return err
	}
	return tx.Commit()
}

// SetProperty changes which Search Console property feeds the site and
// drops terms pulled from the previous one.
func (s *Store) SetProperty(ctx context.Context, siteID, property string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE google_connections SET property=?, synced_at='', sync_error='' WHERE site_id=?`, property, siteID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotConnected
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM search_terms WHERE site_id = ?`, siteID); err != nil {
		return err
	}
	return tx.Commit()
}

// Delete removes the connection and every term pulled through it.
func (s *Store) Delete(ctx context.Context, siteID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM google_connections WHERE site_id = ?`, siteID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotConnected
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM search_terms WHERE site_id = ?`, siteID); err != nil {
		return err
	}
	return tx.Commit()
}

// SealAll encrypts stored refresh tokens that predate encryption. It is
// idempotent: already sealed rows are skipped, so it is safe on every start.
// With a nil box (encryption disabled) it does nothing.
func (s *Store) SealAll(ctx context.Context) error {
	if s.box == nil {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT site_id, refresh_token FROM google_connections`)
	if err != nil {
		return err
	}
	type legacy struct{ siteID, token string }
	var pending []legacy
	for rows.Next() {
		var siteID, token string
		if err := rows.Scan(&siteID, &token); err != nil {
			rows.Close()
			return err
		}
		if !secret.Encrypted(token) {
			pending = append(pending, legacy{siteID: siteID, token: token})
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, l := range pending {
		sealed, err := s.box.Seal(l.token)
		if err != nil {
			return fmt.Errorf("seal refresh token for site %s: %w", l.siteID, err)
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE google_connections SET refresh_token = ? WHERE site_id = ?`, sealed, l.siteID); err != nil {
			return err
		}
	}
	return nil
}

// MarkSynced records a sync outcome. An empty errMsg means success.
func (s *Store) MarkSynced(ctx context.Context, siteID string, at time.Time, errMsg string) error {
	syncedAt := ""
	if errMsg == "" {
		syncedAt = ids.Format(at)
	}
	_, err := s.db.ExecContext(ctx, `UPDATE google_connections SET synced_at = CASE WHEN ? = '' THEN synced_at ELSE ? END, sync_error = ? WHERE site_id = ?`,
		syncedAt, syncedAt, errMsg, siteID)
	return err
}

// upsertChunkSize bounds one transaction (see polar's store).
const upsertChunkSize = 500

// UpsertTerms writes daily rows in chunked transactions.
func (s *Store) UpsertTerms(ctx context.Context, siteID string, terms []DayTerm) error {
	for start := 0; start < len(terms); start += upsertChunkSize {
		end := min(start+upsertChunkSize, len(terms))
		if err := s.upsertTermsChunk(ctx, siteID, terms[start:end]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) upsertTermsChunk(ctx context.Context, siteID string, terms []DayTerm) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO search_terms (site_id, day, query, clicks, impressions, position) VALUES (?,?,?,?,?,?)
		ON CONFLICT(site_id, day, query) DO UPDATE SET clicks=excluded.clicks, impressions=excluded.impressions, position=excluded.position`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, t := range terms {
		if _, err := stmt.ExecContext(ctx, siteID, t.Day, t.Query, t.Clicks, t.Impressions, t.Position); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// LatestDay returns the most recent day with data, or "" when none.
func (s *Store) LatestDay(ctx context.Context, siteID string) (string, error) {
	var day sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT MAX(day) FROM search_terms WHERE site_id = ?`, siteID).Scan(&day)
	return day.String, err
}

// Terms aggregates queries between two days inclusive, most clicked first.
// Position is impression-weighted, matching Search Console's own report.
func (s *Store) Terms(ctx context.Context, siteID, fromDay, toDay string, limit int) ([]Term, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT query, SUM(clicks), SUM(impressions),
		COALESCE(SUM(position * impressions) / NULLIF(SUM(impressions), 0), 0)
		FROM search_terms WHERE site_id = ? AND day >= ? AND day <= ?
		GROUP BY query ORDER BY SUM(clicks) DESC, SUM(impressions) DESC, query ASC LIMIT ?`, siteID, fromDay, toDay, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Term{}
	for rows.Next() {
		var t Term
		if err := rows.Scan(&t.Query, &t.Clicks, &t.Impressions, &t.Position); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

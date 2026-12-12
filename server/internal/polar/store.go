// Package polar links a site to a Polar organisation so revenue sits next
// to traffic: orders are pulled through the API and pushed by webhook, and
// each order carries the first-touch attribution the site put into its
// checkout metadata.
package polar

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/ids"
	"github.com/philippdormann/umago/server/internal/secret"
)

// ErrNotConnected is returned when a site has no Polar connection.
var ErrNotConnected = errors.New("site is not connected to Polar")

// ErrInvalid wraps validation failures.
var ErrInvalid = errors.New("invalid polar settings")

// DefaultServer is Polar's production API.
const DefaultServer = "https://api.polar.sh"

// Connection is a site's Polar link. Secrets never serialise.
type Connection struct {
	SiteID           string `json:"site_id"`
	AccessToken      string `json:"-"`
	Server           string `json:"server"`
	ProductIDs       string `json:"product_ids"`
	WebhookSecret    string `json:"-"`
	HasWebhookSecret bool   `json:"has_webhook_secret"`
	ConnectedAt      string `json:"connected_at"`
	SyncedAt         string `json:"synced_at"`
	SyncError        string `json:"sync_error"`
}

// Products splits the comma-separated filter.
func (c Connection) Products() []string {
	var out []string
	for _, p := range strings.Split(c.ProductIDs, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Order is one Polar order as Umago keeps it.
type Order struct {
	OrderID        string
	CreatedAt      time.Time
	Status         string
	Paid           bool
	NetAmount      int
	RefundedAmount int
	Currency       string
	Country        string
	Product        string
	Ref            string
	Source         string
	Campaign       string
	Landing        string
}

// Store persists connections and orders. box encrypts access tokens and
// webhook secrets before they are written; a nil box keeps them in plaintext.
type Store struct {
	db  *database.DB
	box *secret.Box
	// RequireEncryption refuses Save when no box is configured (set by
	// the server entrypoint), so tokens never land in plaintext.
	RequireEncryption bool
}

// NewStore returns a Store. Pass a nil box when token encryption is not
// configured; plaintext rows written earlier stay readable either way.
func NewStore(db *database.DB, box *secret.Box) *Store { return &Store{db: db, box: box} }

const connCols = `site_id, access_token, server, product_ids, webhook_secret, connected_at, synced_at, sync_error`

func (s *Store) scanConn(row interface{ Scan(...any) error }) (Connection, error) {
	var c Connection
	if err := row.Scan(&c.SiteID, &c.AccessToken, &c.Server, &c.ProductIDs, &c.WebhookSecret, &c.ConnectedAt, &c.SyncedAt, &c.SyncError); err != nil {
		return c, err
	}
	token, err := s.box.Open(c.AccessToken)
	if err != nil {
		return Connection{}, fmt.Errorf("access token for site %s: %w", c.SiteID, err)
	}
	c.AccessToken = token
	whSecret, err := s.box.Open(c.WebhookSecret)
	if err != nil {
		return Connection{}, fmt.Errorf("webhook secret for site %s: %w", c.SiteID, err)
	}
	c.WebhookSecret = whSecret
	c.HasWebhookSecret = c.WebhookSecret != ""
	return c, nil
}

// Get returns the site's connection or ErrNotConnected.
func (s *Store) Get(ctx context.Context, siteID string) (Connection, error) {
	c, err := s.scanConn(s.db.QueryRowContext(ctx, `SELECT `+connCols+` FROM polar_connections WHERE site_id = ?`, siteID))
	if errors.Is(err, sql.ErrNoRows) {
		return Connection{}, ErrNotConnected
	}
	return c, err
}

// List returns every connection.
func (s *Store) List(ctx context.Context) ([]Connection, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+connCols+` FROM polar_connections ORDER BY connected_at`)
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

// Save inserts or replaces a connection. Orders are cleared when the
// server or product filter changes, since they may no longer belong. The
// access token and webhook secret are sealed with the store's key when
// encryption is configured.
func (s *Store) Save(ctx context.Context, c Connection) error {
	if s.RequireEncryption && s.box == nil {
		return fmt.Errorf("%w: UMAGO_ENCRYPTION_KEY is required before storing Polar credentials", ErrInvalid)
	}
	if c.ConnectedAt == "" {
		c.ConnectedAt = ids.Now()
	}
	if c.Server == "" {
		c.Server = DefaultServer
	}
	token, err := s.box.Seal(c.AccessToken)
	if err != nil {
		return fmt.Errorf("seal access token: %w", err)
	}
	whSecret, err := s.box.Seal(c.WebhookSecret)
	if err != nil {
		return fmt.Errorf("seal webhook secret: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	prev, err := s.scanConn(tx.QueryRowContext(ctx, `SELECT `+connCols+` FROM polar_connections WHERE site_id = ?`, c.SiteID))
	if err == nil && (prev.Server != c.Server || prev.ProductIDs != c.ProductIDs) {
		if _, err := tx.ExecContext(ctx, `DELETE FROM polar_orders WHERE site_id = ?`, c.SiteID); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO polar_connections (`+connCols+`) VALUES (?,?,?,?,?,?,?,?)
		ON CONFLICT(site_id) DO UPDATE SET access_token=excluded.access_token, server=excluded.server, product_ids=excluded.product_ids,
		webhook_secret=excluded.webhook_secret, synced_at='', sync_error=''`,
		c.SiteID, token, c.Server, c.ProductIDs, whSecret, c.ConnectedAt, "", "")
	if err != nil {
		return err
	}
	return tx.Commit()
}

// Delete removes the connection and every order.
func (s *Store) Delete(ctx context.Context, siteID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM polar_connections WHERE site_id = ?`, siteID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotConnected
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM polar_orders WHERE site_id = ?`, siteID); err != nil {
		return err
	}
	return tx.Commit()
}

// SealAll encrypts stored access tokens and webhook secrets that predate
// encryption. It is idempotent: already sealed values are skipped, so it
// is safe on every start. With a nil box (encryption disabled) it does
// nothing.
func (s *Store) SealAll(ctx context.Context) error {
	if s.box == nil {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT site_id, access_token, webhook_secret FROM polar_connections`)
	if err != nil {
		return err
	}
	type legacy struct{ siteID, token, webhookSecret string }
	var pending []legacy
	for rows.Next() {
		var l legacy
		if err := rows.Scan(&l.siteID, &l.token, &l.webhookSecret); err != nil {
			rows.Close()
			return err
		}
		if (l.token != "" && !secret.Encrypted(l.token)) || (l.webhookSecret != "" && !secret.Encrypted(l.webhookSecret)) {
			pending = append(pending, l)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, l := range pending {
		token := l.token
		if !secret.Encrypted(token) {
			sealed, err := s.box.Seal(token)
			if err != nil {
				return fmt.Errorf("seal access token for site %s: %w", l.siteID, err)
			}
			token = sealed
		}
		whSecret := l.webhookSecret
		if !secret.Encrypted(whSecret) {
			sealed, err := s.box.Seal(whSecret)
			if err != nil {
				return fmt.Errorf("seal webhook secret for site %s: %w", l.siteID, err)
			}
			whSecret = sealed
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE polar_connections SET access_token = ?, webhook_secret = ? WHERE site_id = ?`, token, whSecret, l.siteID); err != nil {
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
	_, err := s.db.ExecContext(ctx, `UPDATE polar_connections SET synced_at = CASE WHEN ? = '' THEN synced_at ELSE ? END, sync_error = ? WHERE site_id = ?`,
		syncedAt, syncedAt, errMsg, siteID)
	return err
}

// upsertChunkSize bounds one transaction: a two-year backfill must not
// hold a single write transaction (and the SQLite writer) for the
// whole slice.
const upsertChunkSize = 500

// UpsertOrders writes orders in chunked transactions.
func (s *Store) UpsertOrders(ctx context.Context, siteID string, orders []Order) error {
	for start := 0; start < len(orders); start += upsertChunkSize {
		end := min(start+upsertChunkSize, len(orders))
		if err := s.upsertOrdersChunk(ctx, siteID, orders[start:end]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) upsertOrdersChunk(ctx context.Context, siteID string, orders []Order) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO polar_orders
		(site_id, order_id, created_at, status, paid, net_amount, refunded_amount, currency, country, product, ref, source, campaign, landing)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(site_id, order_id) DO UPDATE SET status=excluded.status, paid=excluded.paid, net_amount=excluded.net_amount,
		refunded_amount=excluded.refunded_amount, currency=excluded.currency, country=excluded.country, product=excluded.product,
		ref=excluded.ref, source=excluded.source, campaign=excluded.campaign, landing=excluded.landing`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, o := range orders {
		paid := 0
		if o.Paid {
			paid = 1
		}
		if _, err := stmt.ExecContext(ctx, siteID, o.OrderID, o.CreatedAt.UTC().Format(time.RFC3339), o.Status, paid, o.NetAmount, o.RefundedAmount,
			strings.ToLower(o.Currency), o.Country, o.Product, o.Ref, o.Source, o.Campaign, o.Landing); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// LatestOrderAt returns the newest order's creation time, or zero.
func (s *Store) LatestOrderAt(ctx context.Context, siteID string) (time.Time, error) {
	var at sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(created_at) FROM polar_orders WHERE site_id = ?`, siteID).Scan(&at); err != nil {
		return time.Time{}, err
	}
	if !at.Valid || at.String == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339, at.String)
}

// revenueExpr is what an order is worth: paid, net of discounts and tax,
// less anything refunded. Refunds land on the order's day, not the
// refund's.
const revenueExpr = `CASE WHEN paid = 1 THEN net_amount - refunded_amount ELSE 0 END`

// Point is one bucket of revenue.
type Point struct {
	T       string `json:"t"`
	Revenue int    `json:"revenue"` // cents
	Orders  int    `json:"orders"`
}

// Totals for a window.
type Totals struct {
	Revenue int `json:"revenue"` // cents
	Orders  int `json:"orders"`
}

// Row is one attribution breakdown entry.
type Row struct {
	Key     string `json:"key"`
	Revenue int    `json:"revenue"` // cents
	Orders  int    `json:"orders"`
}

// Series buckets revenue over [from, to) by hour or day, zero-filled.
// created_at is RFC 3339 text, so buckets are plain string prefixes.
func (s *Store) Series(ctx context.Context, siteID string, from, to time.Time, bucket string) ([]Point, error) {
	step, layout, width := 24*time.Hour, "2006-01-02", 10
	if bucket == "hour" {
		step, layout, width = time.Hour, "2006-01-02T15", 13
	}
	rows, err := s.db.QueryContext(ctx, `SELECT substr(created_at, 1, ?), SUM(`+revenueExpr+`), SUM(paid)
		FROM polar_orders WHERE site_id = ? AND created_at >= ? AND created_at < ? GROUP BY 1`,
		width, siteID, from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	got := map[string]Point{}
	for rows.Next() {
		var k string
		var p Point
		if err := rows.Scan(&k, &p.Revenue, &p.Orders); err != nil {
			return nil, err
		}
		got[k] = p
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []Point{}
	for t := from; t.Before(to); t = t.Add(step) {
		p := got[t.UTC().Format(layout)]
		p.T = t.Format(time.RFC3339)
		out = append(out, p)
	}
	return out, nil
}

// Totals sums revenue and paid orders over [from, to).
func (s *Store) Totals(ctx context.Context, siteID string, from, to time.Time) (Totals, error) {
	var t Totals
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(`+revenueExpr+`), 0), COALESCE(SUM(paid), 0)
		FROM polar_orders WHERE site_id = ? AND created_at >= ? AND created_at < ?`,
		siteID, from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339)).Scan(&t.Revenue, &t.Orders)
	return t, err
}

// Dims are the attribution breakdowns.
var Dims = []string{"ref", "source", "campaign", "landing", "country", "product"}

// ValidDim reports whether dim is a breakdown dimension.
func ValidDim(dim string) bool {
	for _, d := range Dims {
		if d == dim {
			return true
		}
	}
	return false
}

// Breakdown sums revenue per key of one dimension over [from, to).
func (s *Store) Breakdown(ctx context.Context, siteID, dim string, from, to time.Time, limit int) ([]Row, error) {
	if !ValidDim(dim) {
		return nil, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+dim+`, SUM(`+revenueExpr+`), SUM(paid) FROM polar_orders
		WHERE site_id = ? AND created_at >= ? AND created_at < ? AND paid = 1
		GROUP BY `+dim+` ORDER BY 2 DESC, 3 DESC, 1 ASC LIMIT ?`,
		siteID, from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Row{}
	for rows.Next() {
		var r Row
		if err := rows.Scan(&r.Key, &r.Revenue, &r.Orders); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Currency returns the currency most orders were charged in.
func (s *Store) Currency(ctx context.Context, siteID string) (string, error) {
	var cur sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT currency FROM polar_orders WHERE site_id = ? GROUP BY currency ORDER BY COUNT(*) DESC LIMIT 1`, siteID).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return cur.String, err
}

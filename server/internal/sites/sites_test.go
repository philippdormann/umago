package sites

import (
	"context"
	"errors"
	"testing"

	"github.com/philippdormann/umago/server/internal/database"
)

func TestNormaliseDomain(t *testing.T) {
	for _, c := range []struct {
		raw     string
		want    string
		invalid bool
	}{
		{"Example.COM", "example.com", false},
		{"https://www.Example.com/path", "example.com", false},
		{"localhost:8080", "localhost:8080", false},
		{"intranet", "intranet", false},
		{"intranet.local:8080", "intranet.local:8080", false},
		{"", "", true},
		{"127.0.0.1", "", true},
		{"127.0.0.1:8080", "", true},
		{"-intranet", "", true},
		{"intranet-", "", true},
		{"bad..com", "", true},
	} {
		got, err := NormaliseDomain(c.raw)
		if c.invalid {
			if !errors.Is(err, ErrInvalid) {
				t.Errorf("%q: want invalid domain, got %q, %v", c.raw, got, err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%q: got %q, %v; want %q", c.raw, got, err, c.want)
		}
	}
}

// TestDeleteClearsEverySiteTable makes sure a deleted site leaves nothing
// behind in any table keyed by site_id, and that other sites are untouched.
func TestDeleteClearsEverySiteTable(t *testing.T) {
	db, err := database.OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	for _, id := range []string{"site_a", "site_b"} {
		if _, err := db.ExecContext(ctx, `INSERT INTO sites (id, name, domain, created_at, updated_at) VALUES (?,?,?,?,?)`,
			id, id, id+".example", "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z"); err != nil {
			t.Fatal(err)
		}
	}
	seeds := []struct {
		table string
		sql   string
		args  func(site string) []any
	}{
		{"event_data", `INSERT INTO event_data (id, site_id, event_id, key) VALUES (?, ?, 1, 'k')`, func(s string) []any { return []any{"ed_" + s, s} }},
		{"events", `INSERT INTO events (site_id, ts, kind, visitor) VALUES (?, '2026-01-01T00:00:00Z', 'pageview', 'v')`, func(s string) []any { return []any{s} }},
		{"visits", `INSERT INTO visits (site_id, visitor, visit_id, started_at, last_at) VALUES (?, 'v', 'vid', 'a', 'a')`, func(s string) []any { return []any{s} }},
		{"hourly_stats", `INSERT INTO hourly_stats (site_id, hour) VALUES (?, '2026-01-01T00')`, func(s string) []any { return []any{s} }},
		{"daily_stats", `INSERT INTO daily_stats (site_id, day, dim, key) VALUES (?, '2026-01-01', 'total', '')`, func(s string) []any { return []any{s} }},
		{"visit_stats", `INSERT INTO visit_stats (site_id, day) VALUES (?, '2026-01-01')`, func(s string) []any { return []any{s} }},
		{"google_connections", `INSERT INTO google_connections (site_id, refresh_token, connected_at) VALUES (?, 'rt', 'a')`, func(s string) []any { return []any{s} }},
		{"search_terms", `INSERT INTO search_terms (site_id, day, query, clicks, impressions, position) VALUES (?, '2026-01-01', 'q', 1, 2, 3)`, func(s string) []any { return []any{s} }},
		{"polar_connections", `INSERT INTO polar_connections (site_id, access_token, connected_at) VALUES (?, 'at', 'a')`, func(s string) []any { return []any{s} }},
		{"polar_orders", `INSERT INTO polar_orders (site_id, order_id, created_at, status, paid, net_amount, refunded_amount, currency) VALUES (?, 'o1', 'a', 'paid', 1, 100, 0, 'eur')`, func(s string) []any { return []any{s} }},
		{"links", `INSERT INTO links (id, site_id, slug, url, created_at) VALUES (?, ?, ?, 'https://example.com', 'a')`, func(s string) []any { return []any{"ln_" + s, s, "slug-" + s} }},
		{"funnels", `INSERT INTO funnels (id, site_id, name, steps, created_at, updated_at) VALUES (?, ?, 'f', '[]', 'a', 'a')`, func(s string) []any { return []any{"fn_" + s, s} }},
		{"shares", `INSERT INTO shares (id, site_id, slug, created_at) VALUES (?, ?, ?, 'a')`, func(s string) []any { return []any{"sh_" + s, s, "share-" + s} }},
	}
	for _, site := range []string{"site_a", "site_b"} {
		for _, sd := range seeds {
			if _, err := db.ExecContext(ctx, sd.sql, sd.args(site)...); err != nil {
				t.Fatalf("%s for %s: %v", sd.table, site, err)
			}
		}
	}

	if err := New(db).Delete(ctx, "site_a"); err != nil {
		t.Fatal(err)
	}
	for _, sd := range seeds {
		var gone, kept int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+sd.table+` WHERE site_id = ?`, "site_a").Scan(&gone); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+sd.table+` WHERE site_id = ?`, "site_b").Scan(&kept); err != nil {
			t.Fatal(err)
		}
		if gone != 0 || kept != 1 {
			t.Errorf("%s: deleted site rows=%d, other site rows=%d; want 0 and 1", sd.table, gone, kept)
		}
	}
	var sites int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sites`).Scan(&sites); err != nil {
		t.Fatal(err)
	}
	if sites != 1 {
		t.Fatalf("sites left: %d, want 1", sites)
	}
}

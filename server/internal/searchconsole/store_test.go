package searchconsole

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/secret"
)

func testBox(t *testing.T) *secret.Box {
	t.Helper()
	box, err := secret.New(bytes.Repeat([]byte("k"), secret.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	return box
}

func testDB(t *testing.T) *database.DB {
	t.Helper()
	db, err := database.OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func storedToken(t *testing.T, db *database.DB, siteID string) string {
	t.Helper()
	var tok string
	if err := db.QueryRowContext(context.Background(), `SELECT refresh_token FROM google_connections WHERE site_id = ?`, siteID).Scan(&tok); err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestStoreSealsRefreshToken(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	st := NewStore(db, testBox(t))
	if err := st.Save(ctx, Connection{SiteID: "site_1", Property: "sc-domain:example.com", RefreshToken: "rt-plain"}); err != nil {
		t.Fatal(err)
	}
	raw := storedToken(t, db, "site_1")
	if raw == "rt-plain" || !secret.Encrypted(raw) {
		t.Fatalf("token must be sealed at rest, got %q", raw)
	}
	c, err := st.Get(ctx, "site_1")
	if err != nil || c.RefreshToken != "rt-plain" {
		t.Fatalf("get: got %q, %v", c.RefreshToken, err)
	}
	list, err := st.List(ctx)
	if err != nil || len(list) != 1 || list[0].RefreshToken != "rt-plain" {
		t.Fatalf("list: %+v, %v", list, err)
	}
}

func TestStoreReadsLegacyPlaintext(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	if _, err := db.ExecContext(ctx, `INSERT INTO google_connections (site_id, refresh_token, connected_at) VALUES (?,?,?)`, "site_1", "rt-legacy", "2026-01-01T00:00:00.000000000Z"); err != nil {
		t.Fatal(err)
	}
	c, err := NewStore(db, testBox(t)).Get(ctx, "site_1")
	if err != nil || c.RefreshToken != "rt-legacy" {
		t.Fatalf("legacy row: got %q, %v", c.RefreshToken, err)
	}
}

func TestStoreSealedRowNeedsKey(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	if err := NewStore(db, testBox(t)).Save(ctx, Connection{SiteID: "site_1", RefreshToken: "rt-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(db, nil).Get(ctx, "site_1"); !errors.Is(err, secret.ErrNoKey) {
		t.Fatalf("want ErrNoKey, got %v", err)
	}
	wrong, _ := secret.New(bytes.Repeat([]byte("j"), secret.KeySize))
	if _, err := NewStore(db, wrong).Get(ctx, "site_1"); err == nil {
		t.Fatal("a different key must not read the row")
	}
}

func TestStoreSealAll(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	for _, id := range []string{"site_1", "site_2"} {
		if _, err := db.ExecContext(ctx, `INSERT INTO google_connections (site_id, refresh_token, connected_at) VALUES (?,?,?)`, id, "rt-"+id, "2026-01-01T00:00:00.000000000Z"); err != nil {
			t.Fatal(err)
		}
	}
	st := NewStore(db, testBox(t))
	if err := st.SealAll(ctx); err != nil {
		t.Fatal(err)
	}
	sealed := storedToken(t, db, "site_1")
	if !secret.Encrypted(sealed) {
		t.Fatalf("legacy token not sealed: %q", sealed)
	}
	if c, err := st.Get(ctx, "site_2"); err != nil || c.RefreshToken != "rt-site_2" {
		t.Fatalf("after backfill: got %q, %v", c.RefreshToken, err)
	}
	// A second run must not re-encrypt (that would break the token).
	if err := st.SealAll(ctx); err != nil {
		t.Fatal(err)
	}
	if again := storedToken(t, db, "site_1"); again != sealed {
		t.Fatalf("SealAll must be idempotent: %q != %q", again, sealed)
	}
	// With no box there is nothing to migrate and nothing is touched.
	if err := NewStore(db, nil).SealAll(ctx); err != nil {
		t.Fatal(err)
	}
	if same := storedToken(t, db, "site_1"); same != sealed {
		t.Fatal("nil box must not touch stored rows")
	}
}

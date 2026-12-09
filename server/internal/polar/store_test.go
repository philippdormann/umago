package polar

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

func storedCredentials(t *testing.T, db *database.DB, siteID string) (string, string) {
	t.Helper()
	var token, whSecret string
	if err := db.QueryRowContext(context.Background(), `SELECT access_token, webhook_secret FROM polar_connections WHERE site_id = ?`, siteID).Scan(&token, &whSecret); err != nil {
		t.Fatal(err)
	}
	return token, whSecret
}

func TestStoreSealsCredentials(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	st := NewStore(db, testBox(t))
	conn := Connection{SiteID: "site_1", AccessToken: "oat-plain", WebhookSecret: "whsec-plain"}
	if err := st.Save(ctx, conn); err != nil {
		t.Fatal(err)
	}
	rawToken, rawSecret := storedCredentials(t, db, "site_1")
	if rawToken == "oat-plain" || !secret.Encrypted(rawToken) {
		t.Fatalf("access token must be sealed at rest, got %q", rawToken)
	}
	if rawSecret == "whsec-plain" || !secret.Encrypted(rawSecret) {
		t.Fatalf("webhook secret must be sealed at rest, got %q", rawSecret)
	}
	c, err := st.Get(ctx, "site_1")
	if err != nil || c.AccessToken != "oat-plain" || c.WebhookSecret != "whsec-plain" || !c.HasWebhookSecret {
		t.Fatalf("get: got %+v, %v", c, err)
	}
	list, err := st.List(ctx)
	if err != nil || len(list) != 1 || list[0].AccessToken != "oat-plain" || list[0].WebhookSecret != "whsec-plain" {
		t.Fatalf("list: %+v, %v", list, err)
	}
}

func TestStoreReadsLegacyPlaintext(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	if _, err := db.ExecContext(ctx, `INSERT INTO polar_connections (site_id, access_token, webhook_secret, connected_at) VALUES (?,?,?,?)`, "site_1", "oat-legacy", "whsec-legacy", "2026-01-01T00:00:00.000000000Z"); err != nil {
		t.Fatal(err)
	}
	c, err := NewStore(db, testBox(t)).Get(ctx, "site_1")
	if err != nil || c.AccessToken != "oat-legacy" || c.WebhookSecret != "whsec-legacy" {
		t.Fatalf("legacy row: got %+v, %v", c, err)
	}
}

func TestStoreSealedRowNeedsKey(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	if err := NewStore(db, testBox(t)).Save(ctx, Connection{SiteID: "site_1", AccessToken: "oat-1", WebhookSecret: "whsec-1"}); err != nil {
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
		if _, err := db.ExecContext(ctx, `INSERT INTO polar_connections (site_id, access_token, webhook_secret, connected_at) VALUES (?,?,?,?)`, id, "oat-"+id, "whsec-"+id, "2026-01-01T00:00:00.000000000Z"); err != nil {
			t.Fatal(err)
		}
	}
	st := NewStore(db, testBox(t))
	if err := st.SealAll(ctx); err != nil {
		t.Fatal(err)
	}
	sealedToken, sealedSecret := storedCredentials(t, db, "site_1")
	if !secret.Encrypted(sealedToken) || !secret.Encrypted(sealedSecret) {
		t.Fatalf("legacy credentials not sealed: %q, %q", sealedToken, sealedSecret)
	}
	if c, err := st.Get(ctx, "site_2"); err != nil || c.AccessToken != "oat-site_2" || c.WebhookSecret != "whsec-site_2" {
		t.Fatalf("after backfill: got %+v, %v", c, err)
	}
	// A second run must not re-encrypt (that would break the credentials).
	if err := st.SealAll(ctx); err != nil {
		t.Fatal(err)
	}
	if againToken, againSecret := storedCredentials(t, db, "site_1"); againToken != sealedToken || againSecret != sealedSecret {
		t.Fatalf("SealAll must be idempotent: %q/%q != %q/%q", againToken, againSecret, sealedToken, sealedSecret)
	}
	// With no box there is nothing to migrate and nothing is touched.
	if err := NewStore(db, nil).SealAll(ctx); err != nil {
		t.Fatal(err)
	}
	if sameToken, sameSecret := storedCredentials(t, db, "site_1"); sameToken != sealedToken || sameSecret != sealedSecret {
		t.Fatal("nil box must not touch stored rows")
	}
	// A row with an empty webhook secret seals only the access token.
	if err := st.Save(ctx, Connection{SiteID: "site_3", AccessToken: "oat-3"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SealAll(ctx); err != nil {
		t.Fatal(err)
	}
	if c, err := st.Get(ctx, "site_3"); err != nil || c.AccessToken != "oat-3" || c.WebhookSecret != "" || c.HasWebhookSecret {
		t.Fatalf("empty webhook secret: got %+v, %v", c, err)
	}
}

func TestStoreNilBoxKeepsPlaintext(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	st := NewStore(db, nil)
	if err := st.Save(ctx, Connection{SiteID: "site_1", AccessToken: "oat-plain", WebhookSecret: "whsec-plain"}); err != nil {
		t.Fatal(err)
	}
	if rawToken, rawSecret := storedCredentials(t, db, "site_1"); rawToken != "oat-plain" || rawSecret != "whsec-plain" {
		t.Fatalf("nil box must store plaintext, got %q, %q", rawToken, rawSecret)
	}
}

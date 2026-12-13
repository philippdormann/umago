package database

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/philippdormann/umago/server/migrations"
)

func TestOpenSQLiteFileEnablesWALAndPool(t *testing.T) {
	db, err := OpenSQLite(filepath.Join(t.TempDir(), "umago.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var mode string
	if err := db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(mode, "wal") {
		t.Fatalf("journal_mode = %q, want wal", mode)
	}
	if got := db.Stats().MaxOpenConnections; got != sqliteMaxOpenConns {
		t.Fatalf("MaxOpenConnections = %d, want %d", got, sqliteMaxOpenConns)
	}
}

func TestOpenSQLiteMemoryUsesSingleConn(t *testing.T) {
	db, err := OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if got := db.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("MaxOpenConnections = %d, want 1", got)
	}
}

func TestMigrationNumbersAreConsecutive(t *testing.T) {
	for _, dir := range []string{"sqlite", "postgres"} {
		entries, err := migrations.FS.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for i, entry := range entries {
			want := fmt.Sprintf("%04d_", i+1)
			if got := entry.Name(); !strings.HasPrefix(got, want) {
				t.Errorf("%s migration %d = %q, want prefix %q", dir, i+1, got, want)
			}
		}
	}
}

func TestRenumberMigrations(t *testing.T) {
	conn, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "umago.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	db := &DB{DB: conn, Dialect: SQLite}
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `CREATE TABLE schema_migrations (name TEXT PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for old := range renumberedMigrations {
		if _, err := db.ExecContext(ctx, `INSERT INTO schema_migrations (name, applied_at) VALUES (?, ?)`, old, "2026-01-01T00:00:00Z"); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ { // idempotent
		if err := renumberMigrations(ctx, db); err != nil {
			t.Fatal(err)
		}
	}
	for old, current := range renumberedMigrations {
		var count int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE name = ?`, old).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Errorf("legacy name %s still recorded", old)
		}
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE name = ?`, current).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Errorf("migration %s recorded %d times, want 1", current, count)
		}
	}
}

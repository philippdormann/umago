package users

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/ids"
)

// Scopes for full-access API keys. readWrite is the legacy default and
// stays valid; admin additionally unlocks global-admin endpoints and
// metrics adds /metrics access.
const (
	ScopeReadWrite = "read,write"
	ScopeRead      = "read"
	ScopeAdmin     = "read,write,admin"
	ScopeMetrics   = "metrics"
)

// ScopeHas reports whether a stored scope string contains scope. Legacy
// values ("read,write", "read") work unchanged.
func ScopeHas(scopes, scope string) bool {
	for _, p := range strings.Split(scopes, ",") {
		if strings.TrimSpace(p) == scope {
			return true
		}
	}
	return false
}

// HasScope reports whether k carries scope.
func (k APIKey) HasScope(scope string) bool { return ScopeHas(k.Scopes, scope) }

// normaliseScopes canonicalises a requested scope list: unknown tokens
// are dropped, admin implies write (and read), metrics stands alone.
func normaliseScopes(in string) string {
	set := map[string]bool{}
	for _, p := range strings.Split(in, ",") {
		switch strings.TrimSpace(strings.ToLower(p)) {
		case "read", "write", "admin", "metrics":
			set[strings.TrimSpace(strings.ToLower(p))] = true
		}
	}
	if len(set) == 0 {
		return ScopeReadWrite
	}
	if set["admin"] {
		set["read"], set["write"] = true, true
	}
	if set["write"] {
		set["read"] = true
	}
	var out []string
	for _, s := range []string{"read", "write", "admin", "metrics"} {
		if set[s] {
			out = append(out, s)
		}
	}
	return strings.Join(out, ",")
}

// Prefix every minted API key starts with.
const KeyPrefix = "umago_key_"

// APIKey is a full-access key (never carries the secret after creation).
type APIKey struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Prefix     string `json:"prefix"`
	Scopes     string `json:"scopes"`
	ExpiresAt  string `json:"expires_at,omitempty"`
	CreatedAt  string `json:"created_at"`
	LastUsedAt string `json:"last_used_at,omitempty"`
	RotatedAt  string `json:"rotated_at,omitempty"`
}

// KeyStore persists API keys.
type KeyStore struct {
	db *database.DB
	mu sync.Mutex
	// touched throttles last_used_at writes to once a minute per key.
	touched map[string]time.Time
}

// NewKeyStore returns a KeyStore.
func NewKeyStore(db *database.DB) *KeyStore {
	return &KeyStore{db: db, touched: map[string]time.Time{}}
}

// Create mints a key and returns it with the raw secret.
func (s *KeyStore) Create(ctx context.Context, name, scopes string) (APIKey, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "API key"
	}
	if len(name) > 60 {
		return APIKey{}, "", fmt.Errorf("%w: name must be 60 characters or fewer", ErrInvalid)
	}
	scopes = normaliseScopes(scopes)
	raw := KeyPrefix + ids.Random(20)
	k := APIKey{ID: ids.New("key"), Name: name, Prefix: raw[:len(KeyPrefix)+6], Scopes: scopes, CreatedAt: ids.Now()}
	_, err := s.db.ExecContext(ctx, `INSERT INTO api_keys (id, name, key_hash, prefix, scopes, created_at) VALUES (?,?,?,?,?,?)`,
		k.ID, k.Name, ids.Hash(raw), k.Prefix, k.Scopes, k.CreatedAt)
	if err != nil {
		return APIKey{}, "", err
	}
	return k, raw, nil
}

// List returns every key, newest first.
func (s *KeyStore) List(ctx context.Context) ([]APIKey, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, prefix, scopes, expires_at, created_at, last_used_at, rotated_at FROM api_keys ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []APIKey{}
	for rows.Next() {
		var k APIKey
		if err := rows.Scan(&k.ID, &k.Name, &k.Prefix, &k.Scopes, &k.ExpiresAt, &k.CreatedAt, &k.LastUsedAt, &k.RotatedAt); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// Delete revokes a key.
func (s *KeyStore) Delete(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM api_keys WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Rotate replaces a key's secret, keeping its id, name and scopes. The old
// secret stops working immediately; the new one is returned once.
func (s *KeyStore) Rotate(ctx context.Context, id string) (APIKey, string, error) {
	var k APIKey
	err := s.db.QueryRowContext(ctx, `SELECT id, name, prefix, scopes, expires_at, created_at, last_used_at, rotated_at FROM api_keys WHERE id = ?`, id).
		Scan(&k.ID, &k.Name, &k.Prefix, &k.Scopes, &k.ExpiresAt, &k.CreatedAt, &k.LastUsedAt, &k.RotatedAt)
	if err != nil {
		return APIKey{}, "", ErrNotFound
	}
	raw := KeyPrefix + ids.Random(20)
	k.Prefix = raw[:len(KeyPrefix)+6]
	k.RotatedAt = ids.Now()
	if _, err := s.db.ExecContext(ctx, `UPDATE api_keys SET key_hash = ?, prefix = ?, rotated_at = ? WHERE id = ?`, ids.Hash(raw), k.Prefix, k.RotatedAt, id); err != nil {
		return APIKey{}, "", err
	}
	return k, raw, nil
}

// Authenticate resolves a raw key, recording its use. Expired keys fail.
func (s *KeyStore) Authenticate(ctx context.Context, raw string) (APIKey, bool) {
	var k APIKey
	if !strings.HasPrefix(raw, KeyPrefix) {
		return k, false
	}
	err := s.db.QueryRowContext(ctx, `SELECT id, name, prefix, scopes, expires_at, created_at, last_used_at, rotated_at FROM api_keys WHERE key_hash = ?`, ids.Hash(raw)).
		Scan(&k.ID, &k.Name, &k.Prefix, &k.Scopes, &k.ExpiresAt, &k.CreatedAt, &k.LastUsedAt, &k.RotatedAt)
	if err != nil {
		return APIKey{}, false
	}
	if k.ExpiresAt != "" {
		if t, perr := ids.Parse(k.ExpiresAt); perr == nil && !t.After(time.Now()) {
			return APIKey{}, false
		}
	}
	s.mu.Lock()
	last, seen := s.touched[k.ID]
	now := time.Now()
	if !seen || now.Sub(last) > time.Minute {
		s.touched[k.ID] = now
		s.mu.Unlock()
		_, _ = s.db.ExecContext(ctx, `UPDATE api_keys SET last_used_at = ? WHERE id = ?`, ids.Format(now), k.ID)
	} else {
		s.mu.Unlock()
	}
	return k, true
}

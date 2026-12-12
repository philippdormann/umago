// Package tokens mints and checks API tokens for agents. The raw token is
// shown once; only its hash is stored.
package tokens

import (
	"context"
	"errors"
	"fmt"
	"github.com/philippdormann/umago/server/internal/database"
	"strings"
	"sync"
	"time"

	"github.com/philippdormann/umago/server/internal/auth"
	"github.com/philippdormann/umago/server/internal/ids"
)

// ErrNotFound is returned when a token does not exist.
var ErrNotFound = errors.New("token not found")

// ErrInvalid wraps validation failures.
var ErrInvalid = errors.New("invalid token")

// Prefix every minted token starts with.
const Prefix = "umago_tok_"

// Token is a minted API token (never carries the secret after creation).
// UserID is the account that minted it; "" marks a legacy token minted
// before per-user ownership (or by a credential with no user row, such as
// the env admin login), which only admins administer.
type Token struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Prefix     string `json:"prefix"`
	UserID     string `json:"user_id,omitempty"`
	Username   string `json:"username,omitempty"`
	CreatedAt  string `json:"created_at"`
	LastUsedAt string `json:"last_used_at,omitempty"`
}

// Store persists tokens.
type Store struct {
	db *database.DB
	mu sync.Mutex
	// touched throttles last_used_at writes to once a minute per token.
	touched map[string]time.Time
}

// New returns a Store.
func New(db *database.DB) *Store { return &Store{db: db, touched: map[string]time.Time{}} }

// Create mints a token owned by userID ("" for legacy/ownerless tokens)
// and returns it with the raw secret.
func (s *Store) Create(ctx context.Context, userID, name string) (Token, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "API token"
	}
	if len(name) > 60 {
		return Token{}, "", fmt.Errorf("%w: name must be 60 characters or fewer", ErrInvalid)
	}
	raw := Prefix + ids.Random(20)
	t := Token{ID: ids.New("tok"), Name: name, Prefix: raw[:len(Prefix)+6], UserID: userID, CreatedAt: ids.Now()}
	_, err := s.db.ExecContext(ctx, `INSERT INTO api_tokens (id, name, token_hash, prefix, user_id, created_at) VALUES (?,?,?,?,?,?)`, t.ID, t.Name, auth.Hash(raw), t.Prefix, t.UserID, t.CreatedAt)
	if err != nil {
		return Token{}, "", err
	}
	return t, raw, nil
}

const tokenCols = `t.id, t.name, t.prefix, t.user_id, COALESCE(u.username, ''), t.created_at, t.last_used_at`

func scanTokens(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
}) ([]Token, error) {
	out := []Token{}
	for rows.Next() {
		var t Token
		if err := rows.Scan(&t.ID, &t.Name, &t.Prefix, &t.UserID, &t.Username, &t.CreatedAt, &t.LastUsedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// List returns every token, newest first (admin/system view).
func (s *Store) List(ctx context.Context) ([]Token, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+tokenCols+` FROM api_tokens t LEFT JOIN users u ON u.id = t.user_id ORDER BY t.created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTokens(rows)
}

// ListForUser returns only the tokens owned by userID, newest first.
func (s *Store) ListForUser(ctx context.Context, userID string) ([]Token, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+tokenCols+` FROM api_tokens t LEFT JOIN users u ON u.id = t.user_id WHERE t.user_id = ? ORDER BY t.created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTokens(rows)
}

// Delete revokes a token.
func (s *Store) Delete(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM api_tokens WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteAllForUser revokes every token owned by userID. Used when an
// admin resets a user's password: the reset is the incident-response
// action for a compromised account, and minted tokens must not survive it.
func (s *Store) DeleteAllForUser(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM api_tokens WHERE user_id = ?`, userID)
	return err
}

// DeleteForUser revokes a token only when userID owns it; a token owned by
// someone else reads as not found rather than leaking its existence.
func (s *Store) DeleteForUser(ctx context.Context, id, userID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM api_tokens WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Authenticate resolves a raw token, recording its use.
func (s *Store) Authenticate(ctx context.Context, raw string) (Token, bool) {
	if !strings.HasPrefix(raw, Prefix) {
		return Token{}, false
	}
	var t Token
	var disabled int
	err := s.db.QueryRowContext(ctx, `SELECT `+tokenCols+`, COALESCE(u.disabled, 0) FROM api_tokens t LEFT JOIN users u ON u.id = t.user_id WHERE t.token_hash = ?`, auth.Hash(raw)).
		Scan(&t.ID, &t.Name, &t.Prefix, &t.UserID, &t.Username, &t.CreatedAt, &t.LastUsedAt, &disabled)
	if err != nil || disabled != 0 {
		// A disabled owner's tokens stop working with their account, like
		// their sessions; ownerless (legacy/env) tokens are unaffected.
		return Token{}, false
	}
	s.mu.Lock()
	last, seen := s.touched[t.ID]
	now := time.Now()
	if !seen || now.Sub(last) > time.Minute {
		s.touched[t.ID] = now
		s.mu.Unlock()
		_, _ = s.db.ExecContext(ctx, `UPDATE api_tokens SET last_used_at = ? WHERE id = ?`, ids.Format(now), t.ID)
	} else {
		s.mu.Unlock()
	}
	return t, true
}

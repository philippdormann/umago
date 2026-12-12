package auth

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/enrich"
	"github.com/philippdormann/umago/server/internal/ids"
)

// SessionStore persists admin sessions so a restart does not log the admin out.
type SessionStore struct{ db *database.DB }

// NewSessionStore returns a SessionStore over db.
func NewSessionStore(db *database.DB) *SessionStore { return &SessionStore{db: db} }

// Save records a session token hash bound to the password it was created
// with. userID is "" for the env admin.
func (s *SessionStore) Save(ctx context.Context, tokenHash, passwordHash string, expires time.Time, userID string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions (token_hash, password_hash, expires_at, created_at, user_id) VALUES (?,?,?,?,?)`,
		tokenHash, passwordHash, ids.Format(expires), ids.Now(), userID)
	return err
}

// Lookup returns the password hash, expiry and user id for a token hash.
func (s *SessionStore) Lookup(ctx context.Context, tokenHash string) (passwordHash, userID string, expires time.Time, ok bool, err error) {
	var exp string
	err = s.db.QueryRowContext(ctx, `SELECT password_hash, user_id, expires_at FROM sessions WHERE token_hash = ?`, tokenHash).Scan(&passwordHash, &userID, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", time.Time{}, false, nil
	}
	if err != nil {
		return "", "", time.Time{}, false, err
	}
	expires, _ = ids.Parse(exp)
	return passwordHash, userID, expires, true, nil
}

// Delete removes a session.
func (s *SessionStore) Delete(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}

// Prune removes expired sessions.
func (s *SessionStore) Prune(ctx context.Context, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at < ?`, ids.Format(now))
	if err != nil {
		return err
	}
	_, _ = s.db.ExecContext(ctx, `DELETE FROM pending_logins WHERE expires_at < ?`, ids.Format(now))
	_, _ = s.db.ExecContext(ctx, `DELETE FROM oauth_states WHERE expires_at < ?`, ids.Format(now))
	_, _ = s.db.ExecContext(ctx, `DELETE FROM webauthn_challenges WHERE expires_at < ?`, ids.Format(now))
	return nil
}

// SaveWithMeta records a session with its auth kind and request context.
func (s *SessionStore) SaveWithMeta(ctx context.Context, tokenHash, passwordHash string, expires time.Time, userID, kind, ip, ua string) error {
	if ua != "" && len(ua) > 300 {
		ua = ua[:300]
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions (token_hash, password_hash, expires_at, created_at, user_id, kind, ip, user_agent) VALUES (?,?,?,?,?,?,?,?)`,
		tokenHash, passwordHash, ids.Format(expires), ids.Now(), userID, kind, ip, ua)
	return err
}

// SessionInfo is one stored session for the management UI (never carries
// the token or the password hash). Browser/OS/Device are parsed from the
// user agent with the same rules as visitor analytics; they stay empty
// when the agent is unknown (e.g. sessions stored before agents were
// recorded, other than the caller's own, which the listing request
// describes).
type SessionInfo struct {
	TokenHash string `json:"id"`
	UserID    string `json:"user_id"`
	Kind      string `json:"kind"`
	IP        string `json:"ip,omitempty"`
	UserAgent string `json:"user_agent,omitempty"`
	Browser   string `json:"browser,omitempty"`
	OS        string `json:"os,omitempty"`
	Device    string `json:"device,omitempty"`
	CreatedAt string `json:"created_at"`
	ExpiresAt string `json:"expires_at"`
	Current   bool   `json:"current,omitempty"`
}

// describe fills Browser/OS/Device from the stored user agent.
func (si *SessionInfo) describe() {
	if si.UserAgent == "" {
		return
	}
	ua := enrich.ParseUA(si.UserAgent, 0)
	if ua.Browser == "Other" && ua.OS == "Other" {
		return
	}
	if ua.Browser != "Other" {
		si.Browser = ua.Browser
	}
	if ua.OS != "Other" {
		si.OS = ua.OS
	}
	si.Device = ua.Device
}

// ListForUser returns a user's live sessions, newest first. A current
// session stored without a user agent or IP (before login recorded them)
// is described from current, the meta of the request listing it: that
// request comes from the same browser the session was created in.
func (s *SessionStore) ListForUser(ctx context.Context, userID string, currentHash string, current RequestMeta) ([]SessionInfo, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT token_hash, user_id, kind, ip, user_agent, created_at, expires_at FROM sessions
		WHERE user_id = ? AND expires_at >= ? ORDER BY created_at DESC`, userID, ids.Now())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SessionInfo{}
	for rows.Next() {
		var si SessionInfo
		if err := rows.Scan(&si.TokenHash, &si.UserID, &si.Kind, &si.IP, &si.UserAgent, &si.CreatedAt, &si.ExpiresAt); err != nil {
			return nil, err
		}
		si.Current = currentHash != "" && si.TokenHash == currentHash
		if si.Current && si.UserAgent == "" && current.UserAgent != "" {
			si.UserAgent = current.UserAgent
			if si.IP == "" {
				si.IP = current.IP
			}
		}
		si.describe()
		out = append(out, si)
	}
	return out, rows.Err()
}

// RevokeForUser deletes every session of a user except keepHash ("" = all).
func (s *SessionStore) RevokeForUser(ctx context.Context, userID, keepHash string) error {
	if keepHash == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID)
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND token_hash <> ?`, userID, keepHash)
	return err
}

// --- pending 2FA challenges (DB-backed so any replica can finish) ---

// SavePending stores a pending login challenge keyed by its token hash.
func (s *SessionStore) SavePending(ctx context.Context, tokenHash, userID, passHash string, expires time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO pending_logins (token_hash, user_id, pass_hash, expires_at, created_at) VALUES (?,?,?,?,?)`,
		tokenHash, userID, passHash, ids.Format(expires), ids.Now())
	return err
}

// TakePending consumes a pending challenge, reporting expiry.
func (s *SessionStore) TakePending(ctx context.Context, tokenHash string) (userID, passHash string, exp time.Time, ok bool, err error) {
	var expStr string
	err = s.db.QueryRowContext(ctx, `SELECT user_id, pass_hash, expires_at FROM pending_logins WHERE token_hash = ?`, tokenHash).
		Scan(&userID, &passHash, &expStr)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", time.Time{}, false, nil
	}
	if err != nil {
		return "", "", time.Time{}, false, err
	}
	_, derr := s.db.ExecContext(ctx, `DELETE FROM pending_logins WHERE token_hash = ?`, tokenHash)
	if derr != nil {
		return "", "", time.Time{}, false, derr
	}
	exp, _ = ids.Parse(expStr)
	return userID, passHash, exp, true, nil
}

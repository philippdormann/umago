// Package users manages accounts, teams, site access and TOTP two-factor
// auth. The single env-admin from before still works: it is bootstrapped
// into this table on startup.
package users

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"image/png"
	"strings"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/ids"
	"github.com/philippdormann/umago/server/internal/secret"
	"github.com/pquerna/otp/totp"
	"golang.org/x/crypto/bcrypt"
)

// Roles, strongest first.
const (
	RoleAdmin  = "admin"
	RoleMember = "member"
	RoleViewer = "viewer"
)

// Team roles.
const (
	TeamOwner   = "owner"
	TeamManager = "manager"
	TeamMember  = "member"
	TeamViewer  = "viewer"
)

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

// ErrInvalid wraps validation failures.
var ErrInvalid = errors.New("invalid")

// User is one account (never carries hashes).
type User struct {
	ID          string `json:"id"`
	Username    string `json:"username"`
	Email       string `json:"email,omitempty"`
	Role        string `json:"role"`
	TOTPEnabled bool   `json:"totp_enabled"`
	Disabled    bool   `json:"disabled,omitempty"`
	LastLoginAt string `json:"last_login_at,omitempty"`
	CreatedAt   string `json:"created_at"`
	// FirstWeekday is the user's own first day of the week (0 = Sunday,
	// 6 = Saturday). Nil means the account inherits the system-wide
	// default (settings.KeyFirstWeekday).
	FirstWeekday *int `json:"first_weekday,omitempty"`
}

// Team groups sites and members.
type Team struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	CreatedAt string `json:"created_at"`
}

// Member is one team membership.
type Member struct {
	TeamID   string `json:"team_id"`
	UserID   string `json:"user_id"`
	Username string `json:"username"`
	Role     string `json:"role"`
}

// Store persists users and teams.
type Store struct {
	db *database.DB
	// box seals TOTP secrets at rest when configured. Without a key the
	// previous plaintext storage is kept (reads still open sealed values
	// only when a box is present), so existing deployments do not lose
	// 2FA by upgrading before setting UMAGO_ENCRYPTION_KEY.
	box *secret.Box
}

// New returns a Store.
func New(db *database.DB) *Store { return &Store{db: db} }

// SetBox wires the at-rest encryption box for TOTP secrets.
func (s *Store) SetBox(box *secret.Box) { s.box = box }

// totpSecret reads and unseals a user's stored TOTP secret. Legacy
// plaintext rows return as-is via secret.Open's fallback.
func (s *Store) totpSecret(ctx context.Context, userID string) (string, error) {
	var stored string
	if err := s.db.QueryRowContext(ctx, `SELECT totp_secret FROM users WHERE id = ?`, userID).Scan(&stored); err != nil {
		return "", err
	}
	if stored == "" {
		return "", nil
	}
	return s.box.Open(stored)
}

// SealAllTOTPSecrets encrypts any plaintext TOTP secrets left from
// before an encryption key was configured. Idempotent.
func (s *Store) SealAllTOTPSecrets(ctx context.Context) error {
	if s.box == nil {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, totp_secret FROM users WHERE totp_secret != ''`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type row struct{ id, stored string }
	var pending []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.stored); err != nil {
			return err
		}
		if !secret.Encrypted(r.stored) {
			pending = append(pending, r)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for _, r := range pending {
		sealed, err := s.box.Seal(r.stored)
		if err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE users SET totp_secret = ? WHERE id = ?`, sealed, r.id); err != nil {
			return err
		}
	}
	return nil
}

func validRole(r string) bool { return r == RoleAdmin || r == RoleMember || r == RoleViewer }
func validTeamRole(r string) bool {
	return r == TeamOwner || r == TeamManager || r == TeamMember || r == TeamViewer
}

// HashPassword hashes a password for storage.
func HashPassword(pw string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	return string(b), err
}

// CheckPassword compares a password against its hash.
func CheckPassword(hash, pw string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) == nil
}

// envAdminBootstrappedKey marks that the env admin has been bootstrapped
// once. After that the row is operator-owned: deleting it stays deleted
// (no resurrection on restart) and password changes made in the UI are
// not reverted by the environment values.
const envAdminBootstrappedKey = "env_admin_bootstrapped"

// Bootstrap ensures the env admin exists as a user row, creating it on
// first start only. It never changes an existing row.
func (s *Store) Bootstrap(ctx context.Context, username, password string) error {
	username = strings.TrimSpace(username)
	if username == "" || password == "" {
		return nil
	}
	mark := func() error {
		_, err := s.db.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, 'true')
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, envAdminBootstrappedKey)
		return err
	}
	var marked int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM settings WHERE key = ? AND value = 'true'`, envAdminBootstrappedKey).Scan(&marked); err != nil {
		return err
	}
	if marked > 0 {
		return nil
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE username = ?`, username).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return mark()
	}
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&total); err != nil {
		return err
	}
	if total > 0 {
		// Other accounts exist but the env admin does not: it was
		// deleted before the tombstone existed. Do not resurrect it.
		return mark()
	}
	h, err := HashPassword(password)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO users (id, username, pass_hash, role, created_at) VALUES (?,?,?,?,?)`,
		ids.New("usr"), username, h, RoleAdmin, ids.Now()); err != nil {
		if database.IsUniqueViolation(err) {
			return mark() // a peer replica bootstrapped first
		}
		return err
	}
	return mark()
}

// Create adds a user.
func (s *Store) Create(ctx context.Context, username, password, role string) (User, error) {
	username = strings.TrimSpace(username)
	if username == "" || len(username) > 60 {
		return User{}, fmt.Errorf("%w: username must be 1-60 chars", ErrInvalid)
	}
	if len(password) < 8 {
		return User{}, fmt.Errorf("%w: password must be at least 8 characters", ErrInvalid)
	}
	if !validRole(role) {
		role = RoleViewer
	}
	h, err := HashPassword(password)
	if err != nil {
		return User{}, err
	}
	u := User{ID: ids.New("usr"), Username: username, Role: role, CreatedAt: ids.Now()}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO users (id, username, pass_hash, role, created_at) VALUES (?,?,?,?,?)`,
		u.ID, u.Username, h, u.Role, u.CreatedAt); err != nil {
		if database.IsUniqueViolation(err) {
			return User{}, fmt.Errorf("%w: username is taken", ErrInvalid)
		}
		return User{}, err
	}
	return u, nil
}

const userCols = `id, username, role, totp_enabled, created_at, email, disabled, last_login_at, first_weekday`

func scanUser(row interface{ Scan(...any) error }) (User, error) {
	var u User
	var totp, disabled int
	var firstWeekday sql.NullInt64
	err := row.Scan(&u.ID, &u.Username, &u.Role, &totp, &u.CreatedAt, &u.Email, &disabled, &u.LastLoginAt, &firstWeekday)
	u.TOTPEnabled = totp == 1
	u.Disabled = disabled != 0
	if firstWeekday.Valid {
		v := int(firstWeekday.Int64)
		u.FirstWeekday = &v
	}
	return u, err
}

// SetFirstWeekday sets (or, with nil, clears) a user's own first day of
// the week. Clearing makes the account follow the system-wide default
// again. Valid values are 0 (Sunday) through 6 (Saturday).
func (s *Store) SetFirstWeekday(ctx context.Context, id string, weekday *int) error {
	var v any
	if weekday != nil {
		if *weekday < 0 || *weekday > 6 {
			return fmt.Errorf("%w: first_weekday must be between 0 (Sunday) and 6 (Saturday)", ErrInvalid)
		}
		v = *weekday
	}
	res, err := s.db.ExecContext(ctx, `UPDATE users SET first_weekday = ? WHERE id = ?`, v, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Get returns one user.
func (s *Store) Get(ctx context.Context, id string) (User, error) {
	u, err := scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id))
	if err != nil {
		return User{}, ErrNotFound
	}
	return u, nil
}

// GetByUsername returns one user by name.
func (s *Store) GetByUsername(ctx context.Context, username string) (User, error) {
	u, err := scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE username = ?`, username))
	if err != nil {
		return User{}, ErrNotFound
	}
	return u, nil
}

// PassHash returns the stored password hash for verification.
func (s *Store) PassHash(ctx context.Context, id string) (string, error) {
	var h string
	if err := s.db.QueryRowContext(ctx, `SELECT pass_hash FROM users WHERE id = ?`, id).Scan(&h); err != nil {
		return "", ErrNotFound
	}
	return h, nil
}

// List returns every user.
func (s *Store) List(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+userCols+` FROM users ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// enabledAdminCount counts admins who can actually sign in (a disabled
// admin does not keep the instance administrable).
func (s *Store) enabledAdminCount(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role = ? AND disabled = 0`, RoleAdmin).Scan(&n)
	return n, err
}

// isLastEnabledAdmin reports whether u is the only enabled admin; such an
// account cannot be demoted, disabled or deleted or nobody can administer
// the instance afterwards.
func (s *Store) isLastEnabledAdmin(ctx context.Context, u User) (bool, error) {
	if u.Role != RoleAdmin || u.Disabled {
		return false, nil
	}
	n, err := s.enabledAdminCount(ctx)
	return err == nil && n <= 1, err
}

// SetRole changes a user's global role.
func (s *Store) SetRole(ctx context.Context, id, role string) error {
	if !validRole(role) {
		return fmt.Errorf("%w: unknown role", ErrInvalid)
	}
	u, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if role != RoleAdmin {
		if last, err := s.isLastEnabledAdmin(ctx, u); err != nil {
			return err
		} else if last {
			return fmt.Errorf("%w: cannot demote the last admin; promote another user first", ErrInvalid)
		}
	}
	res, err := s.db.ExecContext(ctx, `UPDATE users SET role = ? WHERE id = ?`, role, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetPassword changes a user's password.
func (s *Store) SetPassword(ctx context.Context, id, password string) error {
	if len(password) < 8 {
		return fmt.Errorf("%w: password must be at least 8 characters", ErrInvalid)
	}
	h, err := HashPassword(password)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE users SET pass_hash = ? WHERE id = ?`, h, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Delete removes a user, their memberships and backup codes. The last
// enabled admin cannot be deleted.
func (s *Store) Delete(ctx context.Context, id string) error {
	u, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if last, err := s.isLastEnabledAdmin(ctx, u); err != nil {
		return err
	} else if last {
		return fmt.Errorf("%w: cannot delete the last admin; promote another user first", ErrInvalid)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DELETE FROM team_members WHERE user_id = ?`,
		`DELETE FROM api_tokens WHERE user_id = ?`,
		`DELETE FROM site_grants WHERE user_id = ?`,
		`DELETE FROM webauthn_credentials WHERE user_id = ?`,
		`DELETE FROM backup_codes WHERE user_id = ?`,
		`DELETE FROM sessions WHERE user_id = ?`,
		`DELETE FROM pending_logins WHERE user_id = ?`,
		`DELETE FROM users WHERE id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ---- teams ----

// CreateTeam adds a team with the caller as owner.
func (s *Store) CreateTeam(ctx context.Context, name, ownerID string) (Team, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 80 {
		return Team{}, fmt.Errorf("%w: name must be 1-80 chars", ErrInvalid)
	}
	t := Team{ID: ids.New("tem"), Name: name, CreatedAt: ids.Now()}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Team{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO teams (id, name, created_at) VALUES (?,?,?)`, t.ID, t.Name, t.CreatedAt); err != nil {
		return Team{}, err
	}
	if ownerID != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO team_members (team_id, user_id, role) VALUES (?,?,?)`, t.ID, ownerID, TeamOwner); err != nil {
			return Team{}, err
		}
	}
	return t, tx.Commit()
}

// ListTeams returns every team.
func (s *Store) ListTeams(ctx context.Context) ([]Team, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, created_at FROM teams ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Team{}
	for rows.Next() {
		var t Team
		if err := rows.Scan(&t.ID, &t.Name, &t.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// GetTeam returns one team.
func (s *Store) GetTeam(ctx context.Context, id string) (Team, error) {
	var t Team
	if err := s.db.QueryRowContext(ctx, `SELECT id, name, created_at FROM teams WHERE id = ?`, id).Scan(&t.ID, &t.Name, &t.CreatedAt); err != nil {
		return Team{}, ErrNotFound
	}
	return t, nil
}

// RenameTeam renames a team.
func (s *Store) RenameTeam(ctx context.Context, id, name string) error {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 80 {
		return fmt.Errorf("%w: name must be 1-80 chars", ErrInvalid)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE teams SET name = ? WHERE id = ?`, name, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteTeam removes a team, its memberships, and unassigns its sites.
func (s *Store) DeleteTeam(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM team_members WHERE team_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sites SET owner_team_id = '' WHERE owner_team_id = ?`, id); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM teams WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

// Members lists a team's memberships.
func (s *Store) Members(ctx context.Context, teamID string) ([]Member, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT m.team_id, m.user_id, u.username, m.role FROM team_members m
		JOIN users u ON u.id = m.user_id WHERE m.team_id = ? ORDER BY u.username`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Member{}
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.TeamID, &m.UserID, &m.Username, &m.Role); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// AddMember adds a user to a team, or changes their team role when they
// are already a member. The last owner cannot be demoted.
func (s *Store) AddMember(ctx context.Context, teamID, userID, role string) error {
	if !validTeamRole(role) {
		role = TeamMember
	}
	if _, err := s.Get(ctx, userID); err != nil {
		return err
	}
	if existing, err := s.TeamRole(ctx, teamID, userID); err == nil && existing == TeamOwner && role != TeamOwner {
		var n int
		_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM team_members WHERE team_id = ? AND role = 'owner'`, teamID).Scan(&n)
		if n <= 1 {
			return fmt.Errorf("%w: cannot demote the last owner of this team; promote another member first", ErrInvalid)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO team_members (team_id, user_id, role) VALUES (?,?,?)
		ON CONFLICT(team_id, user_id) DO UPDATE SET role = excluded.role`, teamID, userID, role); err != nil {
		return err
	}
	return nil
}

// RemoveMember removes a user from a team. The last owner stays.
func (s *Store) RemoveMember(ctx context.Context, teamID, userID string) error {
	var role string
	err := s.db.QueryRowContext(ctx, `SELECT role FROM team_members WHERE team_id = ? AND user_id = ?`, teamID, userID).Scan(&role)
	if err != nil {
		return ErrNotFound
	}
	if role == TeamOwner {
		var n int
		_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM team_members WHERE team_id = ? AND role = 'owner'`, teamID).Scan(&n)
		if n <= 1 {
			return fmt.Errorf("%w: cannot remove the last owner", ErrInvalid)
		}
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM team_members WHERE team_id = ? AND user_id = ?`, teamID, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// TeamRole returns a user's role in a team, or "" when not a member.
func (s *Store) TeamRole(ctx context.Context, teamID, userID string) (string, error) {
	var role string
	err := s.db.QueryRowContext(ctx, `SELECT role FROM team_members WHERE team_id = ? AND user_id = ?`, teamID, userID).Scan(&role)
	if err != nil {
		return "", nil
	}
	return role, nil
}

// ---- site access ----

// SiteAccess reports whether a user may read or write a site. Precedence:
// global admin, then a direct per-site grant, then the owning team's
// role, then (for unowned sites) the signed-in default.
func (s *Store) SiteAccess(ctx context.Context, userID, globalRole, siteID string) (read, write bool, err error) {
	if globalRole == RoleAdmin {
		return true, true, nil
	}
	if userID != "" {
		grant, gerr := s.GrantRole(ctx, siteID, userID)
		if gerr != nil {
			return false, false, gerr
		}
		switch grant {
		case GrantRead:
			return true, false, nil
		case GrantWrite, GrantAdmin:
			return true, true, nil
		}
	}
	var team string
	if err := s.db.QueryRowContext(ctx, `SELECT owner_team_id FROM sites WHERE id = ?`, siteID).Scan(&team); err != nil {
		return false, false, ErrNotFound
	}
	if team == "" {
		return true, globalRole == RoleMember, nil
	}
	role, err := s.TeamRole(ctx, team, userID)
	if err != nil || role == "" {
		return false, false, err
	}
	if role == TeamViewer {
		return true, false, nil
	}
	return true, true, nil
}

// ---- TOTP ----

// TOTPSetup starts enrollment, returning the secret and otpauth URL for the
// QR code. Confirm with a code to enable.
func (s *Store) TOTPSetup(ctx context.Context, userID, username string) (secret, url, qr string, err error) {
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "Umago", AccountName: username})
	if err != nil {
		return "", "", "", err
	}
	stored, err := s.box.Seal(key.Secret())
	if err != nil {
		return "", "", "", err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE users SET totp_secret = ? WHERE id = ?`, stored, userID); err != nil {
		return "", "", "", err
	}
	img, err := key.Image(256, 256)
	if err != nil {
		return "", "", "", err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return "", "", "", err
	}
	qr = "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
	return key.Secret(), key.URL(), qr, nil
}

// TOTPConfirm enables 2FA after a valid code, minting backup codes.
func (s *Store) TOTPConfirm(ctx context.Context, userID, code string) ([]string, error) {
	secretVal, err := s.totpSecret(ctx, userID)
	if err != nil || secretVal == "" {
		return nil, fmt.Errorf("%w: no 2FA setup in progress", ErrInvalid)
	}
	if !totp.Validate(code, secretVal) {
		return nil, fmt.Errorf("%w: wrong code", ErrInvalid)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE users SET totp_enabled = 1 WHERE id = ?`, userID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM backup_codes WHERE user_id = ?`, userID); err != nil {
		return nil, err
	}
	codes := make([]string, 0, 10)
	for range 10 {
		var b [5]byte
		if _, err := rand.Read(b[:]); err != nil {
			return nil, err
		}
		code := hex.EncodeToString(b[:])
		// Backup codes carry only 40 bits, so a bare SHA-256 would be
		// offline-brute-forceable from a database dump; bcrypt makes
		// that cost prohibitive. Legacy SHA-256 rows still verify below.
		hash, err := bcrypt.GenerateFromPassword([]byte(code), bcrypt.DefaultCost)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO backup_codes (id, user_id, code_hash, created_at) VALUES (?,?,?,?)`,
			ids.New("bcp"), userID, string(hash), ids.Now()); err != nil {
			return nil, err
		}
		codes = append(codes, code)
	}
	return codes, tx.Commit()
}

// TOTPDisable turns 2FA off and burns the secret and codes.
func (s *Store) TOTPDisable(ctx context.Context, userID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE users SET totp_secret = '', totp_enabled = 0 WHERE id = ?`, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM backup_codes WHERE user_id = ?`, userID); err != nil {
		return err
	}
	return tx.Commit()
}

// TOTPVerify checks a code or an unused backup code (which it consumes).
func (s *Store) TOTPVerify(ctx context.Context, userID, code string) bool {
	code = strings.TrimSpace(strings.ReplaceAll(code, " ", ""))
	if code == "" {
		return false
	}
	secretVal, err := s.totpSecret(ctx, userID)
	if err != nil {
		return false
	}
	var enabled int
	if err := s.db.QueryRowContext(ctx, `SELECT totp_enabled FROM users WHERE id = ?`, userID).Scan(&enabled); err != nil || enabled != 1 {
		return false
	}
	if secretVal != "" && totp.Validate(code, secretVal) {
		return true
	}
	sum := sha256.Sum256([]byte(code))
	target := hex.EncodeToString(sum[:])
	// Backup codes compare per-row in Go; the per-user table is tiny
	// (10 rows), so a bcrypt compare per row on this rare path is fine.
	// Rows minted before bcrypt hashing hold a bare SHA-256 hex digest.
	rows, err := s.db.QueryContext(ctx, `SELECT id, code_hash FROM backup_codes WHERE user_id = ? AND used = 0`, userID)
	if err != nil {
		return false
	}
	defer rows.Close()
	matched := ""
	for rows.Next() {
		var rid, hash string
		if err := rows.Scan(&rid, &hash); err != nil {
			continue
		}
		if matched != "" {
			continue
		}
		if strings.HasPrefix(hash, "$2") {
			if bcrypt.CompareHashAndPassword([]byte(hash), []byte(code)) == nil {
				matched = rid
			}
			continue
		}
		if subtle.ConstantTimeCompare([]byte(hash), []byte(target)) == 1 {
			matched = rid
		}
	}
	rows.Close()
	if matched != "" {
		_, _ = s.db.ExecContext(ctx, `UPDATE backup_codes SET used = 1 WHERE id = ?`, matched)
		return true
	}
	return false
}

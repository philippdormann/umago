package users

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/ids"
)

// ---- extra profile fields (email, OIDC identity, disabled) ----

// userCols2 lists the identity columns added after the initial schema.
const userCols2 = `email, oidc_issuer, oidc_sub, disabled, last_login_at`

// GetByOIDC returns the user linked to an IdP subject, if any.
func (s *Store) GetByOIDC(ctx context.Context, issuer, sub string) (User, bool) {
	var u User
	var disabled int
	err := s.db.QueryRowContext(ctx, `SELECT id, username, role, email, disabled FROM users WHERE oidc_issuer = ? AND oidc_sub = ? AND oidc_sub <> ''`,
		issuer, sub).Scan(&u.ID, &u.Username, &u.Role, &u.Email, &disabled)
	if err != nil {
		return User{}, false
	}
	u.Disabled = disabled != 0
	return u, true
}

// FindOrCreateOIDC resolves an OIDC login to a local account. An existing
// link wins; otherwise a user with the same verified email is linked;
// otherwise a new account is created when autoCreate is set (username
// derived from the email/name and de-duplicated). The returned bool
// reports creation. An unverified email claim never links (or fills) an
// existing account: on IdPs where users can self-assert an email, that
// would hand the victim's local account to whoever claims their address.
func (s *Store) FindOrCreateOIDC(ctx context.Context, issuer, sub, email string, emailVerified bool, name, defaultRole string, autoCreate bool) (User, bool, error) {
	if u, ok := s.GetByOIDC(ctx, issuer, sub); ok {
		// Keep the profile fresh without stealing an updated role: only
		// fill a blank email, and only from a verified claim.
		if u.Email == "" && email != "" && emailVerified {
			_, _ = s.db.ExecContext(ctx, `UPDATE users SET email = ? WHERE id = ?`, email, u.ID)
			u.Email = email
		}
		return u, false, nil
	}
	if !emailVerified {
		email = ""
	}
	if email != "" {
		var u User
		var disabled int
		err := s.db.QueryRowContext(ctx, `SELECT id, username, role, email, disabled FROM users WHERE email = ?`, email).
			Scan(&u.ID, &u.Username, &u.Role, &u.Email, &disabled)
		if err == nil {
			u.Disabled = disabled != 0
			if _, err := s.db.ExecContext(ctx, `UPDATE users SET oidc_issuer = ?, oidc_sub = ? WHERE id = ?`, issuer, sub, u.ID); err != nil {
				return User{}, false, err
			}
			return u, false, nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return User{}, false, err
		}
	}
	if !autoCreate {
		return User{}, false, fmt.Errorf("%w: no account linked to this identity", ErrNotFound)
	}
	base := usernameFrom(email, name)
	username := base
	for i := 2; i < 100; i++ {
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE username = ?`, username).Scan(&n); err != nil {
			return User{}, false, err
		}
		if n == 0 {
			break
		}
		username = fmt.Sprintf("%s%d", base, i)
	}
	if !validRole(defaultRole) {
		defaultRole = RoleViewer
	}
	// OIDC-only accounts get an unusable random password hash; they log in
	// through the IdP (or set a password later via an admin).
	randomPW, err := HashPassword(ids.Random(32))
	if err != nil {
		return User{}, false, err
	}
	u := User{ID: ids.New("usr"), Username: username, Role: defaultRole, Email: email, CreatedAt: ids.Now()}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO users (id, username, pass_hash, role, email, oidc_issuer, oidc_sub, created_at)
		VALUES (?,?,?,?,?,?,?,?)`, u.ID, u.Username, randomPW, u.Role, email, issuer, sub, u.CreatedAt); err != nil {
		if database.IsUniqueViolation(err) {
			// Lost a race with a concurrent first login: resolve again.
			if existing, ok := s.GetByOIDC(ctx, issuer, sub); ok {
				return existing, false, nil
			}
		}
		return User{}, false, err
	}
	return u, true, nil
}

func usernameFrom(email, name string) string {
	raw := email
	if i := strings.Index(raw, "@"); i > 0 {
		raw = raw[:i]
	}
	if raw == "" {
		raw = name
	}
	var b strings.Builder
	for _, r := range strings.ToLower(raw) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	out := strings.Trim(b.String(), "._-")
	if out == "" {
		out = "user"
	}
	if len(out) > 60 {
		out = out[:60]
	}
	return out
}

// SetDisabled enables or disables an account. Disabled users cannot log
// in by any method and their sessions stop resolving.
func (s *Store) SetDisabled(ctx context.Context, id string, disabled bool) error {
	if disabled {
		u, err := s.Get(ctx, id)
		if err != nil {
			return err
		}
		if last, err := s.isLastEnabledAdmin(ctx, u); err != nil {
			return err
		} else if last {
			return fmt.Errorf("%w: cannot disable the last admin; promote another user first", ErrInvalid)
		}
	}
	v := 0
	if disabled {
		v = 1
	}
	res, err := s.db.ExecContext(ctx, `UPDATE users SET disabled = ? WHERE id = ?`, v, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// TouchLogin stamps last_login_at.
func (s *Store) TouchLogin(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET last_login_at = ? WHERE id = ?`, ids.Now(), id)
	return err
}

// EnsureTeamMembership adds userID to the (created if needed) team named
// exactly teamName with the given role, without demoting an owner/manager.
func (s *Store) EnsureTeamMembership(ctx context.Context, teamName, userID, role string) error {
	teamName = strings.TrimSpace(teamName)
	if teamName == "" || userID == "" {
		return nil
	}
	var teamID string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM teams WHERE name = ?`, teamName).Scan(&teamID)
	if errors.Is(err, sql.ErrNoRows) {
		_, cerr := s.CreateTeam(ctx, teamName, userID)
		if cerr != nil {
			return cerr
		}
		return nil
	}
	if err != nil {
		return err
	}
	existing, err := s.TeamRole(ctx, teamID, userID)
	if err != nil || existing != "" {
		return err
	}
	if !validTeamRole(role) {
		role = TeamMember
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO team_members (team_id, user_id, role) VALUES (?,?,?)
		ON CONFLICT(team_id, user_id) DO NOTHING`, teamID, userID, role)
	return err
}

// ---- per-site grants ----

// Grant roles for direct per-site access.
const (
	GrantRead  = "read"
	GrantWrite = "write"
	GrantAdmin = "admin"
)

func validGrantRole(r string) bool { return r == GrantRead || r == GrantWrite || r == GrantAdmin }

// Grant is one direct per-user site permission.
type Grant struct {
	SiteID    string `json:"site_id"`
	UserID    string `json:"user_id"`
	Username  string `json:"username,omitempty"`
	Role      string `json:"role"`
	CreatedAt string `json:"created_at"`
	CreatedBy string `json:"created_by,omitempty"`
}

// ListGrants returns a site's direct grants.
func (s *Store) ListGrants(ctx context.Context, siteID string) ([]Grant, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT g.site_id, g.user_id, u.username, g.role, g.created_at, g.created_by
		FROM site_grants g JOIN users u ON u.id = g.user_id WHERE g.site_id = ? ORDER BY u.username`, siteID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Grant{}
	for rows.Next() {
		var g Grant
		if err := rows.Scan(&g.SiteID, &g.UserID, &g.Username, &g.Role, &g.CreatedAt, &g.CreatedBy); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// GrantRole returns a user's direct grant role on a site, or "".
func (s *Store) GrantRole(ctx context.Context, siteID, userID string) (string, error) {
	var role string
	err := s.db.QueryRowContext(ctx, `SELECT role FROM site_grants WHERE site_id = ? AND user_id = ?`, siteID, userID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return role, err
}

// SetGrant creates or replaces a direct grant.
func (s *Store) SetGrant(ctx context.Context, siteID, userID, role, createdBy string) (Grant, error) {
	if !validGrantRole(role) {
		return Grant{}, fmt.Errorf("%w: grant role must be read, write or admin", ErrInvalid)
	}
	if _, err := s.Get(ctx, userID); err != nil {
		return Grant{}, err
	}
	now := ids.Now()
	_, err := s.db.ExecContext(ctx, `INSERT INTO site_grants (site_id, user_id, role, created_at, created_by) VALUES (?,?,?,?,?)
		ON CONFLICT(site_id, user_id) DO UPDATE SET role = excluded.role, created_by = excluded.created_by`,
		siteID, userID, role, now, createdBy)
	if err != nil {
		return Grant{}, err
	}
	return Grant{SiteID: siteID, UserID: userID, Role: role, CreatedAt: now, CreatedBy: createdBy}, nil
}

// DeleteGrant removes a direct grant.
func (s *Store) DeleteGrant(ctx context.Context, siteID, userID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM site_grants WHERE site_id = ? AND user_id = ?`, siteID, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Permissions returns the named permissions a global role grants. Site
// grants and team roles refine these per site (see SiteAccess); this list
// is the coarse capability set clients use to decide what to show.
func Permissions(role string) []string {
	switch role {
	case RoleAdmin:
		return []string{"sites.read", "sites.write", "sites.delete", "settings.read", "settings.write",
			"users.manage", "teams.manage", "tokens.manage", "keys.manage", "shares.manage",
			"grants.manage", "audit.read", "goals.manage", "anomalies.manage", "notifications.manage",
			"imports.run", "export.run", "metrics.read"}
	case RoleMember:
		return []string{"sites.read", "sites.write", "shares.manage", "goals.manage",
			"anomalies.manage", "notifications.manage", "metrics.read"}
	default:
		return []string{"sites.read"}
	}
}

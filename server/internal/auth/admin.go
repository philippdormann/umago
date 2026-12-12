// Package auth guards the admin UI and API with a login: either the single
// username/password from the environment, or accounts in the users table
// (which the env admin is bootstrapped into) with roles and TOTP 2FA.
package auth

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/philippdormann/umago/server/internal/ids"
	"github.com/philippdormann/umago/server/internal/users"
)

// SessionCookie is the name of the admin session cookie.
const SessionCookie = "umago_session"

// SessionTTL is how long an admin login lasts.
const SessionTTL = 30 * 24 * time.Hour

// sessionCacheTTL bounds how long a cached session identity is trusted
// without revalidating against the store. Revocation, disabling, role
// changes and password changes made on another replica therefore take
// effect here within this window instead of at the 30-day expiry.
const sessionCacheTTL = time.Minute

// pendingTTL is how long a 2FA challenge stays valid.
const pendingTTL = 5 * time.Minute

// RequestMeta records where a session was created (client IP and user
// agent) so the sessions UI can name the device. The IP is resolved by
// the caller (the API layer knows whether proxy headers are trusted).
type RequestMeta struct {
	IP        string
	UserAgent string
}

// MetaFromRequest builds RequestMeta for a login request.
func MetaFromRequest(r *http.Request, ip string) RequestMeta {
	if r == nil {
		return RequestMeta{IP: ip}
	}
	return RequestMeta{IP: ip, UserAgent: r.UserAgent()}
}

// Session is who a request acts as.
type Session struct {
	UserID   string
	Username string
	Role     string
	// EnvAdmin is the legacy environment login (full admin, no user row).
	EnvAdmin bool
}

type cachedSession struct {
	exp      time.Time
	checked  time.Time // last passed through the store (or minted here)
	userID   string
	username string
	role     string
	envAdmin bool
}

type pendingLogin struct {
	userID string
	pwHash string
	exp    time.Time
}

// Admin guards /admin and the admin endpoints. When Enabled is false
// everything is open (only sensible behind your own proxy or VPN).
//
// Sessions are kept in memory and, when a SessionStore is set, in the database so
// they survive restarts. A session is only valid for the password it was
// created with, so changing the password logs everyone out.
type Admin struct {
	username string
	password string // stored hashed
	enabled  bool
	store    *SessionStore
	users    *users.Store

	// secureCookies pins the cookie Secure attribute when secureCookiesSet.
	secureCookies    bool
	secureCookiesSet bool

	mu       sync.Mutex
	sessions map[string]cachedSession
	pending  map[string]pendingLogin
	now      func() time.Time
	limiter  *loginLimiter
}

// dummyPasswordHash is compared against when a username does not exist so a
// miss costs the same bcrypt work as a wrong password (no user enumeration
// by timing). It is a bcrypt hash of a fixed throwaway string.
const dummyPasswordHash = "$2a$10$g7iG7M3M5fPQLTBdZ8tYbOUxdNMet3RSbS6IYWJIq0p1LF6nCZH/m"

// NewAdmin returns an Admin; it is enabled only when both values are non-empty.
func NewAdmin(username, password string, store *SessionStore) *Admin {
	a := &Admin{sessions: map[string]cachedSession{}, pending: map[string]pendingLogin{}, now: time.Now, store: store}
	a.limiter = newLoginLimiter(func() time.Time { return a.now() })
	if store != nil && store.db != nil {
		a.limiter.db = store.db
	}
	if username != "" && password != "" {
		a.enabled = true
		a.username = username
		a.password = Hash(password)
	}
	return a
}

// SetUsers wires the accounts table. With it set, logins go through users
// (with roles and 2FA); without it, only the env login works.
func (a *Admin) SetUsers(us *users.Store) { a.users = us }

// SetSecureCookies pins the Secure attribute of the session cookie. Without
// it the cookie is Secure only when the request arrived over HTTPS (TLS or
// X-Forwarded-Proto from a trusted proxy).
func (a *Admin) SetSecureCookies(secure, set bool) {
	a.secureCookies, a.secureCookiesSet = secure, set
}

// Enabled reports whether admin authentication is configured.
func (a *Admin) Enabled() bool { return a != nil && a.enabled }

// Check verifies a username/password pair in constant time.
func (a *Admin) Check(username, password string) bool {
	if !a.Enabled() {
		return false
	}
	u := subtle.ConstantTimeCompare([]byte(Hash(username)), []byte(Hash(a.username))) == 1
	p := subtle.ConstantTimeCompare([]byte(Hash(password)), []byte(a.password)) == 1
	return u && p
}

// loginKey normalizes an account name into a limiter key.
func loginKey(username string) string { return strings.ToLower(strings.TrimSpace(username)) }

// checkUser verifies a username/password against the accounts table under the
// login rate limiter. It returns the user and their password hash on success.
func (a *Admin) checkUser(ctx context.Context, username, password string) (users.User, string, bool) {
	key := loginKey(username)
	if !a.limiter.Allow(key) {
		return users.User{}, "", false
	}
	u, err := a.users.GetByUsername(ctx, username)
	if err != nil || u.Disabled {
		users.CheckPassword(dummyPasswordHash, password)
		a.limiter.Fail(key)
		return users.User{}, "", false
	}
	h, err := a.users.PassHash(ctx, u.ID)
	if err != nil || !users.CheckPassword(h, password) {
		a.limiter.Fail(key)
		return users.User{}, "", false
	}
	a.limiter.Reset(key)
	return u, h, true
}

// Login creates a session and returns its raw token. With accounts wired,
// users who enrolled in 2FA are refused here and must use StartLogin.
func (a *Admin) Login(ctx context.Context, username, password string, meta RequestMeta) (string, bool) {
	if a.users != nil {
		u, h, ok := a.checkUser(ctx, username, password)
		if !ok || u.TOTPEnabled {
			return "", false
		}
		return a.newSession(ctx, u.ID, h, u.Username, u.Role, false, "password", meta), true
	}
	if !a.Check(username, password) {
		return "", false
	}
	return a.newSession(ctx, "", a.password, a.username, users.RoleAdmin, true, "password", meta), true
}

// StartLogin verifies credentials. It returns a session token directly, or
// a pending challenge when the account uses 2FA.
func (a *Admin) StartLogin(ctx context.Context, username, password string, meta RequestMeta) (tok string, need2FA bool, ok bool) {
	if a.users == nil {
		tok, ok := a.Login(ctx, username, password, meta)
		return tok, false, ok
	}
	u, h, ok := a.checkUser(ctx, username, password)
	if !ok {
		return "", false, false
	}
	if !u.TOTPEnabled {
		return a.newSession(ctx, u.ID, h, u.Username, u.Role, false, "password", meta), false, true
	}
	p := "umago_2fa_" + ids.Random(20)
	exp := a.now().Add(pendingTTL)
	if a.store != nil {
		// DB-backed so the verify call can land on any replica.
		_ = a.store.SavePending(ctx, Hash(p), u.ID, h, exp)
	} else {
		a.mu.Lock()
		a.pending[p] = pendingLogin{userID: u.ID, pwHash: h, exp: exp}
		a.mu.Unlock()
	}
	return p, true, true
}

// FinishLogin redeems a 2FA challenge with a TOTP or backup code.
func (a *Admin) FinishLogin(ctx context.Context, pending, code string, meta RequestMeta) (string, bool) {
	var p pendingLogin
	found := false
	if a.store != nil {
		uid, pwHash, exp, ok, err := a.store.TakePending(ctx, Hash(pending))
		if err == nil && ok {
			p, found = pendingLogin{userID: uid, pwHash: pwHash, exp: exp}, true
		}
	}
	if !found {
		a.mu.Lock()
		p, found = a.pending[pending]
		if found {
			delete(a.pending, pending)
		}
		a.mu.Unlock()
	}
	if !found || a.now().After(p.exp) {
		return "", false
	}
	u, err := a.users.Get(ctx, p.userID)
	if err != nil {
		return "", false
	}
	key := "2fa:" + u.ID
	if !a.limiter.Allow(key) {
		return "", false
	}
	if !a.users.TOTPVerify(ctx, u.ID, code) {
		a.limiter.Fail(key)
		return "", false
	}
	a.limiter.Reset(key)
	return a.newSession(ctx, u.ID, p.pwHash, u.Username, u.Role, false, "password", meta), true
}

func (a *Admin) newSession(ctx context.Context, userID, pwHash, username, role string, envAdmin bool, kind string, meta RequestMeta) string {
	tok := "umago_sess_" + ids.Random(20)
	exp := a.now().Add(SessionTTL)
	a.mu.Lock()
	a.sessions[Hash(tok)] = cachedSession{exp: exp, checked: a.now(), userID: userID, username: username, role: role, envAdmin: envAdmin}
	a.mu.Unlock()
	if a.store != nil {
		_ = a.store.SaveWithMeta(ctx, Hash(tok), pwHash, exp, userID, kind, meta.IP, meta.UserAgent)
	}
	if userID != "" && a.users != nil {
		_ = a.users.TouchLogin(ctx, userID)
	}
	return tok
}

// NewSessionForUser mints a session for an already-authenticated user
// (OIDC or passkey login). kind records how they authenticated; meta
// records where the login happened, for the sessions UI.
func (a *Admin) NewSessionForUser(ctx context.Context, userID, kind string, meta RequestMeta) (string, bool) {
	if a.users == nil || userID == "" {
		return "", false
	}
	u, err := a.users.Get(ctx, userID)
	if err != nil || u.Disabled {
		return "", false
	}
	h, err := a.users.PassHash(ctx, userID)
	if err != nil {
		return "", false
	}
	return a.newSession(ctx, u.ID, h, u.Username, u.Role, false, kind, meta), true
}

// SessionsForUser lists a user's stored sessions; currentHash is the
// caller's own token hash ("" when unknown) and currentMeta describes
// the caller's current session when it was stored without one.
func (a *Admin) SessionsForUser(ctx context.Context, userID, currentHash string, currentMeta RequestMeta) ([]SessionInfo, error) {
	if a.store == nil {
		return []SessionInfo{}, nil
	}
	return a.store.ListForUser(ctx, userID, currentHash, currentMeta)
}

// RevokeUserSessions drops every session for userID across this replica's
// cache and the shared store. Other replicas revalidate cached sessions
// against the store at least every sessionCacheTTL, so a revoked row
// fails lookup there within that window.
func (a *Admin) RevokeUserSessions(ctx context.Context, userID, keepToken string) error {
	keepHash := ""
	if keepToken != "" {
		keepHash = Hash(keepToken)
	}
	a.mu.Lock()
	for h, cs := range a.sessions {
		if cs.userID == userID && h != keepHash {
			delete(a.sessions, h)
		}
	}
	a.mu.Unlock()
	if a.store != nil {
		return a.store.RevokeForUser(ctx, userID, keepHash)
	}
	return nil
}

// Store exposes the session store for handlers that need raw access.
func (a *Admin) Store() *SessionStore { return a.store }

// RevokeTokenHash revokes the session with the given stored hash when it
// belongs to userID ("" userID matches env-admin sessions).
func (a *Admin) RevokeTokenHash(ctx context.Context, userID, tokenHash string) bool {
	if a.store == nil {
		return false
	}
	_, owner, _, found, err := a.store.Lookup(ctx, tokenHash)
	if err != nil || !found || owner != userID {
		return false
	}
	a.mu.Lock()
	delete(a.sessions, tokenHash)
	a.mu.Unlock()
	_ = a.store.Delete(ctx, tokenHash)
	return true
}

// Logout revokes a session token.
func (a *Admin) Logout(ctx context.Context, token string) {
	a.mu.Lock()
	delete(a.sessions, Hash(token))
	a.mu.Unlock()
	if a.store != nil {
		_ = a.store.Delete(ctx, Hash(token))
	}
}

// Identity resolves a raw session token to who it acts as.
func (a *Admin) Identity(ctx context.Context, token string) (Session, bool) {
	if token == "" {
		return Session{}, false
	}
	h := Hash(token)
	a.mu.Lock()
	cached, ok := a.sessions[h]
	a.mu.Unlock()
	if ok && a.store != nil && (cached.checked.IsZero() || a.now().Sub(cached.checked) > sessionCacheTTL) {
		// Stale cache entry: fall through to the store so revocation,
		// disable, role and password changes made elsewhere apply here.
		ok = false
	}
	if !ok && a.store != nil {
		pw, userID, storedExp, found, err := a.store.Lookup(ctx, h)
		if err != nil || !found {
			a.mu.Lock()
			delete(a.sessions, h)
			a.mu.Unlock()
			return Session{}, false
		}
		cached = cachedSession{exp: storedExp, checked: a.now(), userID: userID, envAdmin: userID == ""}
		if userID == "" {
			if !Equal(pw, a.password) {
				return Session{}, false
			}
			cached.username, cached.role, cached.envAdmin = a.username, users.RoleAdmin, true
		} else {
			if a.users == nil {
				return Session{}, false
			}
			u, err := a.users.Get(ctx, userID)
			if err != nil || u.Disabled {
				return Session{}, false
			}
			cur, err := a.users.PassHash(ctx, userID)
			if err != nil || !Equal(pw, cur) {
				return Session{}, false
			}
			cached.username, cached.role = u.Username, u.Role
		}
		a.mu.Lock()
		a.sessions[h] = cached
		a.mu.Unlock()
		ok = true
	}
	if !ok {
		return Session{}, false
	}
	if a.now().After(cached.exp) {
		a.mu.Lock()
		delete(a.sessions, h)
		a.mu.Unlock()
		return Session{}, false
	}
	return Session{UserID: cached.userID, Username: cached.username, Role: cached.role, EnvAdmin: cached.envAdmin}, true
}

// Authorized reports whether r carries a valid session cookie or HTTP Basic
// credentials. Always true when auth is not enabled.
func (a *Admin) Authorized(r *http.Request) bool {
	_, ok := a.RequestIdentity(r)
	return ok
}

// RequestIdentity resolves who r acts as: session cookie first, then HTTP
// Basic. Basic auth cannot satisfy 2FA, so TOTP users must use sessions.
func (a *Admin) RequestIdentity(r *http.Request) (Session, bool) {
	if !a.Enabled() {
		return Session{Role: users.RoleAdmin, EnvAdmin: true}, true
	}
	if c, err := r.Cookie(SessionCookie); err == nil {
		if s, ok := a.Identity(r.Context(), c.Value); ok {
			return s, true
		}
	}
	if u, p, ok := r.BasicAuth(); ok {
		// Basic credentials get the same login limiter as the form login;
		// without it this path allowed unlimited guessing on every
		// adminAuth endpoint (the env-admin compare is fast SHA-256).
		key := loginKey(u)
		if !a.limiter.Allow(key) {
			return Session{}, false
		}
		if a.users != nil {
			usr, err := a.users.GetByUsername(r.Context(), u)
			if err != nil {
				users.CheckPassword(dummyPasswordHash, p)
				a.limiter.Fail(key)
				return Session{}, false
			}
			h, err := a.users.PassHash(r.Context(), usr.ID)
			if err != nil || !users.CheckPassword(h, p) || usr.TOTPEnabled || usr.Disabled {
				a.limiter.Fail(key)
				return Session{}, false
			}
			a.limiter.Reset(key)
			return Session{UserID: usr.ID, Username: usr.Username, Role: usr.Role}, true
		}
		if a.Check(u, p) {
			a.limiter.Reset(key)
			return Session{UserID: "", Username: a.username, Role: users.RoleAdmin, EnvAdmin: true}, true
		}
		a.limiter.Fail(key)
	}
	return Session{}, false
}

// SetCookie writes the session cookie for token onto w.
func (a *Admin) SetCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name: SessionCookie, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: a.cookieSecure(r), MaxAge: int(SessionTTL.Seconds()),
	})
}

// ClearCookie removes the session cookie.
func (a *Admin) ClearCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: "", Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: a.cookieSecure(r), MaxAge: -1})
}

func (a *Admin) cookieSecure(r *http.Request) bool {
	if a.secureCookiesSet {
		return a.secureCookies
	}
	return isHTTPS(r)
}

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// Hash returns the hex SHA-256 of s.
func Hash(s string) string { return ids.Hash(s) }

// Equal compares two hashes in constant time.
func Equal(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

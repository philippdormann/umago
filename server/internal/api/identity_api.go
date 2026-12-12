package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/philippdormann/umago/server/internal/auth"
	"github.com/philippdormann/umago/server/internal/ids"
	"github.com/philippdormann/umago/server/internal/oidc"
	"github.com/philippdormann/umago/server/internal/passkeys"
	"github.com/philippdormann/umago/server/internal/users"
)

// ---- provider discovery ----

func (s *Server) authProviders(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	oidcOn := s.oidcClient(r) != nil
	writeJSON(w, http.StatusOK, map[string]any{
		"auth_required": s.Admin.Enabled(),
		"oidc":          map[string]any{"enabled": oidcOn},
		"webauthn":      map[string]any{"enabled": s.Passkeys != nil || s.WebAuthnAvailable(r)},
	})
}

// ---- passkeys ----

func (s *Server) WebAuthnAvailable(r *http.Request) bool {
	_, err := s.passkeyStore(r)
	return err == nil
}

func requestOrigin(r *http.Request, trustProxy bool) string {
	scheme := "http"
	if r.TLS != nil || (trustProxy && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")) {
		scheme = "https"
	}
	host := r.Host
	if trustProxy {
		if h := r.Header.Get("X-Forwarded-Host"); h != "" {
			host = h
		}
	}
	return scheme + "://" + host
}

func hostOnly(hostport string) string {
	if i := strings.LastIndex(hostport, ":"); i > 0 && !strings.Contains(hostport[:i], "]") {
		return hostport[:i]
	}
	return hostport
}

func (s *Server) passkeyStore(r *http.Request) (*passkeys.Store, error) {
	if s.Passkeys != nil {
		return s.Passkeys, nil
	}
	if s.DB == nil {
		return nil, fmt.Errorf("passkeys unavailable")
	}
	origin := requestOrigin(r, s.TrustProxy)
	if s.BaseURL != "" {
		origin = s.BaseURL
	}
	origins := s.WebAuthnOrigins
	if len(origins) == 0 {
		origins = []string{origin}
	}
	rpID := s.WebAuthnRPID
	if rpID == "" {
		if u, err := url.Parse(origin); err == nil {
			rpID = u.Hostname()
		}
	}
	rpName := s.WebAuthnRPName
	if rpName == "" {
		rpName = "Umago"
	}
	return passkeys.New(s.DB, rpID, rpName, origins)
}

func (s *Server) webauthnRegisterBegin(w http.ResponseWriter, r *http.Request) {
	id, ok := s.identify(r)
	if !ok || id.userID == "" {
		writeError(w, http.StatusUnauthorized, "login_required", "sign in to Umago")
		return
	}
	store, err := s.passkeyStore(r)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "passkeys are unavailable")
		return
	}
	sessionID, options, err := store.BeginRegistration(r.Context(), id.userID, id.username)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session_id": sessionID, "options": json.RawMessage(options)})
}

func (s *Server) webauthnRegisterFinish(w http.ResponseWriter, r *http.Request) {
	id, ok := s.identify(r)
	if !ok || id.userID == "" {
		writeError(w, http.StatusUnauthorized, "login_required", "sign in to Umago")
		return
	}
	store, err := s.passkeyStore(r)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "passkeys are unavailable")
		return
	}
	var in struct {
		SessionID  string          `json:"session_id"`
		Name       string          `json:"name"`
		Credential json.RawMessage `json:"credential"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	cred, err := store.FinishRegistration(r.Context(), in.SessionID, id.userID, in.Name, in.Credential)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, cred)
}

func (s *Server) webauthnCredentials(w http.ResponseWriter, r *http.Request) {
	id, ok := s.identify(r)
	if !ok || id.userID == "" {
		writeError(w, http.StatusUnauthorized, "login_required", "sign in to Umago")
		return
	}
	store, err := s.passkeyStore(r)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"credentials": []any{}})
		return
	}
	list, err := store.List(r.Context(), id.userID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if list == nil {
		list = []passkeys.Credential{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"credentials": list})
}

func (s *Server) webauthnDeleteCredential(w http.ResponseWriter, r *http.Request) {
	id, ok := s.identify(r)
	if !ok || id.userID == "" {
		writeError(w, http.StatusUnauthorized, "login_required", "sign in to Umago")
		return
	}
	store, err := s.passkeyStore(r)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "passkeys are unavailable")
		return
	}
	if err := store.Delete(r.Context(), id.userID, r.PathValue("cid")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) webauthnLoginBegin(w http.ResponseWriter, r *http.Request) {
	store, err := s.passkeyStore(r)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "passkeys are unavailable")
		return
	}
	var in struct {
		Username string `json:"username"`
	}
	if !readJSONOptional(w, r, &in) {
		return // error response already written
	}
	var allow [][]byte
	if in.Username != "" && s.Users != nil {
		if u, uerr := s.Users.GetByUsername(r.Context(), in.Username); uerr == nil {
			if list, lerr := store.List(r.Context(), u.ID); lerr == nil {
				for _, c := range list {
					if raw, derr := base64.RawURLEncoding.DecodeString(c.CredentialID); derr == nil {
						allow = append(allow, raw)
					}
				}
			}
		}
	}
	sessionID, options, err := store.BeginLogin(r.Context(), allow)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session_id": sessionID, "options": json.RawMessage(options)})
}

func (s *Server) webauthnLoginFinish(w http.ResponseWriter, r *http.Request) {
	store, err := s.passkeyStore(r)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "passkeys are unavailable")
		return
	}
	var in struct {
		SessionID  string          `json:"session_id"`
		Credential json.RawMessage `json:"credential"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	userID, _, err := store.FinishLogin(r.Context(), in.SessionID, in.Credential)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "bad_credential", "passkey login failed")
		return
	}
	tok, ok := s.Admin.NewSessionForUser(r.Context(), userID, "passkey", auth.MetaFromRequest(r, s.clientIP(r)))
	if !ok {
		writeError(w, http.StatusUnauthorized, "bad_credential", "passkey login failed")
		return
	}
	s.Admin.SetCookie(w, r, tok)
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": true})
}

// ---- OIDC SSO ----

func (s *Server) oidcClient(r *http.Request) *oidc.Client {
	if s.OIDC != nil && s.OIDC.Enabled() {
		return s.OIDC
	}
	if s.OIDCIssuer == "" || s.OIDCClientID == "" || s.OIDCClientSecret == "" {
		return nil
	}
	redirect := s.OIDCRedirectURL
	if redirect == "" {
		base := s.BaseURL
		if base == "" {
			base = requestOrigin(r, s.TrustProxy)
		}
		redirect = strings.TrimRight(base, "/") + "/api/v1/auth/oidc/callback"
	}
	c := oidc.New(oidc.Config{
		Issuer: s.OIDCIssuer, ClientID: s.OIDCClientID, ClientSecret: s.OIDCClientSecret,
		RedirectURL: redirect, Scopes: s.OIDCScope, GroupClaim: s.OIDCGroupClaim,
	})
	if c.Enabled() {
		return c
	}
	return nil
}

func (s *Server) oidcLogin(w http.ResponseWriter, r *http.Request) {
	client := s.oidcClient(r)
	if client == nil {
		writeError(w, http.StatusNotFound, "not_found", "SSO is not configured")
		return
	}
	verifier, challenge, err := oidc.PKCEVerifier()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "could not start SSO")
		return
	}
	state := oidc.NewState()
	nonce := oidc.NewState()
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if s.DB != nil {
		if _, derr := s.DB.ExecContext(ctx, `INSERT INTO oauth_states (state, nonce, verifier, kind, expires_at, created_at) VALUES (?,?,?,?,?,?)`,
			state, nonce, verifier, "oidc", ids.Format(time.Now().Add(10*time.Minute)), ids.Now()); derr != nil {
			s.Log.Error("oidc.state_failed", "error", derr.Error())
			writeError(w, http.StatusInternalServerError, "internal", "could not start SSO")
			return
		}
	}
	authURL, err := client.AuthURL(state, nonce, challenge)
	if err != nil {
		s.Log.Error("oidc.auth_url_failed", "error", err.Error())
		writeError(w, http.StatusBadGateway, "oidc", "could not reach the identity provider")
		return
	}
	http.Redirect(w, r, authURL, http.StatusFound)
}

func (s *Server) oidcCallback(w http.ResponseWriter, r *http.Request) {
	client := s.oidcClient(r)
	if client == nil {
		writeError(w, http.StatusNotFound, "not_found", "SSO is not configured")
		return
	}
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		writeError(w, http.StatusUnauthorized, "oidc_error", "identity provider returned "+e)
		return
	}
	code, state := q.Get("code"), q.Get("state")
	if code == "" || state == "" {
		writeError(w, http.StatusBadRequest, "invalid", "missing code or state")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	var nonce, verifier, expStr string
	err := s.DB.QueryRowContext(ctx, `SELECT nonce, verifier, expires_at FROM oauth_states WHERE state = ?`, state).Scan(&nonce, &verifier, &expStr)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "invalid_state", "SSO state not found")
		return
	}
	_, _ = s.DB.ExecContext(ctx, `DELETE FROM oauth_states WHERE state = ?`, state)
	if exp, perr := ids.Parse(expStr); perr != nil || time.Now().After(exp) {
		writeError(w, http.StatusUnauthorized, "invalid_state", "SSO state expired")
		return
	}
	claims, err := client.Exchange(ctx, code, verifier, nonce)
	if err != nil {
		s.Log.Warn("oidc.exchange_failed", "error", err.Error())
		writeError(w, http.StatusUnauthorized, "oidc_error", "SSO login failed")
		return
	}
	issuer := claims.Issuer
	if issuer == "" {
		issuer = s.OIDCIssuer
	}
	// Role from IdP groups when mappings are configured.
	role := s.OIDCDefaultRole
	if role == "" {
		role = users.RoleViewer
	}
	adminGroups := map[string]bool{}
	for _, g := range s.OIDCAdminGroups {
		adminGroups[g] = true
	}
	memberGroups := map[string]bool{}
	for _, g := range s.OIDCMemberGroups {
		memberGroups[g] = true
	}
	groupsMapped := len(adminGroups) > 0 || len(memberGroups) > 0
	for _, g := range claims.Groups {
		if adminGroups[g] {
			role = users.RoleAdmin
		} else if memberGroups[g] && role != users.RoleAdmin {
			role = users.RoleMember
		}
	}
	autoCreate := s.OIDCAutoCreate
	u, created, err := s.Users.FindOrCreateOIDC(ctx, issuer, claims.Subject, claims.Email, claims.EmailVerified, claims.Name, role, autoCreate)
	if err != nil {
		s.Log.Warn("oidc.user_failed", "error", err.Error())
		writeError(w, http.StatusUnauthorized, "oidc_error", "no local account for this identity")
		return
	}
	if u.Disabled {
		writeError(w, http.StatusForbidden, "forbidden", "this account is disabled")
		return
	}
	if groupsMapped && !created && u.Role != role {
		if err := s.Users.SetRole(ctx, u.ID, role); err != nil {
			s.Log.Error("oidc.set_role_failed", "user_id", u.ID, "error", err.Error())
		} else {
			u.Role = role
			// Existing sessions carry the old role in their cached
			// identity; end them (the session minted below is the fresh
			// one, so this does not log this login out).
			if err := s.Admin.RevokeUserSessions(ctx, u.ID, ""); err != nil {
				s.Log.Error("oidc.sessions_revoke_failed", "user_id", u.ID, "error", err.Error())
			}
		}
	}
	if s.OIDCSyncTeams {
		for _, g := range claims.Groups {
			if err := s.Users.EnsureTeamMembership(ctx, g, u.ID, users.TeamMember); err != nil {
				s.Log.Error("oidc.team_sync_failed", "user_id", u.ID, "group", g, "error", err.Error())
			}
		}
	}
	tok, ok := s.Admin.NewSessionForUser(ctx, u.ID, "oidc", auth.MetaFromRequest(r, s.clientIP(r)))
	if !ok {
		writeError(w, http.StatusUnauthorized, "oidc_error", "SSO login failed")
		return
	}
	s.Admin.SetCookie(w, r, tok)
	http.Redirect(w, r, "/", http.StatusFound)
}

// ---- sessions & permissions ----

func (s *Server) currentTokenHash(r *http.Request) string {
	if c, err := r.Cookie(auth.SessionCookie); err == nil && c.Value != "" {
		return auth.Hash(c.Value)
	}
	return ""
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	id, ok := s.identify(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "login_required", "sign in to Umago")
		return
	}
	list, err := s.Admin.SessionsForUser(r.Context(), id.userID, s.currentTokenHash(r), auth.MetaFromRequest(r, s.clientIP(r)))
	if err != nil {
		s.fail(w, err)
		return
	}
	if list == nil {
		list = []auth.SessionInfo{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": list})
}

func (s *Server) revokeSession(w http.ResponseWriter, r *http.Request) {
	id, ok := s.identify(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "login_required", "sign in to Umago")
		return
	}
	if !s.Admin.RevokeTokenHash(r.Context(), id.userID, r.PathValue("sid")) {
		writeError(w, http.StatusNotFound, "not_found", "no such session")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) revokeAllSessions(w http.ResponseWriter, r *http.Request) {
	id, ok := s.identify(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "login_required", "sign in to Umago")
		return
	}
	keep := ""
	if c, err := r.Cookie(auth.SessionCookie); err == nil {
		keep = c.Value
	}
	if err := s.Admin.RevokeUserSessions(r.Context(), id.userID, keep); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) myPermissions(w http.ResponseWriter, r *http.Request) {
	id, ok := s.identify(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "login_required", "sign in to Umago")
		return
	}
	role := id.role
	if id.isAdmin {
		role = users.RoleAdmin
	}
	perms := users.Permissions(role)
	if id.mcpToken {
		perms = []string{"sites.read"}
	}
	out := map[string]any{
		"username": id.username, "role": role, "global": id.global,
		"is_admin": id.isAdmin, "permissions": perms, "user_id": id.userID,
	}
	if id.userID != "" && s.Users != nil {
		rows, err := s.DB.QueryContext(r.Context(), `SELECT site_id, role FROM site_grants WHERE user_id = ?`, id.userID)
		if err == nil {
			defer rows.Close()
			grants := []map[string]string{}
			for rows.Next() {
				var siteID, gr string
				if err := rows.Scan(&siteID, &gr); err == nil {
					grants = append(grants, map[string]string{"site_id": siteID, "role": gr})
				}
			}
			out["site_grants"] = grants
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// ---- per-site grants ----

func (s *Server) canAdminSite(r *http.Request, siteID string) bool {
	id, ok := s.identify(r)
	if !ok {
		return false
	}
	if id.isAdmin {
		return true
	}
	if id.userID == "" {
		return false
	}
	if g, err := s.Users.GrantRole(r.Context(), siteID, id.userID); err == nil && g == users.GrantAdmin {
		return true
	}
	st, err := s.Sites.Get(r.Context(), siteID)
	if err != nil || st.OwnerTeamID == "" {
		return false
	}
	role, err := s.Users.TeamRole(r.Context(), st.OwnerTeamID, id.userID)
	return err == nil && (role == users.TeamOwner || role == users.TeamManager)
}

func (s *Server) listGrants(w http.ResponseWriter, r *http.Request) {
	list, err := s.Users.ListGrants(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	if list == nil {
		list = []users.Grant{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"grants": list})
}

func (s *Server) setGrant(w http.ResponseWriter, r *http.Request) {
	if !s.canAdminSite(r, r.PathValue("id")) {
		writeError(w, http.StatusForbidden, "forbidden", "site admins only")
		return
	}
	var in struct {
		UserID string `json:"user_id"`
		Role   string `json:"role"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	id, _ := s.identify(r)
	g, err := s.Users.SetGrant(r.Context(), r.PathValue("id"), in.UserID, in.Role, creatorLabel(id))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, g)
}

func (s *Server) deleteGrant(w http.ResponseWriter, r *http.Request) {
	if !s.canAdminSite(r, r.PathValue("id")) {
		writeError(w, http.StatusForbidden, "forbidden", "site admins only")
		return
	}
	if err := s.Users.DeleteGrant(r.Context(), r.PathValue("id"), r.PathValue("uid")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

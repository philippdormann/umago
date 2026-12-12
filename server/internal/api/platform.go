package api

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/philippdormann/umago/server/internal/auth"
	"github.com/philippdormann/umago/server/internal/users"
)

// ---- identity, roles, team scoping ----

// identity is who a request acts as.
type identity struct {
	userID   string
	username string
	role     string
	envAdmin bool
	// global bypasses team scoping (env admin, global admins, API keys).
	global bool
	// write allows non-GET methods.
	write bool
	// isAdmin unlocks global-admin write endpoints (users, keys, ...).
	// Env admins, global-admin users, and API keys carrying the admin
	// scope qualify; read/write keys and MCP tokens do not.
	isAdmin bool
	// mcpToken marks read-only MCP/env tokens: they may read analytics
	// but never the admin surface (users, keys, settings writes...).
	mcpToken bool
	// share pins a public share link to its site, skipping team checks.
	share bool
}

// identify resolves session, Basic, API key and share-slab credentials.
func (s *Server) identify(r *http.Request) (identity, bool) {
	// Public share links grant read-only access to a small allowlist of
	// analytics GET endpoints for their site. Everything else (people,
	// sessions, revenue, shares/grants and integration settings) stays
	// behind a real login. Segment-locked links get no ?share= access
	// at all: their segment is only enforced by the dedicated share
	// endpoint, so honouring them here would leak unfiltered data.
	if slug := strings.TrimSpace(r.URL.Query().Get("share")); slug != "" && r.Method == http.MethodGet && r.PathValue("id") != "" {
		switch r.Pattern {
		case "GET /api/v1/sites/{id}/stats", "GET /api/v1/sites/{id}/activity",
			"GET /api/v1/sites/{id}/live", "GET /api/v1/sites/{id}/breakdown",
			"GET /api/v1/sites/{id}/annotations":
			if sh, err := s.Users.ShareBySlug(r.Context(), slug); err == nil && sh.SiteID == r.PathValue("id") && sh.SegmentID == "" && shareUnlocked(r, sh) {
				return identity{role: users.RoleViewer, share: true}, true
			}
		}
		return identity{}, false
	}
	if tok := bearer(r); tok != "" {
		if s.Keys != nil {
			if k, ok := s.Keys.Authenticate(r.Context(), tok); ok {
				// Legacy stored scopes "read,write" mean write; the
				// admin scope additionally unlocks admin endpoints.
				id := identity{username: k.Name, global: true}
				if k.HasScope("write") {
					id.write = true
				}
				if k.HasScope("admin") {
					id.isAdmin, id.role, id.write = true, users.RoleAdmin, true
				} else if id.write {
					id.role = users.RoleMember
				} else {
					id.role = users.RoleViewer
				}
				return id, true
			}
		}
		if s.MCPToken != "" && auth.Equal(auth.Hash(tok), auth.Hash(s.MCPToken)) {
			return identity{global: true, mcpToken: true, write: r.Method == http.MethodGet}, true
		}
		if s.Tokens != nil {
			if _, ok := s.Tokens.Authenticate(r.Context(), tok); ok {
				return identity{global: true, mcpToken: true, write: r.Method == http.MethodGet}, true
			}
		}
		return identity{}, false
	}
	sess, ok := s.Admin.RequestIdentity(r)
	if !ok {
		return identity{}, false
	}
	id := identity{userID: sess.UserID, username: sess.Username, role: sess.Role, envAdmin: sess.EnvAdmin}
	if sess.EnvAdmin || sess.Role == users.RoleAdmin {
		id.global = true
		id.write = true
		id.isAdmin = true
		return id, true
	}
	// Members read and write; viewers read. Team scoping happens per site.
	// The method gate lives in adminAuth so forbidden writes read 403.
	id.write = sess.Role == users.RoleMember
	return id, true
}

func (s *Server) adminAuth(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// CSRF backstop for cookie-authenticated mutations: SameSite=Lax
		// permits same-site (sibling-subdomain) POSTs, so also require a
		// same-host Origin (or, failing that, a non-cross-site fetch
		// site) whenever the session cookie rides along. Bearer/Basic
		// API clients without the cookie are unaffected.
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			if _, cerr := r.Cookie(auth.SessionCookie); cerr == nil {
				bad := false
				if origin := r.Header.Get("Origin"); origin != "" {
					u, perr := url.Parse(origin)
					bad = perr != nil || u.Host != r.Host
				} else if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
					bad = true
				}
				if bad {
					writeError(w, http.StatusForbidden, "csrf_rejected", "cross-origin request refused")
					return
				}
			}
		}
		id, ok := s.identify(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "login_required", "sign in to Umago")
			return
		}
		if r.Method != http.MethodGet && !id.write {
			writeError(w, http.StatusForbidden, "read_only", "this credential is read-only")
			return
		}
		if siteID := r.PathValue("id"); siteID != "" && !id.global && !id.share {
			read, write, err := s.Users.SiteAccess(r.Context(), id.userID, id.role, siteID)
			if err != nil || !read || (r.Method != http.MethodGet && !write) {
				writeError(w, http.StatusForbidden, "forbidden", "no access to this site")
				return
			}
		}
		next(w, r)
	})
}

// requireSiteAdmin gates destructive per-site operations (site
// delete/reset and integration connect/disconnect) behind site-admin
// rights. adminAuth's read/write check alone would let any write-tier
// member or write API key wipe a site they can merely edit.
func (s *Server) requireSiteAdmin(w http.ResponseWriter, r *http.Request) bool {
	if !s.canAdminSite(r, r.PathValue("id")) {
		writeError(w, http.StatusForbidden, "forbidden", "site admins only")
		return false
	}
	return true
}

// requireAdmin gates global-admin endpoints (users, teams, keys, settings).
// creatorLabel is the audit display name stored on created links and shares:
// the signed-in username, the API key name, or "admin" when auth is off.
func creatorLabel(id identity) string {
	if id.username != "" {
		return id.username
	}
	return "admin"
}

func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) (identity, bool) {
	id, ok := s.identify(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "login_required", "sign in to Umago")
		return identity{}, false
	}
	if !id.global || id.mcpToken {
		writeError(w, http.StatusForbidden, "forbidden", "admins only")
		return identity{}, false
	}
	if r.Method != http.MethodGet && !id.isAdmin {
		writeError(w, http.StatusForbidden, "forbidden", "admins only")
		return identity{}, false
	}
	if r.Method != http.MethodGet && !id.write {
		writeError(w, http.StatusForbidden, "read_only", "this credential is read-only")
		return identity{}, false
	}
	return id, true
}

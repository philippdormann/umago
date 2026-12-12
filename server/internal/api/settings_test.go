package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestSettingsAndTokens(t *testing.T) {
	s := newServer(t, "chris", "correct-horse")
	h := s.Handler()
	admin := func(method, path string, body any) *httptestRecorder {
		return doAs(t, h, method, path, body, "chris", "correct-horse")
	}

	// Theme is public; settings are not.
	if rr := do(t, h, "GET", "/api/v1/theme", nil, nil); rr.Code != 200 || !strings.Contains(rr.Body.String(), "#7C83E8") {
		t.Fatalf("theme: %d %s", rr.Code, rr.Body)
	}
	if rr := do(t, h, "GET", "/api/v1/settings", nil, nil); rr.Code != 401 {
		t.Fatalf("settings without login: %d", rr.Code)
	}
	rr := admin("PATCH", "/api/v1/settings", map[string]any{"accent": "#5fbf9f", "title": "Acme", "retention_days": 14, "rollup_retention_days": 180})
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"accent":"#5FBF9F"`) || !strings.Contains(rr.Body.String(), `"retention_days":14`) || !strings.Contains(rr.Body.String(), `"rollup_retention_days":180`) {
		t.Fatalf("patch: %d %s", rr.Code, rr.Body)
	}
	if rr := admin("PATCH", "/api/v1/settings", map[string]any{"rollup_retention_days": 5}); rr.Code != 422 {
		t.Fatalf("bad rollup retention: %d", rr.Code)
	}
	if rr := admin("PATCH", "/api/v1/settings", map[string]any{"accent": "red"}); rr.Code != 422 {
		t.Fatalf("bad accent: %d", rr.Code)
	}
	if rr := do(t, h, "GET", "/api/v1/theme", nil, nil); !strings.Contains(rr.Body.String(), "Acme") {
		t.Fatalf("theme not updated: %s", rr.Body)
	}

	// Mint a token: usable for GET and MCP, refused for writes, gone after revoke.
	rr = admin("POST", "/api/v1/tokens", map[string]any{"name": "Claude"})
	if rr.Code != 201 {
		t.Fatalf("mint: %d %s", rr.Code, rr.Body)
	}
	var minted struct {
		Token  struct{ ID, Prefix string }
		Secret string
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &minted)
	if !strings.HasPrefix(minted.Secret, "umago_tok_") || !strings.HasPrefix(minted.Secret, minted.Token.Prefix) {
		t.Fatalf("secret: %+v", minted)
	}
	bearer := map[string]string{"Authorization": "Bearer " + minted.Secret}
	if rr := do(t, h, "GET", "/api/v1/sites", nil, bearer); rr.Code != 200 {
		t.Fatalf("token GET: %d %s", rr.Code, rr.Body)
	}
	if rr := do(t, h, "POST", "/api/v1/sites", map[string]any{"domain": "x.example"}, bearer); rr.Code != 403 {
		t.Fatalf("token POST should be read-only: %d", rr.Code)
	}
	// MCP is off by default: even a valid token gets 404 until an admin
	// turns the endpoint on.
	if rr := admin("GET", "/api/v1/settings", nil); !strings.Contains(rr.Body.String(), `"mcp_enabled":false`) {
		t.Fatalf("mcp should default to off: %s", rr.Body)
	}
	if rr := do(t, h, "POST", "/mcp", `{}`, bearer); rr.Code != 404 {
		t.Fatalf("mcp should be off by default: %d %s", rr.Code, rr.Body)
	}
	if rr := admin("PATCH", "/api/v1/settings", map[string]any{"mcp_enabled": true}); rr.Code != 200 {
		t.Fatalf("enable mcp: %d", rr.Code)
	}
	if rr := do(t, h, "POST", "/mcp", `{}`, bearer); rr.Code == 401 {
		t.Fatalf("token should open /mcp: %d %s", rr.Code, rr.Body)
	}
	if rr := admin("GET", "/api/v1/tokens", nil); !strings.Contains(rr.Body.String(), `"name":"Claude"`) || strings.Contains(rr.Body.String(), minted.Secret) {
		t.Fatalf("list must show the token without its secret: %s", rr.Body)
	}
	// MCP switch.
	if rr := admin("PATCH", "/api/v1/settings", map[string]any{"mcp_enabled": false}); rr.Code != 200 {
		t.Fatalf("disable mcp: %d", rr.Code)
	}
	if rr := do(t, h, "POST", "/mcp", `{}`, bearer); rr.Code != 404 {
		t.Fatalf("mcp should be off: %d", rr.Code)
	}
	if rr := admin("DELETE", "/api/v1/tokens/"+minted.Token.ID, nil); rr.Code != 204 {
		t.Fatalf("revoke: %d", rr.Code)
	}
	if rr := do(t, h, "GET", "/api/v1/sites", nil, bearer); rr.Code != 401 {
		t.Fatalf("revoked token still works: %d", rr.Code)
	}
}

// System settings are admin-only, and MCP tokens belong to the user who
// minted them: members keep their own tokens in My profile but can neither
// read system settings nor see, list-all, or revoke anyone else's token.
func TestSettingsAdminOnlyAndTokenOwnership(t *testing.T) {
	s := newPlatformServer(t)
	h := s.Handler()
	admin := func(method, path string, body any) *httptestRecorder {
		return doAs(t, h, method, path, body, "root", "root-password")
	}
	for _, tc := range []struct{ username, role string }{{"mem", "member"}, {"vue", "viewer"}} {
		if rr := admin("POST", "/api/v1/users", map[string]any{"username": tc.username, "password": tc.username + "-password", "role": tc.role}); rr.Code != 201 {
			t.Fatalf("create %s: %d %s", tc.username, rr.Code, rr.Body)
		}
	}
	member := func(method, path string, body any) *httptestRecorder {
		return doAs(t, h, method, path, body, "mem", "mem-password")
	}
	viewer := func(method, path string, body any) *httptestRecorder {
		return doAs(t, h, method, path, body, "vue", "vue-password")
	}

	// System settings: admins only.
	if rr := member("GET", "/api/v1/settings", nil); rr.Code != 403 {
		t.Fatalf("member settings read: %d", rr.Code)
	}
	if rr := member("PATCH", "/api/v1/settings", map[string]any{"title": "Pwned"}); rr.Code != 403 {
		t.Fatalf("member settings write: %d", rr.Code)
	}
	if rr := viewer("GET", "/api/v1/settings", nil); rr.Code != 403 {
		t.Fatalf("viewer settings read: %d", rr.Code)
	}
	if rr := admin("GET", "/api/v1/settings", nil); rr.Code != 200 || strings.Contains(rr.Body.String(), "Pwned") {
		t.Fatalf("admin settings read: %d %s", rr.Code, rr.Body)
	}

	mint := func(who func(string, string, any) *httptestRecorder, name string) (id, secret string) {
		rr := who("POST", "/api/v1/tokens", map[string]any{"name": name})
		if rr.Code != 201 {
			t.Fatalf("mint %s: %d %s", name, rr.Code, rr.Body)
		}
		var out struct {
			Token  struct{ ID string }
			Secret string
		}
		_ = json.Unmarshal(rr.Body.Bytes(), &out)
		return out.Token.ID, out.Secret
	}
	memberTokenID, memberSecret := mint(member, "member-agent")
	adminTokenID, _ := mint(admin, "admin-agent")
	// A legacy ownerless token, as minted before per-user ownership.
	legacy, _, err := s.Tokens.Create(context.Background(), "", "legacy-agent")
	if err != nil {
		t.Fatal(err)
	}

	// Each signed-in user lists only their own tokens.
	if rr := member("GET", "/api/v1/tokens", nil); rr.Code != 200 || !strings.Contains(rr.Body.String(), "member-agent") || strings.Contains(rr.Body.String(), "admin-agent") || strings.Contains(rr.Body.String(), "legacy-agent") {
		t.Fatalf("member token list: %d %s", rr.Code, rr.Body)
	}
	if rr := admin("GET", "/api/v1/tokens", nil); rr.Code != 200 || !strings.Contains(rr.Body.String(), "admin-agent") || strings.Contains(rr.Body.String(), "member-agent") {
		t.Fatalf("admin own token list: %d %s", rr.Code, rr.Body)
	}
	// ?all=1 is the admin system overview; members are refused.
	if rr := member("GET", "/api/v1/tokens?all=1", nil); rr.Code != 403 {
		t.Fatalf("member list all: %d", rr.Code)
	}
	if rr := admin("GET", "/api/v1/tokens?all=1", nil); rr.Code != 200 || !strings.Contains(rr.Body.String(), "member-agent") || !strings.Contains(rr.Body.String(), "admin-agent") || !strings.Contains(rr.Body.String(), "legacy-agent") {
		t.Fatalf("admin list all: %d %s", rr.Code, rr.Body)
	}
	// Cross-user revoke reads as not found; own revoke works and kills it.
	if rr := member("DELETE", "/api/v1/tokens/"+adminTokenID, nil); rr.Code != 404 {
		t.Fatalf("member revoke admin token: %d", rr.Code)
	}
	if rr := member("DELETE", "/api/v1/tokens/"+legacy.ID, nil); rr.Code != 404 {
		t.Fatalf("member revoke legacy token: %d", rr.Code)
	}
	if rr := viewer("POST", "/api/v1/tokens", map[string]any{"name": "viewer-agent"}); rr.Code != 403 {
		t.Fatalf("viewer mint: %d", rr.Code)
	}
	if rr := member("DELETE", "/api/v1/tokens/"+memberTokenID, nil); rr.Code != 204 {
		t.Fatalf("member revoke own token: %d %s", rr.Code, rr.Body)
	}
	bearer := map[string]string{"Authorization": "Bearer " + memberSecret}
	if rr := do(t, h, "GET", "/api/v1/sites", nil, bearer); rr.Code != 401 {
		t.Fatalf("revoked own token still works: %d", rr.Code)
	}
	// Admins revoke anybody's token, incl. legacy ownerless ones.
	if rr := admin("DELETE", "/api/v1/tokens/"+legacy.ID, nil); rr.Code != 204 {
		t.Fatalf("admin revoke legacy token: %d %s", rr.Code, rr.Body)
	}
}

// The first day of the week is a system-wide setting (0 = Sunday, the
// historical default) that any signed-in user can override for their own
// account; null clears the override and follows the system again.
func TestFirstWeekdaySystemAndUser(t *testing.T) {
	s := newPlatformServer(t)
	h := s.Handler()
	admin := func(method, path string, body any) *httptestRecorder {
		return doAs(t, h, method, path, body, "root", "root-password")
	}
	for _, tc := range []struct{ username, role string }{{"mem", "member"}, {"vue", "viewer"}} {
		if rr := admin("POST", "/api/v1/users", map[string]any{"username": tc.username, "password": tc.username + "-password", "role": tc.role}); rr.Code != 201 {
			t.Fatalf("create %s: %d %s", tc.username, rr.Code, rr.Body)
		}
	}
	member := func(method, path string, body any) *httptestRecorder {
		return doAs(t, h, method, path, body, "mem", "mem-password")
	}
	viewer := func(method, path string, body any) *httptestRecorder {
		return doAs(t, h, method, path, body, "vue", "vue-password")
	}

	prefs := func(rr *httptestRecorder) (effective, system int, own *int) {
		t.Helper()
		var out struct {
			FirstWeekday       int  `json:"first_weekday"`
			FirstWeekdaySystem int  `json:"first_weekday_system"`
			FirstWeekdayUser   *int `json:"first_weekday_user"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatalf("prefs: %v (%s)", err, rr.Body)
		}
		return out.FirstWeekday, out.FirstWeekdaySystem, out.FirstWeekdayUser
	}

	// Default stays Sunday-first, publicly visible via the theme.
	if rr := do(t, h, "GET", "/api/v1/theme", nil, nil); rr.Code != 200 || !strings.Contains(rr.Body.String(), `"first_weekday":0`) {
		t.Fatalf("theme default: %d %s", rr.Code, rr.Body)
	}
	if rr := member("GET", "/api/v1/auth/me", nil); rr.Code != 200 {
		t.Fatalf("member me: %d %s", rr.Code, rr.Body)
	} else if eff, sys, own := prefs(rr); eff != 0 || sys != 0 || own != nil {
		t.Fatalf("member inherits Sunday: eff=%d sys=%d own=%v", eff, sys, own)
	}

	// Admins set the system default to Monday; non-admins cannot.
	if rr := member("PATCH", "/api/v1/settings", map[string]any{"first_weekday": 1}); rr.Code != 403 {
		t.Fatalf("member system write: %d", rr.Code)
	}
	if rr := admin("PATCH", "/api/v1/settings", map[string]any{"first_weekday": 1}); rr.Code != 200 || !strings.Contains(rr.Body.String(), `"first_weekday":1`) {
		t.Fatalf("admin system write: %d %s", rr.Code, rr.Body)
	}
	if rr := admin("PATCH", "/api/v1/settings", map[string]any{"first_weekday": 7}); rr.Code != 422 {
		t.Fatalf("weekday 7: %d", rr.Code)
	}
	if rr := admin("PATCH", "/api/v1/settings", map[string]any{"first_weekday": -1}); rr.Code != 422 {
		t.Fatalf("weekday -1: %d", rr.Code)
	}
	if rr := do(t, h, "GET", "/api/v1/theme", nil, nil); !strings.Contains(rr.Body.String(), `"first_weekday":1`) {
		t.Fatalf("theme after system write: %s", rr.Body)
	}
	// Inheriting users follow the new system default.
	if rr := member("GET", "/api/v1/auth/me", nil); rr.Code != 200 {
		t.Fatalf("member me after system: %d", rr.Code)
	} else if eff, sys, own := prefs(rr); eff != 1 || sys != 1 || own != nil {
		t.Fatalf("member follows system Monday: eff=%d sys=%d own=%v", eff, sys, own)
	}

	// A viewer pins their own Saturday start; the system value is untouched.
	if rr := viewer("PATCH", "/api/v1/auth/me", map[string]any{"first_weekday": 6}); rr.Code != 200 {
		t.Fatalf("viewer own write: %d %s", rr.Code, rr.Body)
	} else if eff, sys, own := prefs(rr); eff != 6 || sys != 1 || own == nil || *own != 6 {
		t.Fatalf("viewer override: eff=%d sys=%d own=%v", eff, sys, own)
	}
	if rr := admin("GET", "/api/v1/settings", nil); !strings.Contains(rr.Body.String(), `"first_weekday":1`) {
		t.Fatalf("system unchanged by user write: %s", rr.Body)
	}

	// MCP tokens are read-only: they cannot change preferences either.
	if rr := member("POST", "/api/v1/tokens", map[string]any{"name": "pref-agent"}); rr.Code != 201 {
		t.Fatalf("mint member token: %d %s", rr.Code, rr.Body)
	} else {
		var minted struct {
			Secret string `json:"secret"`
		}
		_ = json.Unmarshal(rr.Body.Bytes(), &minted)
		bearer := map[string]string{"Authorization": "Bearer " + minted.Secret}
		if rr := do(t, h, "PATCH", "/api/v1/auth/me", map[string]any{"first_weekday": 2}, bearer); rr.Code != 403 {
			t.Fatalf("MCP token pref write: %d %s", rr.Code, rr.Body)
		}
	}

	// Absent and out-of-range values are refused for the personal pref too.
	if rr := member("PATCH", "/api/v1/auth/me", map[string]any{}); rr.Code != 422 {
		t.Fatalf("absent weekday: %d %s", rr.Code, rr.Body)
	}
	if rr := member("PATCH", "/api/v1/auth/me", map[string]any{"first_weekday": 9}); rr.Code != 422 {
		t.Fatalf("weekday 9: %d", rr.Code)
	}
	// Anonymous callers are refused.
	if rr := do(t, h, "PATCH", "/api/v1/auth/me", map[string]any{"first_weekday": 1}, nil); rr.Code != 401 {
		t.Fatalf("anonymous pref write: %d", rr.Code)
	}

	// Clearing with null drops back to the system default.
	if rr := viewer("PATCH", "/api/v1/auth/me", map[string]any{"first_weekday": nil}); rr.Code != 200 {
		t.Fatalf("viewer clear: %d %s", rr.Code, rr.Body)
	} else if eff, _, own := prefs(rr); eff != 1 || own != nil {
		t.Fatalf("viewer cleared: eff=%d own=%v", eff, own)
	}
}

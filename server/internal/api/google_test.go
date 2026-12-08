package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/philippdormann/umago/server/internal/searchconsole"
	"github.com/philippdormann/umago/server/internal/secret"
)

// fakeGoogle stands in for the OAuth and Search Console endpoints and
// remembers which tokens were revoked.
type googleFake struct {
	*httptest.Server
	mu      sync.Mutex
	revoked []string
}

func (f *googleFake) revokedTokens() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.revoked...)
}

func fakeGoogle(t *testing.T) *googleFake {
	t.Helper()
	f := &googleFake{}
	idToken := "h." + base64.RawURLEncoding.EncodeToString([]byte(`{"email":"chris@example.com"}`)) + ".s"
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			if r.Form.Get("code") != "good-code" {
				http.Error(w, `{"error":"invalid_grant"}`, 400)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "at-1", "refresh_token": "rt-1", "id_token": idToken})
		case "refresh_token":
			if r.Form.Get("refresh_token") != "rt-1" {
				http.Error(w, `{"error":"invalid_grant","error_description":"Token has been expired or revoked."}`, 400)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "at-2"})
		default:
			http.Error(w, "bad grant", 400)
		}
	})
	mux.HandleFunc("POST /revoke", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		f.revoked = append(f.revoked, r.Form.Get("token"))
		f.mu.Unlock()
		w.WriteHeader(200)
	})
	mux.HandleFunc("GET /webmasters/v3/sites", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"siteEntry":[{"siteUrl":"https://other.example/","permissionLevel":"siteOwner"},{"siteUrl":"sc-domain:example.com","permissionLevel":"siteOwner"},{"siteUrl":"sc-domain:nope.example","permissionLevel":"siteUnverifiedUser"}]}`))
	})
	mux.HandleFunc("POST /webmasters/v3/sites/{property}/searchAnalytics/query", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer at-2" || r.PathValue("property") != "sc-domain:example.com" {
			http.Error(w, `{"error":{"message":"forbidden"}}`, 403)
			return
		}
		_, _ = w.Write([]byte(`{"rows":[
			{"keys":["2026-09-01","umago analytics"],"clicks":5,"impressions":40,"position":3.2},
			{"keys":["2026-09-02","umago analytics"],"clicks":7,"impressions":60,"position":2.8},
			{"keys":["2026-09-02","self hosted analytics"],"clicks":2,"impressions":90,"position":9.1}]}`))
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

func TestGoogleSearchConsole(t *testing.T) {
	s := newServer(t, "chris", "correct-horse")
	s.Now = func() time.Time { return time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC) }
	g := fakeGoogle(t)
	box, err := secret.New(bytes.Repeat([]byte("k"), secret.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	client := searchconsole.NewClient("cid", "secret")
	client.AuthURL, client.TokenURL, client.RevokeURL, client.APIURL = g.URL+"/auth", g.URL+"/token", g.URL+"/revoke", g.URL
	s.Google = searchconsole.NewService(searchconsole.NewStore(s.DB, box), client, s.Log)
	s.Google.Now = s.Now
	h := s.Handler()
	admin := func(method, path string, body any) *httptestRecorder {
		return doAs(t, h, method, path, body, "chris", "correct-horse")
	}

	rr := admin("POST", "/api/v1/sites", map[string]any{"domain": "example.com"})
	var site struct{ ID string }
	_ = json.Unmarshal(rr.Body.Bytes(), &site)

	// Not connected yet, but configured.
	rr = admin("GET", "/api/v1/sites/"+site.ID+"/google", nil)
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"configured":true`) || !strings.Contains(rr.Body.String(), `"connected":false`) {
		t.Fatalf("status: %d %s", rr.Code, rr.Body)
	}
	if !strings.Contains(rr.Body.String(), `"redirect_uri":"http://example.com/api/v1/google/callback"`) {
		t.Fatalf("redirect uri: %s", rr.Body)
	}
	if rr := do(t, h, "GET", "/api/v1/sites/"+site.ID+"/google/connect", nil, nil); rr.Code != 401 {
		t.Fatalf("connect must need login: %d", rr.Code)
	}

	// Read-only API tokens may look but not connect.
	rr = admin("POST", "/api/v1/tokens", map[string]any{"name": "agent"})
	var minted struct{ Secret string }
	_ = json.Unmarshal(rr.Body.Bytes(), &minted)
	tokenHdr := map[string]string{"Authorization": "Bearer " + minted.Secret}
	if rr := do(t, h, "GET", "/api/v1/sites/"+site.ID+"/google", nil, tokenHdr); rr.Code != 200 {
		t.Fatalf("token status: %d", rr.Code)
	}
	if rr := do(t, h, "GET", "/api/v1/sites/"+site.ID+"/google/connect", nil, tokenHdr); rr.Code != 403 {
		t.Fatalf("token must not connect: %d %s", rr.Code, rr.Body)
	}

	// Connect sends the browser to Google with a one-shot state.
	rr = admin("GET", "/api/v1/sites/"+site.ID+"/google/connect", nil)
	if rr.Code != 302 {
		t.Fatalf("connect: %d %s", rr.Code, rr.Body)
	}
	consent, err := url.Parse(rr.Header().Get("Location"))
	if err != nil || !strings.HasPrefix(consent.String(), g.URL+"/auth") {
		t.Fatalf("consent url: %s", rr.Header().Get("Location"))
	}
	q := consent.Query()
	if q.Get("client_id") != "cid" || q.Get("access_type") != "offline" || q.Get("prompt") != "consent" {
		t.Fatalf("consent params: %v", q)
	}
	// Minimal scopes: read-only Search Console access plus the account email.
	if scope := q.Get("scope"); scope != "https://www.googleapis.com/auth/webmasters.readonly openid email" {
		t.Fatalf("scope must stay minimal: %q", scope)
	}
	state := q.Get("state")

	// Declining at Google bounces back to the site, keeping the state alive.
	rr = do(t, h, "GET", "/api/v1/google/callback?state="+state+"&error=access_denied", nil, nil)
	if rr.Code != 302 || rr.Header().Get("Location") != "/s/"+site.ID+"?google_error=access_denied" {
		t.Fatalf("declined: %d %s", rr.Code, rr.Header().Get("Location"))
	}

	// A bad code fails and bounces back to the site with the error.
	rr = do(t, h, "GET", "/api/v1/google/callback?state="+state+"&code=bad", nil, nil)
	if rr.Code != 302 || !strings.Contains(rr.Header().Get("Location"), "google_error=") {
		t.Fatalf("bad code: %d %s", rr.Code, rr.Header().Get("Location"))
	}
	// The state was consumed; replaying it is refused.
	rr = do(t, h, "GET", "/api/v1/google/callback?state="+state+"&code=good-code", nil, nil)
	if !strings.Contains(rr.Header().Get("Location"), "expired") {
		t.Fatalf("replayed state should be stale: %s", rr.Header().Get("Location"))
	}

	// Fresh state, good code: connected, property matched to the domain.
	rr = admin("GET", "/api/v1/sites/"+site.ID+"/google/connect", nil)
	consent, _ = url.Parse(rr.Header().Get("Location"))
	rr = do(t, h, "GET", "/api/v1/google/callback?state="+consent.Query().Get("state")+"&code=good-code", nil, nil)
	if rr.Code != 302 || rr.Header().Get("Location") != "/s/"+site.ID+"?google=connected" {
		t.Fatalf("callback: %d %s", rr.Code, rr.Header().Get("Location"))
	}
	rr = admin("POST", "/api/v1/sites/"+site.ID+"/google/sync", nil)
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"property":"sc-domain:example.com"`) || !strings.Contains(rr.Body.String(), `"email":"chris@example.com"`) {
		t.Fatalf("sync: %d %s", rr.Code, rr.Body)
	}
	if strings.Contains(rr.Body.String(), "rt-1") {
		t.Fatalf("refresh token must never be returned: %s", rr.Body)
	}
	// At rest, the refresh token is sealed, never stored as Google sent it.
	var stored string
	if err := s.DB.QueryRow(`SELECT refresh_token FROM google_connections WHERE site_id = ?`, site.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == "rt-1" || !secret.Encrypted(stored) {
		t.Fatalf("refresh token must be encrypted at rest, got %q", stored)
	}

	rr = admin("GET", "/api/v1/sites/"+site.ID+"/search-terms?range=7d", nil)
	var terms struct {
		Rows []searchconsole.Term
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &terms)
	if rr.Code != 200 || len(terms.Rows) != 2 {
		t.Fatalf("terms: %d %s", rr.Code, rr.Body)
	}
	if top := terms.Rows[0]; top.Query != "umago analytics" || top.Clicks != 12 || top.Impressions != 100 || top.Position < 2.9 || top.Position > 3.0 {
		t.Fatalf("aggregate: %+v", top)
	}

	// Switching property clears the rows until the next sync.
	rr = admin("PATCH", "/api/v1/sites/"+site.ID+"/google", map[string]string{"property": "https://other.example/"})
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"property":"https://other.example/"`) {
		t.Fatalf("set property: %d %s", rr.Code, rr.Body)
	}
	rr = admin("GET", "/api/v1/sites/"+site.ID+"/search-terms?range=7d", nil)
	if !strings.Contains(rr.Body.String(), `"rows":[]`) {
		t.Fatalf("rows should be cleared: %s", rr.Body)
	}

	// Disconnect revokes the grant and forgets everything.
	if rr := admin("DELETE", "/api/v1/sites/"+site.ID+"/google", nil); rr.Code != 204 {
		t.Fatalf("disconnect: %d %s", rr.Code, rr.Body)
	}
	if revoked := g.revokedTokens(); len(revoked) != 1 || revoked[0] != "rt-1" {
		t.Fatalf("disconnect must revoke the refresh token, got %v", revoked)
	}
	rr = admin("GET", "/api/v1/sites/"+site.ID+"/google", nil)
	if !strings.Contains(rr.Body.String(), `"connected":false`) {
		t.Fatalf("after disconnect: %s", rr.Body)
	}
	if rr := admin("POST", "/api/v1/sites/"+site.ID+"/google/sync", nil); rr.Code != 404 {
		t.Fatalf("sync when disconnected: %d", rr.Code)
	}
}

func TestGoogleUnconfigured(t *testing.T) {
	s := newServer(t, "", "")
	h := s.Handler()
	rr := do(t, h, "POST", "/api/v1/sites", map[string]any{"domain": "example.com"}, nil)
	var site struct{ ID string }
	_ = json.Unmarshal(rr.Body.Bytes(), &site)
	if rr := do(t, h, "GET", "/api/v1/sites/"+site.ID+"/google", nil, nil); !strings.Contains(rr.Body.String(), `"configured":false`) {
		t.Fatalf("status: %s", rr.Body)
	}
	if rr := do(t, h, "GET", "/api/v1/sites/"+site.ID+"/google/connect", nil, nil); rr.Code != 409 {
		t.Fatalf("connect without client: %d %s", rr.Code, rr.Body)
	}
}

func TestMatchProperty(t *testing.T) {
	props := []string{"https://www.example.com/", "https://example.com/", "sc-domain:example.com"}
	if got := searchconsole.MatchProperty("example.com", props); got != "sc-domain:example.com" {
		t.Fatalf("domain property first: %s", got)
	}
	if got := searchconsole.MatchProperty("example.com", props[:2]); got != "https://example.com/" {
		t.Fatalf("bare https next: %s", got)
	}
	if got := searchconsole.MatchProperty("example.com", props[:1]); got != "https://www.example.com/" {
		t.Fatalf("www fallback: %s", got)
	}
	if got := searchconsole.MatchProperty("example.com", []string{"https://other.example/"}); got != "" {
		t.Fatalf("no match: %s", got)
	}
}

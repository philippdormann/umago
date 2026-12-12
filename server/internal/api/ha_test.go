package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/umago/server/internal/auth"
	"github.com/philippdormann/umago/server/internal/ids"
	"github.com/philippdormann/umago/server/internal/notifications"
	"github.com/philippdormann/umago/server/internal/users"
)

func TestHealthAndMetricsGating(t *testing.T) {
	s := newServer(t, "root", "correct-horse-1")
	h := s.Handler()
	if rr := do(t, h, "GET", "/healthz", nil, nil); rr.Code != 200 || !strings.Contains(rr.Body.String(), `"status":"ok"`) {
		t.Fatalf("healthz: %d %s", rr.Code, rr.Body.String())
	}
	if rr := do(t, h, "GET", "/readyz", nil, nil); rr.Code != 200 || !strings.Contains(rr.Body.String(), "ready") {
		t.Fatalf("readyz: %d %s", rr.Code, rr.Body.String())
	}
	if rr := do(t, h, "GET", "/metrics", nil, nil); rr.Code != 401 {
		t.Fatalf("metrics without credentials: %d", rr.Code)
	}
	rr := do(t, h, "GET", "/metrics", nil, map[string]string{"Authorization": "Bearer test-metrics-token-0123456789"})
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), "umago_build_info") || !strings.Contains(rr.Body.String(), "umago_http_requests_total") {
		t.Fatalf("metrics with token: %d %s", rr.Code, rr.Body.String()[:200])
	}
	if rr := do(t, h, "GET", "/metrics", nil, map[string]string{"Authorization": "Bearer wrong-token-value-here"}); rr.Code != 401 {
		t.Fatalf("metrics wrong token: %d", rr.Code)
	}
}

func seedDailyTotal(t *testing.T, s *Server, siteID string, day time.Time, pageviews, visitors int) {
	t.Helper()
	d := day.Format("2006-01-02")
	if _, err := s.DB.ExecContext(context.Background(),
		`INSERT INTO daily_stats (site_id, day, dim, key, pageviews, visitors) VALUES (?,?, 'total', '', ?, ?)`,
		siteID, d, pageviews, visitors); err != nil {
		t.Fatal(err)
	}
}

func TestBadgeSVGAndDisable(t *testing.T) {
	s := newServer(t, "", "")
	h := s.Handler()
	rr := do(t, h, "POST", "/api/v1/sites", map[string]any{"domain": "badge.example.com"}, nil)
	if rr.Code != 201 {
		t.Fatalf("create site: %d %s", rr.Code, rr.Body.String())
	}
	var site struct{ ID string }
	_ = json.Unmarshal(rr.Body.Bytes(), &site)
	now := time.Now().UTC()
	// Seed days older than yesterday: the badge freshens rollups, which
	// rebuilds today/yesterday from raw events by design.
	for i := 2; i < 5; i++ {
		seedDailyTotal(t, s, site.ID, now.AddDate(0, 0, -i), 100, 40)
	}
	rr = do(t, h, "GET", "/badge/badge.example.com.svg?range=7d", nil, nil)
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), "<svg") || !strings.Contains(rr.Body.String(), "120") {
		t.Fatalf("badge: %d %s", rr.Code, rr.Body.String())
	}
	if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, "image/svg+xml") {
		t.Fatalf("badge content-type %q", ct)
	}
	rr = do(t, h, "GET", "/badge/badge.example.com.json?range=7d", nil, nil)
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"value":120`) {
		t.Fatalf("badge json: %d %s", rr.Code, rr.Body.String())
	}
	// Disabling hides the badge.
	off := false
	rr = do(t, h, "PATCH", "/api/v1/sites/"+site.ID, map[string]any{"badge_enabled": off}, nil)
	if rr.Code != 200 {
		t.Fatalf("patch site: %d %s", rr.Code, rr.Body.String())
	}
	if rr := do(t, h, "GET", "/badge/badge.example.com.svg", nil, nil); rr.Code != 404 {
		t.Fatalf("disabled badge: %d", rr.Code)
	}
}

func TestGoalsAPIAndAnomalies(t *testing.T) {
	s := newServer(t, "", "")
	h := s.Handler()
	rr := do(t, h, "POST", "/api/v1/sites", map[string]any{"domain": "goals.example.com"}, nil)
	if rr.Code != 201 {
		t.Fatalf("create site: %d %s", rr.Code, rr.Body.String())
	}
	var site struct{ ID string }
	_ = json.Unmarshal(rr.Body.Bytes(), &site)

	rr = do(t, h, "POST", "/api/v1/sites/"+site.ID+"/goals", map[string]any{"name": "Signup", "type": "event", "event_name": "signup"}, nil)
	if rr.Code != 201 {
		t.Fatalf("create goal: %d %s", rr.Code, rr.Body.String())
	}
	now := time.Now().UTC()
	ts := ids.Format(now)
	for i := 0; i < 3; i++ {
		if _, err := s.DB.ExecContext(context.Background(),
			`INSERT INTO events (site_id, ts, kind, name, path, visitor) VALUES (?,?, 'event', 'signup', '/pricing', ?)`,
			site.ID, ts, "visitor-a"); err != nil {
			t.Fatal(err)
		}
	}
	rr = do(t, h, "GET", "/api/v1/sites/"+site.ID+"/goals?range=7d", nil, nil)
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"conversions":3`) {
		t.Fatalf("goals eval: %d %s", rr.Code, rr.Body.String())
	}

	// Anomalies: 4 same-weekday baselines of 100, yesterday at 200.
	yesterday := now.Truncate(24*time.Hour).AddDate(0, 0, -1)
	for k := 1; k <= 4; k++ {
		seedDailyTotal(t, s, site.ID, yesterday.AddDate(0, 0, -7*k), 100, 100)
	}
	seedDailyTotal(t, s, site.ID, yesterday, 200, 200)
	rr = do(t, h, "GET", "/api/v1/sites/"+site.ID+"/anomalies?window=daily&min_percent=30&min_expected=10", nil, nil)
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), "direction") {
		t.Fatalf("anomalies: %d %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), `"actual":200`) {
		t.Fatalf("anomalies missing spike: %s", rr.Body.String())
	}
}

func TestGrantsAndAudit(t *testing.T) {
	s := newServer(t, "root", "correct-horse-1")
	ctx := context.Background()
	s.Users = users.New(s.DB)
	if err := s.Users.Bootstrap(ctx, "root", "correct-horse-1"); err != nil {
		t.Fatal(err)
	}
	s.Admin.SetUsers(s.Users)
	h := s.Handler()
	admin := map[string]string{}
	_ = admin
	rr := doAs(t, h, "POST", "/api/v1/sites", map[string]any{"domain": "grants.example.com"}, "root", "correct-horse-1")
	if rr.Code != 201 {
		t.Fatalf("create site: %d %s", rr.Code, rr.Body.String())
	}
	var site struct{ ID string }
	_ = json.Unmarshal(rr.Body.Bytes(), &site)

	member, err := s.Users.Create(ctx, "member1", "member-password-1", users.RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	team, err := s.Users.CreateTeam(ctx, "Team A", "")
	if err != nil {
		t.Fatal(err)
	}
	rr = doAs(t, h, "PATCH", "/api/v1/sites/"+site.ID, map[string]any{"owner_team_id": team.ID}, "root", "correct-horse-1")
	if rr.Code != 200 {
		t.Fatalf("assign team: %d %s", rr.Code, rr.Body.String())
	}

	tok, ok := s.Admin.Login(ctx, member.Username, "member-password-1", auth.RequestMeta{})
	if !ok {
		t.Fatal("member login failed")
	}
	cookie := map[string]string{"Cookie": "umago_session=" + tok}
	if rr := do(t, h, "GET", "/api/v1/sites/"+site.ID+"/stats?range=7d", nil, cookie); rr.Code != 403 {
		t.Fatalf("member without grant should be denied: %d %s", rr.Code, rr.Body.String())
	}
	rr = doAs(t, h, "POST", "/api/v1/sites/"+site.ID+"/grants", map[string]any{"user_id": member.ID, "role": "read"}, "root", "correct-horse-1")
	if rr.Code != 201 {
		t.Fatalf("set grant: %d %s", rr.Code, rr.Body.String())
	}
	if rr := do(t, h, "GET", "/api/v1/sites/"+site.ID+"/stats?range=7d", nil, cookie); rr.Code != 200 {
		t.Fatalf("member with read grant: %d %s", rr.Code, rr.Body.String())
	}
	if rr := do(t, h, "POST", "/api/v1/sites/"+site.ID+"/annotations", map[string]any{"ts": ids.Now()}, cookie); rr.Code != 403 {
		t.Fatalf("read grant must not write: %d %s", rr.Code, rr.Body.String())
	}
	// Audit captured the grant write; admins can read it.
	rr = doAs(t, h, "GET", "/api/v1/audit?action=grants", nil, "root", "correct-horse-1")
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), "grants") {
		t.Fatalf("audit: %d %s", rr.Code, rr.Body.String())
	}
}

func TestEncryptionRequiredForNotifications(t *testing.T) {
	s := newServer(t, "", "")
	// Swap in a store with no box and the entrypoint's requirement on.
	store := notifications.New(s.DB, nil)
	store.AllowPrivateTargets = true
	store.RequireEncryption = true
	s.Notifications.Store = store
	h := s.Handler()
	rr := do(t, h, "POST", "/api/v1/sites", map[string]any{"domain": "enc.example.com"}, nil)
	if rr.Code != 201 {
		t.Fatalf("create site: %d %s", rr.Code, rr.Body.String())
	}
	var site struct{ ID string }
	_ = json.Unmarshal(rr.Body.Bytes(), &site)
	rr = do(t, h, "POST", "/api/v1/sites/"+site.ID+"/notifications", map[string]any{
		"name": "Hook", "channel": "webhook", "url": "https://hooks.example.com/x",
		"trigger": "event", "event_name": "signup",
	}, nil)
	if rr.Code != 422 || !strings.Contains(rr.Body.String(), "UMAGO_ENCRYPTION_KEY") {
		t.Fatalf("expected encryption refusal: %d %s", rr.Code, rr.Body.String())
	}
	_ = http.StatusOK
}

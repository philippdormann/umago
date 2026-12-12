package api

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/philippdormann/umago/server/internal/settings"
)

func mcpCall(h http.Handler, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{}`))
	req.RemoteAddr = "203.0.113.9:1234"
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
}

// enableMCP turns /mcp on: it is off by default, so tests that exercise an
// enabled endpoint opt in explicitly.
func enableMCP(t *testing.T, s *Server) {
	t.Helper()
	if err := s.Settings.Set(context.Background(), settings.KeyMCPEnabled, "true"); err != nil {
		t.Fatal(err)
	}
}

func TestMCPAuthRateLimitsRequests(t *testing.T) {
	s := newServer(t, "chris", "correct-horse")
	s.MCPToken = "sixteen-char-token-ok"
	enableMCP(t, s)
	h := s.mcpAuth(okHandler())

	for i := 0; i < mcpRequestsPerMinute; i++ {
		if rr := mcpCall(h, s.MCPToken); rr.Code != http.StatusNoContent {
			t.Fatalf("request %d: %d", i+1, rr.Code)
		}
	}
	rr := mcpCall(h, s.MCPToken)
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("over the limit: %d", rr.Code)
	}
	if rr.Header().Get("Retry-After") == "" {
		t.Fatal("429 should carry Retry-After")
	}
}

func TestMCPAuthRateLimitsFailedLogins(t *testing.T) {
	s := newServer(t, "chris", "correct-horse")
	s.MCPToken = "sixteen-char-token-ok"
	enableMCP(t, s)
	h := s.mcpAuth(okHandler())

	for i := 0; i < mcpAuthFailuresPerMinute; i++ {
		if rr := mcpCall(h, "wrong"); rr.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d: %d", i+1, rr.Code)
		}
	}
	rr := mcpCall(h, "wrong")
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("over the failure limit: %d", rr.Code)
	}
	if rr.Header().Get("Retry-After") == "" {
		t.Fatal("429 should carry Retry-After")
	}
	// A held valid credential keeps working: only guessing is throttled.
	if rr := mcpCall(h, s.MCPToken); rr.Code != http.StatusNoContent {
		t.Fatalf("valid token after failures: %d", rr.Code)
	}
}

func TestMCPAuthAuditsAccess(t *testing.T) {
	s := newServer(t, "chris", "correct-horse")
	s.MCPToken = "sixteen-char-token-ok"
	enableMCP(t, s)
	var buf bytes.Buffer
	s.Log = slog.New(slog.NewTextHandler(&buf, nil))
	h := s.mcpAuth(okHandler())

	if rr := mcpCall(h, s.MCPToken); rr.Code != http.StatusNoContent {
		t.Fatalf("env token: %d", rr.Code)
	}
	if rr := mcpCall(h, "wrong"); rr.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token: %d", rr.Code)
	}
	_, raw, err := s.Tokens.Create(context.Background(), "", "agent")
	if err != nil {
		t.Fatal(err)
	}
	if rr := mcpCall(h, raw); rr.Code != http.StatusNoContent {
		t.Fatalf("minted token: %d", rr.Code)
	}
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{}`))
	req.RemoteAddr = "203.0.113.9:1234"
	req.SetBasicAuth("chris", "correct-horse")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("admin login: %d", rr.Code)
	}

	logs := buf.String()
	for _, want := range []string{
		"msg=mcp.access", "credential=env_token",
		"msg=mcp.auth_failed", "reason=invalid_token",
		"credential=mcp_token",
		"credential=admin",
	} {
		if !strings.Contains(logs, want) {
			t.Fatalf("logs missing %q:\n%s", want, logs)
		}
	}
}

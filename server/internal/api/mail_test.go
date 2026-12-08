package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/umago/server/internal/mail"
)

type recordingSender struct{}

func (recordingSender) Send(context.Context, []string, string, string, string) error { return nil }

func TestMailReportSettings(t *testing.T) {
	s := newServer(t, "chris", "correct-horse")
	s.Mail = mail.New(s.DB, mail.Config{
		Host: "smtp.example.com", From: "umago@example.com", Location: time.UTC,
	}, recordingSender{})
	h := s.Handler()
	admin := func(method, path string, body any) *httptestRecorder {
		return doAs(t, h, method, path, body, "chris", "correct-horse")
	}

	rr := admin("POST", "/api/v1/sites", map[string]any{"domain": "example.com"})
	if rr.Code != 201 {
		t.Fatalf("create site: %d %s", rr.Code, rr.Body)
	}
	var site struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &site); err != nil || site.ID == "" {
		t.Fatalf("site id: %v %s", err, rr.Body)
	}
	path := "/api/v1/sites/" + site.ID + "/mail-report"

	if rr := do(t, h, "GET", path, nil, nil); rr.Code != 401 {
		t.Fatalf("unauthenticated read: %d", rr.Code)
	}
	rr = admin("GET", path, nil)
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"schedule":""`) || !strings.Contains(rr.Body.String(), `"smtp_configured":true`) {
		t.Fatalf("initial view: %d %s", rr.Code, rr.Body)
	}

	rr = admin("PATCH", path, map[string]any{"schedule": "weekly", "recipients": "A@example.com, b@example.com"})
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"schedule":"weekly"`) || !strings.Contains(rr.Body.String(), `"a@example.com, b@example.com"`) {
		t.Fatalf("patch: %d %s", rr.Code, rr.Body)
	}
	rr = admin("GET", path, nil)
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"schedule":"weekly"`) {
		t.Fatalf("read back: %d %s", rr.Code, rr.Body)
	}
	if rr := admin("PATCH", path, map[string]any{"schedule": "quarterly"}); rr.Code != 422 {
		t.Fatalf("bad schedule: %d %s", rr.Code, rr.Body)
	}
	if rr := admin("PATCH", path, map[string]any{"recipients": "nope"}); rr.Code != 422 {
		t.Fatalf("bad recipients: %d %s", rr.Code, rr.Body)
	}
	if rr := admin("DELETE", path, nil); rr.Code != 404 {
		t.Fatalf("unsupported method: %d", rr.Code)
	}
	if rr := admin("GET", "/api/v1/sites/site_missing/mail-report", nil); rr.Code != 404 {
		t.Fatalf("unknown site: %d", rr.Code)
	}
}

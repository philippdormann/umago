package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/umago/server/internal/notifications"
)

func notificationSite(t *testing.T, h http.Handler) siteView {
	t.Helper()
	rr := do(t, h, "POST", "/api/v1/sites", map[string]any{"name": "Example", "domain": "notify.example.com"}, nil)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create site: %d %s", rr.Code, rr.Body.String())
	}
	var site siteView
	_ = json.Unmarshal(rr.Body.Bytes(), &site)
	return site
}

func notificationCapture(t *testing.T, path string) (*httptest.Server, chan map[string]any) {
	t.Helper()
	ch := make(chan map[string]any, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		ch <- body
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv, ch
}

func awaitNotification(t *testing.T, ch chan map[string]any) map[string]any {
	t.Helper()
	select {
	case body := <-ch:
		return body
	case <-time.After(3 * time.Second):
		t.Fatal("no notification delivered")
		return nil
	}
}

func TestNotificationRuleCRUD(t *testing.T) {
	s := newServer(t, "", "")
	h := s.Handler()
	site := notificationSite(t, h)
	srv, ch := notificationCapture(t, "/hook/SECRET123")
	target := srv.URL + "/hook/SECRET123"

	created := do(t, h, "POST", "/api/v1/sites/"+site.ID+"/notifications", map[string]any{
		"name": "Alerts", "channel": "webhook", "url": target, "trigger": "event", "event_name": "signup",
		"props": map[string]any{"plan": "pro"}, "template": "{{site}}: {{metric}} {{value}} at {{time}}",
	}, nil)
	if created.Code != http.StatusCreated {
		t.Fatalf("create rule: %d %s", created.Code, created.Body.String())
	}
	if strings.Contains(created.Body.String(), "SECRET123") || !strings.Contains(created.Body.String(), `"url_set":true`) {
		t.Fatalf("create response leaked the target: %s", created.Body.String())
	}
	var rule notifications.Rule
	_ = json.Unmarshal(created.Body.Bytes(), &rule)
	if rule.ID == "" || rule.SiteID != site.ID || rule.URLHint != srv.URL+"/***" || !strings.HasPrefix(rule.TargetHash, "sha256:") {
		t.Fatalf("rule: %+v", rule)
	}

	list := do(t, h, "GET", "/api/v1/sites/"+site.ID+"/notifications", nil, nil)
	if list.Code != 200 || strings.Contains(list.Body.String(), "SECRET123") {
		t.Fatalf("list: %d %s", list.Code, list.Body.String())
	}
	var listing struct {
		Notifications []notifications.Rule `json:"notifications"`
	}
	_ = json.Unmarshal(list.Body.Bytes(), &listing)
	if len(listing.Notifications) != 1 || listing.Notifications[0].ID != rule.ID {
		t.Fatalf("list body: %s", list.Body.String())
	}
	if got := do(t, h, "GET", "/api/v1/sites/"+site.ID+"/notifications/"+rule.ID, nil, nil); got.Code != 200 || strings.Contains(got.Body.String(), "SECRET123") {
		t.Fatalf("get: %d %s", got.Code, got.Body.String())
	}

	updated := do(t, h, "PUT", "/api/v1/sites/"+site.ID+"/notifications/"+rule.ID, map[string]any{
		"name": "Renamed", "channel": "webhook", "trigger": "event", "event_name": "signup",
	}, nil)
	if updated.Code != 200 || !strings.Contains(updated.Body.String(), `"name":"Renamed"`) || !strings.Contains(updated.Body.String(), `"url_set":true`) {
		t.Fatalf("update: %d %s", updated.Code, updated.Body.String())
	}

	sent := do(t, h, "POST", "/api/v1/sites/"+site.ID+"/notifications/"+rule.ID+"/test", map[string]any{
		"event": "signup", "metric": "event", "value": "test-value", "time": "2026-12-08T10:00:00Z",
	}, nil)
	if sent.Code != http.StatusAccepted || strings.Contains(sent.Body.String(), "SECRET123") {
		t.Fatalf("test send: %d %s", sent.Code, sent.Body.String())
	}
	body := awaitNotification(t, ch)
	if body["site"] != "Example" || body["value"] != "test-value" || !strings.Contains(body["text"].(string), "Example: event test-value at 2026-12-08T10:00:00Z") {
		t.Fatalf("test payload: %+v", body)
	}

	if got := do(t, h, "DELETE", "/api/v1/sites/"+site.ID+"/notifications/"+rule.ID, nil, nil); got.Code != http.StatusNoContent {
		t.Fatalf("delete: %d", got.Code)
	}
	if got := do(t, h, "GET", "/api/v1/sites/"+site.ID+"/notifications/"+rule.ID, nil, nil); got.Code != http.StatusNotFound {
		t.Fatalf("get after delete: %d", got.Code)
	}
	bad := do(t, h, "POST", "/api/v1/sites/"+site.ID+"/notifications", map[string]any{"channel": "webhook", "trigger": "event"}, nil)
	if bad.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid rule: %d %s", bad.Code, bad.Body.String())
	}
}

func TestNotificationAuthRequired(t *testing.T) {
	s := newServer(t, "admin", "correct-horse")
	h := s.Handler()
	site := notificationSite(t, doAuthServer(h, t))
	path := "/api/v1/sites/" + site.ID + "/notifications"
	if rr := do(t, h, "GET", path, nil, nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("list without login: %d", rr.Code)
	}
	if rr := do(t, h, "POST", path, map[string]any{"channel": "webhook"}, nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("create without login: %d", rr.Code)
	}
}

func doAuthServer(h http.Handler, t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.SetBasicAuth("admin", "correct-horse")
		h.ServeHTTP(w, r)
	})
}

func TestNotificationEventDelivery(t *testing.T) {
	s := newServer(t, "", "")
	fixed := time.Date(2026, 12, 8, 11, 30, 0, 0, time.UTC)
	s.Now = func() time.Time { return fixed }
	h := s.Handler()
	site := notificationSite(t, h)
	srv, ch := notificationCapture(t, "/hook")
	if rr := do(t, h, "POST", "/api/v1/sites/"+site.ID+"/notifications", map[string]any{
		"channel": "slack", "url": srv.URL + "/hook", "trigger": "event", "event_name": "signup",
		"props": map[string]any{"plan": "pro"},
	}, nil); rr.Code != http.StatusCreated {
		t.Fatalf("rule: %d %s", rr.Code, rr.Body.String())
	}
	hit := func(plan string) {
		do(t, h, "POST", "/api/v1/collect", map[string]any{
			"s": site.ID, "n": "signup", "u": "https://notify.example.com/", "x": map[string]any{"plan": plan},
		}, map[string]string{"User-Agent": chromeMac, "X-Forwarded-For": "1.1.1.1"})
	}
	hit("free")
	hit("pro")
	_ = s.Writer.Flush()

	body := awaitNotification(t, ch)
	if body["text"] != "Example: event signup at 2026-12-08T11:30:00Z" {
		t.Fatalf("event payload: %+v", body)
	}
	if len(body) != 1 {
		t.Fatalf("slack payload shape: %+v", body)
	}
	select {
	case extra := <-ch:
		t.Fatalf("non-matching property delivered: %+v", extra)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestNotificationTrafficDelivery(t *testing.T) {
	s := newServer(t, "", "")
	fixed := time.Date(2026, 12, 8, 13, 0, 0, 0, time.UTC)
	h := s.Handler()
	site := notificationSite(t, h)
	srv, ch := notificationCapture(t, "/hook")
	if rr := do(t, h, "POST", "/api/v1/sites/"+site.ID+"/notifications", map[string]any{
		"channel": "webhook", "url": srv.URL + "/hook", "trigger": "traffic", "window": "hourly",
		"metric": "pageviews", "mode": "threshold", "threshold": 3,
	}, nil); rr.Code != http.StatusCreated {
		t.Fatalf("rule: %d %s", rr.Code, rr.Body.String())
	}
	// Hits land in the last complete hour; the rollup runs in the next one.
	s.Now = func() time.Time { return fixed.Add(-30 * time.Minute) }
	for i := 0; i < 3; i++ {
		do(t, h, "POST", "/api/v1/collect", map[string]any{
			"s": site.ID, "u": "https://notify.example.com/",
		}, map[string]string{"User-Agent": chromeMac, "X-Forwarded-For": "1.1.1.1"})
	}
	s.Now = func() time.Time { return fixed }
	if rr := do(t, h, "POST", "/api/v1/rollup", nil, nil); rr.Code != http.StatusNoContent {
		t.Fatalf("rollup: %d %s", rr.Code, rr.Body.String())
	}
	body := awaitNotification(t, ch)
	if body["site"] != "Example" || body["metric"] != "pageviews" || body["value"] != "3" || body["time"] != "2026-12-08T12" {
		t.Fatalf("traffic payload: %+v", body)
	}
	if !strings.Contains(body["text"].(string), "Example: pageviews 3 at 2026-12-08T12") {
		t.Fatalf("traffic text: %+v", body)
	}
	// A second rollup in the same period must not send again.
	if rr := do(t, h, "POST", "/api/v1/rollup", nil, nil); rr.Code != http.StatusNoContent {
		t.Fatalf("rollup again: %d", rr.Code)
	}
	select {
	case extra := <-ch:
		t.Fatalf("duplicate traffic alert: %+v", extra)
	case <-time.After(100 * time.Millisecond):
	}
}

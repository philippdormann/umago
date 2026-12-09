package notifications

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/secret"
	"github.com/philippdormann/umago/server/internal/sites"
)

func testDB(t *testing.T) *database.DB {
	t.Helper()
	db, err := database.OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func testSite(t *testing.T, db *database.DB) sites.Site {
	t.Helper()
	domain, name := "example.com", "Example"
	st, err := sites.New(db).Create(context.Background(), sites.Input{Domain: &domain, Name: &name})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func testStore(t *testing.T, db *database.DB) *Store {
	t.Helper()
	box, err := secret.New(make([]byte, secret.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	s := New(db, box)
	s.AllowPrivateTargets = true // tests use httptest servers on loopback
	return s
}

type captured struct {
	path   string
	method string
	body   map[string]any
	header http.Header
}

func capture(t *testing.T) (*httptest.Server, chan captured) {
	t.Helper()
	ch := make(chan captured, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		ch <- captured{path: r.URL.Path, method: r.Method, body: body, header: r.Header.Clone()}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv, ch
}

func await(t *testing.T, ch chan captured) captured {
	t.Helper()
	select {
	case got := <-ch:
		return got
	case <-time.After(3 * time.Second):
		t.Fatal("no delivery arrived")
		return captured{}
	}
}

func TestPayloadShapes(t *testing.T) {
	srv, ch := capture(t)
	ctx := context.Background()
	msg := Message{Site: "Example", Event: "signup", Metric: "event", Value: "signup", Time: "2026-12-08T10:00:00Z"}
	base := Rule{SiteName: "Example", Channel: ChannelSlack, URL: srv.URL, ChatID: "42",
		Token: "123:SECRET", Template: "{{site}}: {{metric}} {{value}} at {{time}}", Enabled: true}
	text := "Example: event signup at 2026-12-08T10:00:00Z"

	for _, tc := range []struct {
		channel string
		check   func(*testing.T, captured)
	}{
		{ChannelSlack, func(t *testing.T, c captured) {
			if len(c.body) != 1 || c.body["text"] != text {
				t.Fatalf("slack payload: %+v", c.body)
			}
		}},
		{ChannelMattermost, func(t *testing.T, c captured) {
			if c.body["text"] != text || c.body["username"] != "Umago" || len(c.body) != 2 {
				t.Fatalf("mattermost payload: %+v", c.body)
			}
		}},
		{ChannelTelegram, func(t *testing.T, c captured) {
			if c.body["chat_id"] != "42" || c.body["text"] != text || len(c.body) != 2 {
				t.Fatalf("telegram payload: %+v", c.body)
			}
			if !strings.HasSuffix(c.path, "/bot123:SECRET/sendMessage") {
				t.Fatalf("telegram target path: %q", c.path)
			}
		}},
		{ChannelWebhook, func(t *testing.T, c captured) {
			for k, want := range map[string]any{"site": "Example", "event": "signup", "metric": "event", "value": "signup", "time": msg.Time, "text": text} {
				if c.body[k] != want {
					t.Errorf("webhook %s = %v, want %v", k, c.body[k], want)
				}
			}
			if len(c.body) != 6 {
				t.Fatalf("webhook payload: %+v", c.body)
			}
		}},
	} {
		rule := base
		rule.Channel = tc.channel
		rule.ID = "ntf_" + rule.Channel
		rule.decorate()
		d := NewDispatcher(nil, discardLog())
		d.Client = srv.Client()
		d.Retries, d.Backoff = 0, time.Millisecond
		if err := d.Deliver(ctx, rule, msg); err != nil {
			t.Fatalf("%s deliver: %v", rule.Channel, err)
		}
		got := await(t, ch)
		if got.method != http.MethodPost || !strings.HasPrefix(got.header.Get("Content-Type"), "application/json") {
			t.Fatalf("%s request: %s %v", rule.Channel, got.method, got.header)
		}
		tc.check(t, got)
	}
}

func TestDeliveryRetriesAndLogs(t *testing.T) {
	var attempts int
	var logs bytes.Buffer
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	d := NewDispatcher(nil, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	d.Client, d.Retries, d.Backoff = srv.Client(), 2, time.Millisecond
	rule := Rule{ID: "ntf_retry", Channel: ChannelTelegram, URL: srv.URL, Token: "999:TOPSECRET", ChatID: "7"}
	rule.decorate()
	if err := d.Deliver(context.Background(), rule, Message{Site: "Example", Time: "now"}); err != nil {
		t.Fatalf("retry delivery: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("attempts: %d", attempts)
	}
	if strings.Contains(logs.String(), "TOPSECRET") || strings.Contains(logs.String(), rule.TargetHash) == false {
		t.Fatalf("logs must mark the target without exposing it: %s", logs.String())
	}
}

func TestRuleCRUDAndRedaction(t *testing.T) {
	db := testDB(t)
	st := testSite(t, db)
	store := testStore(t, db)
	ctx := context.Background()

	enabled := true
	rule, err := store.Create(ctx, st.ID, Input{
		Name: "Slack", Channel: ChannelSlack, Enabled: &enabled,
		URL: "https://hooks.example.com/services/SECRET123", Trigger: TriggerEvent,
		EventName: "signup", Props: map[string]any{"plan": "pro", "seats": 3},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !rule.Enabled || rule.Channel != ChannelSlack || rule.Trigger != TriggerEvent {
		t.Fatalf("created rule: %+v", rule)
	}
	if rule.Props["plan"] != "pro" || rule.Props["seats"] != "3" {
		t.Fatalf("filters: %+v", rule.Props)
	}
	b, _ := json.Marshal(rule)
	for _, secretText := range []string{"SECRET123", "hooks.example.com/services"} {
		if strings.Contains(string(b), secretText) {
			t.Fatalf("rule JSON leaked %q: %s", secretText, b)
		}
	}
	if !rule.URLSet || rule.URLHint != "https://hooks.example.com/***" || !strings.HasPrefix(rule.TargetHash, "sha256:") {
		t.Fatalf("redaction fields: %+v", rule)
	}
	var stored string
	_ = db.QueryRow(`SELECT url FROM notification_rules WHERE id = ?`, rule.ID).Scan(&stored)
	if !strings.HasPrefix(stored, "enc:v1:") {
		t.Fatalf("url not sealed at rest: %q", stored)
	}

	list, err := store.List(ctx, st.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %v %v", list, err)
	}
	got, err := store.Get(ctx, st.ID, rule.ID)
	if err != nil || got.URL != rule.URL {
		t.Fatalf("get: %v %v", got, err)
	}
	if _, err := store.Get(ctx, "wrong", rule.ID); err != ErrNotFound {
		t.Fatalf("get with wrong site: %v", err)
	}

	updated, err := store.Update(ctx, st.ID, rule.ID, Input{Name: "Renamed", Channel: ChannelSlack, Trigger: TriggerEvent, EventName: "signup"})
	if err != nil || updated.Name != "Renamed" || !updated.URLSet || updated.URL != rule.URL {
		t.Fatalf("update without secret: %+v %v", updated, err)
	}
	if updated.CreatedAt != rule.CreatedAt || updated.UpdatedAt == rule.UpdatedAt {
		t.Fatalf("timestamps: %+v", updated)
	}

	telegram, err := store.Create(ctx, st.ID, Input{Channel: ChannelTelegram, Token: "123:TOKEN", ChatID: "42", Trigger: TriggerTraffic,
		Window: WindowDaily, Metric: MetricVisitors, Mode: ModeSpike, SpikePercent: 50})
	if err != nil {
		t.Fatal(err)
	}
	tb, _ := json.Marshal(telegram)
	if strings.Contains(string(tb), "TOKEN") || !telegram.TokenSet || strings.Contains(telegram.TargetHash, "TOKEN") {
		t.Fatalf("telegram redaction: %s %+v", tb, telegram)
	}
	_ = db.QueryRow(`SELECT token FROM notification_rules WHERE id = ?`, telegram.ID).Scan(&stored)
	if !strings.HasPrefix(stored, "enc:v1:") {
		t.Fatalf("token not sealed at rest: %q", stored)
	}

	if _, err := store.Create(ctx, st.ID, Input{Channel: ChannelSlack, Trigger: TriggerEvent, EventName: "x"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing url: %v", err)
	}
	if _, err := store.Create(ctx, st.ID, Input{Channel: ChannelTelegram, URL: srvURL(t)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing token: %v", err)
	}

	if err := store.Delete(ctx, st.ID, rule.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(ctx, st.ID, rule.ID); err != ErrNotFound {
		t.Fatalf("deleted rule: %v", err)
	}
}

func srvURL(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestEventMatching(t *testing.T) {
	db := testDB(t)
	st := testSite(t, db)
	store := testStore(t, db)
	srv, ch := capture(t)
	logs := discardLog()
	ctx, cancel := context.WithCancel(context.Background())
	d := NewDispatcher(store, logs)
	d.Client, d.Retries, d.Backoff = srv.Client(), 0, time.Millisecond
	d.Start(ctx)
	defer func() { cancel(); d.Wait() }()

	if _, err := store.Create(ctx, st.ID, Input{Channel: ChannelWebhook, URL: srv.URL, Trigger: TriggerEvent,
		EventName: "signup", Props: map[string]any{"plan": "pro"}}); err != nil {
		t.Fatal(err)
	}
	d.Invalidate(st.ID)

	d.NotifyEvent(Candidate{SiteID: st.ID, Name: "login", Props: map[string]any{"plan": "pro"}, At: time.Now()})
	d.NotifyEvent(Candidate{SiteID: st.ID, Name: "signup", Props: map[string]any{"plan": "free"}, At: time.Now()})
	d.NotifyEvent(Candidate{SiteID: st.ID, Name: "signup", Props: map[string]any{"plan": "pro"}, At: time.Now()})
	select {
	case got := <-ch:
		if got.body["event"] != "signup" || got.body["value"] != "signup" || got.body["site"] != "Example" {
			t.Fatalf("event payload: %+v", got.body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("matching event was not delivered")
	}
	// The same rule cools down for a minute, so a fourth hit must not deliver.
	d.NotifyEvent(Candidate{SiteID: st.ID, Name: "signup", Props: map[string]any{"plan": "pro"}, At: time.Now()})
	select {
	case extra := <-ch:
		t.Fatalf("cooldown did not hold: %+v", extra)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestTrafficRules(t *testing.T) {
	db := testDB(t)
	st := testSite(t, db)
	store := testStore(t, db)
	srv, ch := capture(t)
	ctx, cancel := context.WithCancel(context.Background())
	d := NewDispatcher(store, discardLog())
	d.Client, d.Retries, d.Backoff = srv.Client(), 0, time.Millisecond
	d.Start(ctx)
	defer func() { cancel(); d.Wait() }()

	now := time.Date(2026, 12, 8, 10, 30, 0, 0, time.UTC)
	hour := now.Truncate(time.Hour).Add(-time.Hour)
	prev := hour.Add(-time.Hour)
	for _, row := range []struct {
		hour string
		pv   int
	}{
		{hour.Format("2006-01-02T15"), 12},
		{prev.Format("2006-01-02T15"), 5},
	} {
		if _, err := db.Exec(`INSERT INTO hourly_stats (site_id, hour, pageviews, visitors) VALUES (?,?,?,?)`, st.ID, row.hour, row.pv, row.pv); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Create(ctx, st.ID, Input{Channel: ChannelSlack, URL: srv.URL, Trigger: TriggerTraffic,
		Metric: MetricPageviews, Mode: ModeThreshold, Threshold: 10}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(ctx, st.ID, Input{Channel: ChannelWebhook, URL: srv.URL, Trigger: TriggerTraffic,
		Metric: MetricVisitors, Mode: ModeSpike, SpikePercent: 100}); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 2; i++ {
		if err := d.CheckRollups(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	texts, structured := 0, 0
	for i := 0; i < 2; i++ {
		got := await(t, ch)
		if site, ok := got.body["site"]; ok {
			structured++
			if site != "Example" || got.body["value"] != "12" || got.body["time"] != hour.Format("2006-01-02T15") {
				t.Fatalf("traffic payload %d: %+v", i, got.body)
			}
			continue
		}
		texts++
		if text, _ := got.body["text"].(string); !strings.Contains(text, "Example: pageviews 12 at ") {
			t.Fatalf("slack traffic payload %d: %+v", i, got.body)
		}
	}
	if texts != 1 || structured != 1 {
		t.Fatalf("expected one of each payload shape, got %d text and %d structured", texts, structured)
	}
	select {
	case extra := <-ch:
		t.Fatalf("duplicate traffic alert: %+v", extra)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestRenderTokens(t *testing.T) {
	msg := Message{Site: "Example", Event: "signup", Metric: "event", Value: "pro", Time: "2026-12-08T10:00:00Z"}
	got := Render("{{site}} saw {{event}} {{metric}}={{value}} at {{time}}", msg)
	want := "Example saw signup event=pro at 2026-12-08T10:00:00Z"
	if got != want {
		t.Fatalf("render: %q want %q", got, want)
	}
	if Render("", msg) != "Example: event pro at 2026-12-08T10:00:00Z" {
		t.Fatalf("default template: %q", Render("", msg))
	}
	if text := Render(strings.Repeat("x", maxMessageLen+50), msg); len(text) != maxMessageLen {
		t.Fatalf("template length: %d", len(text))
	}
}

func TestPrivateTargetsNeedOptIn(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	site := testSite(t, db)
	st := testStore(t, db)
	st.AllowPrivateTargets = false
	in := Input{Channel: ChannelWebhook, URL: "http://127.0.0.1:8080/hook", Trigger: TriggerEvent, EventName: "signup"}
	if _, err := st.Create(ctx, site.ID, in); !errors.Is(err, ErrInvalid) {
		t.Fatalf("private target: got %v, want ErrInvalid", err)
	}
	st.AllowPrivateTargets = true
	if _, err := st.Create(ctx, site.ID, in); err != nil {
		t.Fatalf("opted-in private target: %v", err)
	}
}

func TestDefaultClientIsGuarded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	rule := Rule{ID: "ntf_guard", Channel: ChannelWebhook, URL: srv.URL, Template: DefaultTemplate}
	d := NewDispatcher(nil, discardLog())
	d.Retries, d.Backoff = 0, time.Millisecond
	if err := d.Deliver(context.Background(), rule, Message{Site: "Example"}); err == nil {
		t.Fatal("default client delivered to a loopback target")
	}
}

func discardLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

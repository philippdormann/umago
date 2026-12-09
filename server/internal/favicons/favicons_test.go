package favicons

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/ids"
	"github.com/philippdormann/umago/server/internal/netguard"
)

func TestAllowed(t *testing.T) {
	blocked := []string{"127.0.0.1", "10.1.2.3", "192.168.1.1", "172.16.0.5", "169.254.169.254", "0.0.0.0", "::1", "fe80::1", "fc00::1", "100.64.0.1"}
	for _, s := range blocked {
		if netguard.Allowed(net.ParseIP(s)) {
			t.Errorf("%s should be blocked", s)
		}
	}
	for _, s := range []string{"93.184.216.34", "1.1.1.1", "2606:4700:4700::1111"} {
		if !netguard.Allowed(net.ParseIP(s)) {
			t.Errorf("%s should be allowed", s)
		}
	}
}

func TestParseIconLinks(t *testing.T) {
	base, _ := url.Parse("https://example.com/blog/post")
	html := `<html><head>
	<link rel="stylesheet" href="/a.css">
	<link rel="shortcut icon" href="/favicon.ico">
	<link rel='icon' type='image/png' sizes='32x32' href='/icons/32.png'>
	<LINK REL="apple-touch-icon" HREF="//cdn.example.com/apple.png">
	<link rel="icon" href="javascript:alert(1)">
	</head></html>`
	got := ParseIconLinks(base, html)
	want := []string{"https://example.com/icons/32.png", "https://example.com/favicon.ico", "https://cdn.example.com/apple.png", "https://example.com/favicon.ico"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
	if got := ParseIconLinks(base, "<html></html>"); len(got) != 1 || got[0] != "https://example.com/favicon.ico" {
		t.Fatalf("fallback: %v", got)
	}
}

// fakeTransport answers requests without touching the network.
type fakeTransport func(*http.Request) (*http.Response, error)

func (f fakeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func reply(r *http.Request, status int, ctype, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{ctype}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    r,
	}
}

func newFetcher(t *testing.T, rt http.RoundTripper) (*Fetcher, *database.DB) {
	t.Helper()
	db, err := database.OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f := New(db)
	f.client = &http.Client{Transport: rt}
	return f, db
}

func TestCachedCachesSuccess(t *testing.T) {
	const png = "\x89PNG\r\n\x1a\n0000"
	hits := 0
	f, _ := newFetcher(t, fakeTransport(func(r *http.Request) (*http.Response, error) {
		hits++
		switch r.URL.Path {
		case "/":
			return reply(r, 200, "text/html", `<link rel="icon" href="/icon.png?size=32">`), nil
		case "/icon.png":
			return reply(r, 200, "image/png", png), nil
		}
		return reply(r, 404, "text/plain", ""), nil
	}))
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	f.now = func() time.Time { return now }
	ctx := context.Background()
	got, ctype, err := f.Cached(ctx, "Example.COM")
	if err != nil || ctype != "image/png" || string(got) != png {
		t.Fatalf("first fetch: %q %q %v", got, ctype, err)
	}
	if hits != 2 {
		t.Fatalf("hits = %d, want 2", hits)
	}
	if _, _, err := f.Cached(ctx, "example.com"); err != nil {
		t.Fatalf("cache hit: %v", err)
	}
	if hits != 2 {
		t.Fatalf("cached call fetched again: hits = %d", hits)
	}
	now = now.Add(positive + time.Minute)
	if _, _, err := f.Cached(ctx, "example.com"); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if hits != 4 {
		t.Fatalf("stale entry not refreshed: hits = %d, want 4", hits)
	}
}

func TestCachedRemembersFailure(t *testing.T) {
	hits := 0
	f, _ := newFetcher(t, fakeTransport(func(r *http.Request) (*http.Response, error) {
		hits++
		return nil, errors.New("connection refused")
	}))
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	f.now = func() time.Time { return now }
	ctx := context.Background()
	if _, _, err := f.Cached(ctx, "down.example"); err == nil {
		t.Fatal("want an error")
	}
	first := hits
	if first == 0 {
		t.Fatal("nothing fetched")
	}
	if _, _, err := f.Cached(ctx, "down.example"); err == nil {
		t.Fatal("want the cached error")
	}
	if hits != first {
		t.Fatalf("failure not cached: hits = %d, want %d", hits, first)
	}
	now = now.Add(negative + time.Minute)
	if _, _, err := f.Cached(ctx, "down.example"); err == nil {
		t.Fatal("want an error after retry")
	}
	if hits == first {
		t.Fatal("stale failure not retried")
	}
}

func TestCachedRejectsURLsAndQuery(t *testing.T) {
	f, _ := newFetcher(t, fakeTransport(func(r *http.Request) (*http.Response, error) {
		t.Fatalf("unexpected fetch of %s", r.URL)
		return nil, errors.New("unreachable")
	}))
	for _, host := range []string{"", "example.com?token=secret", "https://example.com", "example.com/path", "user@example.com", "example.com:8080"} {
		if _, _, err := f.Cached(context.Background(), host); err == nil {
			t.Errorf("%q should be rejected", host)
		}
	}
}

func TestPrune(t *testing.T) {
	f, db := newFetcher(t, nil)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	f.now = func() time.Time { return now }
	ctx := context.Background()
	for host, at := range map[string]time.Time{
		"old.example":   now.Add(-positive - time.Hour),
		"fresh.example": now.Add(-time.Hour),
	} {
		if _, err := db.ExecContext(ctx, `INSERT INTO favicons (host, data, type, fetched_at, failed) VALUES (?,?,?,?,?)`, host, nil, "", ids.Format(at), 0); err != nil {
			t.Fatal(err)
		}
	}
	n, err := f.Prune(ctx)
	if err != nil || n != 1 {
		t.Fatalf("Prune() = %d, %v; want 1, nil", n, err)
	}
	var left int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM favicons`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 1 {
		t.Fatalf("rows left = %d, want 1", left)
	}
}

func TestFetchErrorsOmitURL(t *testing.T) {
	f, _ := newFetcher(t, fakeTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/" {
			return reply(r, 200, "text/html", `<link rel="icon" href="/icon.png?token=secret">`), nil
		}
		return nil, &url.Error{Op: "Get", URL: r.URL.String(), Err: errors.New("connection refused")}
	}))
	_, _, err := f.ForDomain(context.Background(), "example.com")
	if err == nil {
		t.Fatal("want an error")
	}
	if strings.Contains(err.Error(), "token=secret") || strings.Contains(err.Error(), "https://") {
		t.Fatalf("error leaks the URL: %v", err)
	}
}

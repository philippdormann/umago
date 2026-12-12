package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func get(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	rr := httptest.NewRecorder()
	Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
	return rr
}

func TestMissingAssetIs404(t *testing.T) {
	rr := get(t, "/assets/does-not-exist.js")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("missing asset: got %d, want 404 (body %q)", rr.Code, rr.Body.String())
	}
	rr = get(t, "/assets/maplibre-gl-worker.mjs")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("missing worker asset: got %d, want 404", rr.Code)
	}
}

func TestSpaFallbackStillServesApp(t *testing.T) {
	// In this checkout dist holds only .gitkeep, so the placeholder page is
	// served; a built dist serves index.html. Either way app routes must not
	// 404 — only /assets/* misses do.
	for _, p := range []string{"/", "/s/site_123", "/settings"} {
		rr := get(t, p)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s: got %d, want 200", p, rr.Code)
		}
		if ct := rr.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
			t.Fatalf("%s: Content-Type %q, want text/html", p, ct)
		}
	}
}

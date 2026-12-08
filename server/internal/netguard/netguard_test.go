package netguard

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAllowed(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "::1", "10.0.0.1", "172.16.0.1", "192.168.1.1", "169.254.1.1", "100.64.0.1", "0.0.0.0", "224.0.0.1"} {
		if Allowed(net.ParseIP(s)) {
			t.Errorf("%s should be blocked", s)
		}
	}
	for _, s := range []string{"1.1.1.1", "8.8.8.8", "2001:4860:4860::8888"} {
		if !Allowed(net.ParseIP(s)) {
			t.Errorf("%s should be allowed", s)
		}
	}
	if Allowed(nil) {
		t.Error("nil IP should be blocked")
	}
}

func TestValidTarget(t *testing.T) {
	for _, raw := range []string{
		"http://example.com/hook", "https://hooks.example.com/a?b=c",
		"ftp://example.com", "http://", "https://user:pass@example.com", "http://example.com:99999",
	} {
		want := raw == "http://example.com/hook" || raw == "https://hooks.example.com/a?b=c"
		if got := ValidTarget(raw); got != want {
			t.Errorf("ValidTarget(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestClientBlocksLoopback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := Client(time.Second).Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("want blocked loopback target, got %v", err)
	}
}

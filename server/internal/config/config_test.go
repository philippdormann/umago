package config

import (
	"os"
	"strings"
	"testing"
)

// clearUmagoEnv unsets every UMAGO_* variable for the duration of the test so
// Load only sees what the test sets.
func clearUmagoEnv(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if !strings.HasPrefix(k, "UMAGO_") {
			continue
		}
		v := os.Getenv(k)
		if err := os.Unsetenv(k); err != nil {
			t.Fatalf("unset %s: %v", k, err)
		}
		t.Cleanup(func() { _ = os.Setenv(k, v) })
	}
}

func TestLoadSecureCookies(t *testing.T) {
	// Neutralize the environment so the test only sees what it sets.
	for _, k := range []string{
		"UMAGO_ADMIN_USER", "UMAGO_ADMIN_PASSWORD", "UMAGO_MCP_TOKEN",
		"UMAGO_GOOGLE_CLIENT_ID", "UMAGO_GOOGLE_CLIENT_SECRET",
		"UMAGO_RETENTION_DAYS", "UMAGO_PORT", "UMAGO_GEOIP_MODE",
		"UMAGO_GEOIP_SOURCE", "UMAGO_SECURE_COOKIES",
		"UMAGO_TRUST_PROXY",
	} {
		t.Setenv(k, "")
	}

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SecureCookiesSet {
		t.Fatal("SecureCookiesSet = true without UMAGO_SECURE_COOKIES")
	}

	t.Setenv("UMAGO_SECURE_COOKIES", "true")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.SecureCookies || !cfg.SecureCookiesSet {
		t.Fatalf("got %v/%v, want true/true", cfg.SecureCookies, cfg.SecureCookiesSet)
	}

	t.Setenv("UMAGO_SECURE_COOKIES", "false")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SecureCookies || !cfg.SecureCookiesSet {
		t.Fatalf("got %v/%v, want false/true", cfg.SecureCookies, cfg.SecureCookiesSet)
	}

	t.Setenv("UMAGO_SECURE_COOKIES", "maybe")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "UMAGO_SECURE_COOKIES") {
		t.Fatalf("err = %v, want UMAGO_SECURE_COOKIES error", err)
	}
}

func TestLoadTrustProxy(t *testing.T) {
	clearUmagoEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.TrustProxy {
		t.Fatal("TrustProxy should default to true")
	}

	t.Setenv("UMAGO_TRUST_PROXY", "false")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.TrustProxy {
		t.Fatal("TrustProxy should be false when UMAGO_TRUST_PROXY=false")
	}

	t.Setenv("UMAGO_TRUST_PROXY", "true")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.TrustProxy {
		t.Fatal("TrustProxy should be true when UMAGO_TRUST_PROXY=true")
	}
}

func TestLoadTrustProxyInvalid(t *testing.T) {
	clearUmagoEnv(t)
	t.Setenv("UMAGO_TRUST_PROXY", "maybe")
	if _, err := Load(); err == nil {
		t.Fatal("Load should reject a non-boolean UMAGO_TRUST_PROXY")
	}
}

func TestEnvBool(t *testing.T) {
	t.Setenv("UMAGO_TEST_BOOL", "")
	if b, err := envBool("UMAGO_TEST_BOOL", true); err != nil || !b {
		t.Fatalf("empty value should keep the default, got %v, %v", b, err)
	}
	t.Setenv("UMAGO_TEST_BOOL", "0")
	if b, err := envBool("UMAGO_TEST_BOOL", true); err != nil || b {
		t.Fatalf("0 should parse as false, got %v, %v", b, err)
	}
	t.Setenv("UMAGO_TEST_BOOL", "nope")
	if _, err := envBool("UMAGO_TEST_BOOL", true); err == nil {
		t.Fatal("invalid value should return an error")
	}
}

package config

import (
	"strings"
	"testing"
)

func TestLoadSecureCookies(t *testing.T) {
	// Neutralize the environment so the test only sees what it sets.
	for _, k := range []string{
		"UMAGO_ADMIN_USER", "UMAGO_ADMIN_PASSWORD", "UMAGO_MCP_TOKEN",
		"UMAGO_GOOGLE_CLIENT_ID", "UMAGO_GOOGLE_CLIENT_SECRET",
		"UMAGO_RETENTION_DAYS", "UMAGO_PORT", "UMAGO_GEOIP_MODE",
		"UMAGO_GEOIP_SOURCE", "UMAGO_SECURE_COOKIES",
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

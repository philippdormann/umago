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
	// Existing tests exercise non-auth settings; opt into open mode
	// explicitly (TestFailClosed overrides this).
	t.Setenv("UMAGO_ALLOW_OPEN", "true")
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
	t.Setenv("UMAGO_ALLOW_OPEN", "true")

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

func TestLoadMailReports(t *testing.T) {
	clearUmagoEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SMTPPort != 587 || cfg.SMTPTLS != "starttls" || cfg.ReportTimezone != "UTC" {
		t.Fatalf("defaults: port=%d tls=%q tz=%q", cfg.SMTPPort, cfg.SMTPTLS, cfg.ReportTimezone)
	}
	if cfg.SMTPHost != "" || cfg.SMTPFrom != "" {
		t.Fatal("SMTP should be unset by default")
	}

	t.Setenv("UMAGO_SMTP_HOST", "smtp.example.com")
	t.Setenv("UMAGO_SMTP_PORT", "465")
	t.Setenv("UMAGO_SMTP_USER", "reports@example.com")
	t.Setenv("UMAGO_SMTP_PASSWORD", "secret")
	t.Setenv("UMAGO_SMTP_FROM", "umago@example.com")
	t.Setenv("UMAGO_SMTP_TLS", " TLS ")
	t.Setenv("UMAGO_REPORT_TIMEZONE", "Europe/Berlin")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SMTPHost != "smtp.example.com" || cfg.SMTPPort != 465 || cfg.SMTPUser != "reports@example.com" ||
		cfg.SMTPPassword != "secret" || cfg.SMTPFrom != "umago@example.com" || cfg.SMTPTLS != "tls" ||
		cfg.ReportTimezone != "Europe/Berlin" {
		t.Fatalf("loaded: %+v", cfg)
	}

	for _, tc := range []struct{ key, value string }{
		{"UMAGO_SMTP_PORT", "nope"},
		{"UMAGO_SMTP_TLS", "ssl"},
		{"UMAGO_REPORT_TIMEZONE", "Mars/Olympus"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			if _, err := Load(); err == nil {
				t.Fatalf("%s=%q should be rejected", tc.key, tc.value)
			}
		})
	}
}

func TestNotificationsPrivateTargets(t *testing.T) {
	clearUmagoEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.NotificationsAllowPrivateTargets {
		t.Fatal("private webhook targets should be off by default")
	}
	t.Setenv("UMAGO_NOTIFICATIONS_ALLOW_PRIVATE_TARGETS", "true")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.NotificationsAllowPrivateTargets {
		t.Fatal("UMAGO_NOTIFICATIONS_ALLOW_PRIVATE_TARGETS=true should be honoured")
	}
	t.Setenv("UMAGO_NOTIFICATIONS_ALLOW_PRIVATE_TARGETS", "maybe")
	if _, err := Load(); err == nil {
		t.Fatal("Load should reject a non-boolean private-target setting")
	}
}

func TestFailClosed(t *testing.T) {
	clearUmagoEnv(t)
	t.Setenv("UMAGO_ALLOW_OPEN", "")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "UMAGO_ALLOW_OPEN") {
		t.Fatalf("no-login Load err = %v, want UMAGO_ALLOW_OPEN guidance", err)
	}
	t.Setenv("UMAGO_ADMIN_USER", "admin")
	t.Setenv("UMAGO_ADMIN_PASSWORD", "change-me-please")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "well-known default") {
		t.Fatalf("weak password err = %v", err)
	}
	// The exact placeholder from .env.example must also be refused.
	t.Setenv("UMAGO_ADMIN_PASSWORD", "replace-with-a-unique-password")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "well-known default") {
		t.Fatalf("sample-env password err = %v", err)
	}
	t.Setenv("UMAGO_ADMIN_PASSWORD", "a-real-unique-password")
	if _, err := Load(); err != nil {
		t.Fatalf("strong password: %v", err)
	}
	t.Setenv("UMAGO_METRICS_TOKEN", "short")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "UMAGO_METRICS_TOKEN") {
		t.Fatalf("short metrics token err = %v", err)
	}
	t.Setenv("UMAGO_METRICS_TOKEN", "0123456789abcdef")
	t.Setenv("UMAGO_OIDC_ISSUER_URL", "https://idp.example.com")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "UMAGO_OIDC") {
		t.Fatalf("partial OIDC err = %v", err)
	}
	// Leader election defaults on with Postgres, off with SQLite.
	t.Setenv("UMAGO_OIDC_ISSUER_URL", "")
	t.Setenv("UMAGO_DATABASE_URL", "postgres://u:p@db:5432/umago")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.LeaderElection {
		t.Fatal("leader election should default on for Postgres")
	}
}

// The compose files inject every optional variable as set-but-empty
// (`${VAR:-}`); Load must treat those as unset and keep the defaults.
func TestLoadEmptyEnvKeepsDefaults(t *testing.T) {
	clearUmagoEnv(t)
	for _, k := range []string{
		"UMAGO_OIDC_DEFAULT_ROLE", "UMAGO_OIDC_GROUP_CLAIM",
		"UMAGO_WEBAUTHN_RP_NAME", "UMAGO_LOG_LEVEL", "UMAGO_DATABASE_PATH",
	} {
		t.Setenv(k, "")
	}
	cfg, err := Load()
	if err != nil {
		t.Fatalf("set-but-empty env should load: %v", err)
	}
	if cfg.OIDCDefaultRole != "viewer" || cfg.OIDCGroupClaim != "groups" ||
		cfg.WebAuthnRPName != "Umago" || cfg.LogLevel != "info" ||
		cfg.DatabasePath != "/data/umago.db" {
		t.Fatalf("defaults lost: role=%q claim=%q rpName=%q logLevel=%q dbPath=%q",
			cfg.OIDCDefaultRole, cfg.OIDCGroupClaim, cfg.WebAuthnRPName, cfg.LogLevel, cfg.DatabasePath)
	}

	t.Setenv("UMAGO_OIDC_DEFAULT_ROLE", "superuser")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "UMAGO_OIDC_DEFAULT_ROLE") {
		t.Fatalf("invalid role err = %v, want UMAGO_OIDC_DEFAULT_ROLE error", err)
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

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

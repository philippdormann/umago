package config

import (
	"os"
	"strings"
	"testing"
)

// clearEnv blanks every UMAGO_ variable so a developer's shell cannot leak
// into Load's validation.
func clearEnv(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "UMAGO_") {
			t.Setenv(k, "")
		}
	}
}

func TestLoadMCPToken(t *testing.T) {
	tests := []struct {
		name    string
		token   string
		want    string
		wantErr bool
	}{
		{name: "unset", token: "", want: ""},
		{name: "too short", token: strings.Repeat("a", 15), wantErr: true},
		{name: "minimum", token: strings.Repeat("a", 16), want: strings.Repeat("a", 16)},
		{name: "trimmed", token: "  " + strings.Repeat("a", 16) + "  ", want: strings.Repeat("a", 16)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("UMAGO_MCP_TOKEN", tt.token)
			c, err := Load()
			if tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), "UMAGO_MCP_TOKEN") {
					t.Fatalf("want UMAGO_MCP_TOKEN error, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.MCPToken != tt.want {
				t.Fatalf("token = %q, want %q", c.MCPToken, tt.want)
			}
		})
	}
}

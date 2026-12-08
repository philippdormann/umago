package events

import (
	"strings"
	"testing"
)

func TestParsePropsDecodes(t *testing.T) {
	for _, raw := range []string{"", "   ", "null", "not json", `["a"]`} {
		if got := ParseProps([]byte(raw), PropsOptions{}); got != nil {
			t.Fatalf("ParseProps(%q) = %v, want nil", raw, got)
		}
	}
	got := ParseProps([]byte(`{"plan":"pro","seats":3}`), PropsOptions{})
	if got["plan"] != "pro" || got["seats"] != float64(3) {
		t.Fatalf("props: %v", got)
	}
}

func TestParsePropsMaxBytes(t *testing.T) {
	small := []byte(`{"k":"v"}`)
	if got := ParseProps(small, PropsOptions{MaxBytes: len(small)}); got["k"] != "v" {
		t.Fatalf("payload at the limit was dropped: %v", got)
	}
	if got := ParseProps(small, PropsOptions{MaxBytes: len(small) - 1}); got != nil {
		t.Fatalf("oversized payload kept: %v", got)
	}

	// The zero value applies DefaultMaxPropsBytes.
	big := []byte(`{"k":"` + strings.Repeat("x", DefaultMaxPropsBytes) + `"}`)
	if got := ParseProps(big, PropsOptions{}); got != nil {
		t.Fatalf("default limit did not drop %d bytes", len(big))
	}
	if got := ParseProps(big, PropsOptions{MaxBytes: len(big)}); got["k"] == nil {
		t.Fatal("raised limit still dropped the payload")
	}
}

func TestParsePropsAllowedKeys(t *testing.T) {
	raw := []byte(`{"plan":"pro","seats":3,"meta":{"src":"ad","secret":"x"}}`)
	cases := []struct {
		name    string
		allowed []string
		want    map[string]any
	}{
		{"top level", []string{"plan"}, map[string]any{"plan": "pro"}},
		{"parent keeps subtree", []string{"meta"}, map[string]any{"meta": map[string]any{"src": "ad", "secret": "x"}}},
		{"leaf inside object", []string{"meta.src"}, map[string]any{"meta": map[string]any{"src": "ad"}}},
		{"several", []string{"seats", "meta.secret"}, map[string]any{"seats": float64(3), "meta": map[string]any{"secret": "x"}}},
		{"trimmed", []string{" plan "}, map[string]any{"plan": "pro"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseProps(raw, PropsOptions{AllowedKeys: tc.allowed})
			if len(got) != len(tc.want) {
				t.Fatalf("props: %v, want %v", got, tc.want)
			}
			for k, want := range tc.want {
				switch w := want.(type) {
				case map[string]any:
					gotObj, ok := got[k].(map[string]any)
					if !ok || len(gotObj) != len(w) {
						t.Fatalf("%s: %v, want %v", k, got[k], w)
					}
					for k2, v2 := range w {
						if gotObj[k2] != v2 {
							t.Fatalf("%s.%s: %v, want %v", k, k2, gotObj[k2], v2)
						}
					}
				default:
					if got[k] != want {
						t.Fatalf("%s: %v, want %v", k, got[k], want)
					}
				}
			}
		})
	}
	if got := ParseProps(raw, PropsOptions{AllowedKeys: []string{"missing"}}); got != nil {
		t.Fatalf("nothing allowed but kept: %v", got)
	}
}

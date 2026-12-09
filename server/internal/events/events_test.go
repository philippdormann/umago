package events

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCapString(t *testing.T) {
	if got := CapString("  hello  ", 500); got != "hello" {
		t.Fatalf("trim: %q", got)
	}
	if got := CapString("hello", 5); got != "hello" {
		t.Fatalf("exact cap changed: %q", got)
	}
	// Byte 4 falls inside the second é (bytes 3-4), so the result must stop
	// at the previous boundary, not store invalid UTF-8.
	got := CapString("aééé", 4)
	if want := "aé"; got != want || !utf8.ValidString(got) {
		t.Fatalf("multibyte: %q, want %q (valid=%v)", got, want, utf8.ValidString(got))
	}
}

func TestDistinctID(t *testing.T) {
	if got := DistinctID("  user-123  "); got != "user-123" {
		t.Fatalf("trim: %q", got)
	}
	if got := DistinctID(""); got != "" {
		t.Fatalf("empty: %q", got)
	}
	exact := strings.Repeat("u", MaxDistinctIDLen)
	if got := DistinctID(exact); got != exact {
		t.Fatalf("exact cap changed: %d bytes", len(got))
	}
	if got := DistinctID(strings.Repeat("u", MaxDistinctIDLen+10)); len(got) != MaxDistinctIDLen {
		t.Fatalf("cap: %d bytes, want %d", len(got), MaxDistinctIDLen)
	}
	// One ASCII byte plus 25 two-byte runes: byte 50 falls inside a rune, so
	// the result must stop at the previous boundary, not store invalid UTF-8.
	multi := "a" + strings.Repeat("é", 25)
	got := DistinctID(multi)
	if len(got) > MaxDistinctIDLen || !utf8.ValidString(got) {
		t.Fatalf("multibyte: %q (%d bytes, valid=%v)", got, len(got), utf8.ValidString(got))
	}
}

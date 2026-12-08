package secret

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

func testKey() []byte { return bytes.Repeat([]byte("k"), KeySize) }

func TestSealOpenRoundTrip(t *testing.T) {
	box, err := New(testKey())
	if err != nil {
		t.Fatal(err)
	}
	for _, plain := range []string{"rt-1", "a refresh token with spaces and ünïcode", strings.Repeat("x", 4096)} {
		sealed, err := box.Seal(plain)
		if err != nil {
			t.Fatalf("seal %q: %v", plain, err)
		}
		if sealed == plain || !Encrypted(sealed) || strings.Contains(sealed, plain) {
			t.Fatalf("sealed value must hide %q: %q", plain, sealed)
		}
		got, err := box.Open(sealed)
		if err != nil || got != plain {
			t.Fatalf("open: got %q, %v; want %q", got, err, plain)
		}
	}
	// Every seal uses a fresh nonce, so equal plaintexts differ.
	a, _ := box.Seal("same")
	b, _ := box.Seal("same")
	if a == b {
		t.Fatal("sealing twice must not produce the same ciphertext")
	}
}

func TestOpenPlaintextPassesThrough(t *testing.T) {
	box, _ := New(testKey())
	for _, b := range []*Box{box, nil} {
		got, err := b.Open("legacy-plaintext-token")
		if err != nil || got != "legacy-plaintext-token" {
			t.Fatalf("legacy value: got %q, %v", got, err)
		}
	}
}

func TestSealWithoutBoxStaysPlaintext(t *testing.T) {
	var box *Box
	got, err := box.Seal("rt-1")
	if err != nil || got != "rt-1" {
		t.Fatalf("nil box: got %q, %v", got, err)
	}
	if got, _ := box.Seal(""); got != "" {
		t.Fatalf("empty: got %q", got)
	}
}

func TestOpenSealedWithoutKey(t *testing.T) {
	box, _ := New(testKey())
	sealed, _ := box.Seal("rt-1")
	if _, err := (*Box)(nil).Open(sealed); !errors.Is(err, ErrNoKey) {
		t.Fatalf("want ErrNoKey, got %v", err)
	}
}

func TestOpenWrongKey(t *testing.T) {
	box, _ := New(testKey())
	other, _ := New(bytes.Repeat([]byte("j"), KeySize))
	sealed, _ := box.Seal("rt-1")
	if _, err := other.Open(sealed); err == nil {
		t.Fatal("a different key must not decrypt")
	}
}

func TestOpenTamperedValue(t *testing.T) {
	box, _ := New(testKey())
	sealed, _ := box.Seal("rt-1")
	tampered := sealed[:len(sealed)-2] + "AA"
	if _, err := box.Open(tampered); err == nil {
		t.Fatal("tampered ciphertext must not decrypt")
	}
	if _, err := box.Open("enc:v1:not-base64!"); err == nil {
		t.Fatal("malformed value must not decrypt")
	}
	if _, err := box.Open("enc:v1:"); err == nil {
		t.Fatal("truncated value must not decrypt")
	}
}

func TestParseKey(t *testing.T) {
	key := testKey()
	valid := []string{
		base64.StdEncoding.EncodeToString(key),
		base64.RawStdEncoding.EncodeToString(key),
		base64.URLEncoding.EncodeToString(key),
		base64.RawURLEncoding.EncodeToString(key),
		hex.EncodeToString(key),
		"  " + hex.EncodeToString(key) + "\n",
	}
	for _, s := range valid {
		got, err := ParseKey(s)
		if err != nil || !bytes.Equal(got, key) {
			t.Fatalf("parse %q: got %d bytes, %v", s, len(got), err)
		}
	}
	for _, bad := range []string{"short", strings.Repeat("z", 64), base64.StdEncoding.EncodeToString([]byte("too short"))} {
		if _, err := ParseKey(bad); err == nil {
			t.Fatalf("parse %q: want error", bad)
		}
	}
	if got, err := ParseKey(""); got != nil || err != nil {
		t.Fatalf("empty key: got %v, %v", got, err)
	}
	if box, err := FromString(""); box != nil || err != nil {
		t.Fatalf("empty box: got %v, %v", box, err)
	}
}

func TestNewRejectsWrongSize(t *testing.T) {
	if _, err := New([]byte("short")); err == nil {
		t.Fatal("want error for a short key")
	}
}

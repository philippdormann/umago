// Package secret seals small secrets before they are stored, so a database
// dump or backup does not expose OAuth tokens and similar credentials.
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// KeySize is the AES-256 key length in bytes.
const KeySize = 32

// prefix marks a sealed value and its scheme version. Values without it
// predate encryption and are read as plaintext.
const prefix = "enc:v1:"

// ErrNoKey is returned when a sealed value is opened without a configured key.
var ErrNoKey = errors.New("value is encrypted but no encryption key is configured")

// Box seals and opens secrets with AES-256-GCM. A nil Box means encryption is
// not configured: Seal passes plaintext through and Open refuses sealed values.
type Box struct{ aead cipher.AEAD }

// New returns a Box for key, which must be KeySize bytes.
func New(key []byte) (*Box, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("encryption key must be %d bytes, got %d", KeySize, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

// FromString parses a key written as standard or URL-safe base64, or as hex.
// An empty string returns a nil Box, meaning encryption is disabled.
func FromString(s string) (*Box, error) {
	key, err := ParseKey(s)
	if err != nil || key == nil {
		return nil, err
	}
	return New(key)
}

// ParseKey decodes a key written as standard or URL-safe base64, or as hex.
// An empty string returns nil, nil.
func ParseKey(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	if len(s) == 2*KeySize {
		if b, err := hex.DecodeString(s); err == nil {
			return b, nil
		}
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(s); err == nil && len(b) == KeySize {
			return b, nil
		}
	}
	return nil, fmt.Errorf("key must be %d bytes encoded as base64 or %d hex characters", KeySize, 2*KeySize)
}

// Seal encrypts plaintext. A nil Box or an empty plaintext is returned
// unchanged, so "not set" columns keep round-tripping.
func (b *Box) Seal(plaintext string) (string, error) {
	if b == nil || plaintext == "" {
		return plaintext, nil
	}
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	out := b.aead.Seal(nonce, nonce, []byte(plaintext), []byte(prefix))
	return prefix + base64.RawURLEncoding.EncodeToString(out), nil
}

// Open decrypts a value produced by Seal. Plaintext values written before
// encryption was enabled are returned unchanged, so old rows keep working.
func (b *Box) Open(value string) (string, error) {
	if !Encrypted(value) {
		return value, nil
	}
	if b == nil {
		return "", ErrNoKey
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(value, prefix))
	if err != nil {
		return "", fmt.Errorf("decode encrypted value: %w", err)
	}
	if len(raw) < b.aead.NonceSize() {
		return "", errors.New("encrypted value is truncated")
	}
	nonce, ciphertext := raw[:b.aead.NonceSize()], raw[b.aead.NonceSize():]
	plain, err := b.aead.Open(nil, nonce, ciphertext, []byte(prefix))
	if err != nil {
		return "", errors.New("cannot decrypt value: wrong encryption key or corrupted data")
	}
	return string(plain), nil
}

// Encrypted reports whether value was produced by Seal.
func Encrypted(value string) bool { return strings.HasPrefix(value, prefix) }

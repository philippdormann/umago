package oidc

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	testClientID     = "test-client"
	testClientSecret = "test-secret"
	testRedirect     = "http://localhost:8080/auth/callback"
	testNonce        = "test-nonce"
	testKID          = "test-key-1"
)

// testProvider serves discovery, JWKS and token endpoints over httptest.
// The `code` form value selects token behaviours: "good" (default),
// "expired", "wrongaud", "badsig".
type testProvider struct {
	key *rsa.PrivateKey
}

func newTestProvider(t *testing.T) (*httptest.Server, *Client) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	p := &testProvider{key: key}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", p.handleDiscovery)
	mux.HandleFunc("/jwks", p.handleJWKS)
	mux.HandleFunc("/token", p.handleToken)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	client := New(Config{
		Issuer:       srv.URL,
		ClientID:     testClientID,
		ClientSecret: testClientSecret,
		RedirectURL:  testRedirect,
		// Scopes and GroupClaim left empty to exercise defaults.
	})
	return srv, client.WithHTTPClient(srv.Client())
}

func issuerOf(r *http.Request) string { return "http://" + r.Host }

func (p *testProvider) handleDiscovery(w http.ResponseWriter, r *http.Request) {
	iss := issuerOf(r)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"issuer":                                iss,
		"authorization_endpoint":                iss + "/authorize",
		"token_endpoint":                        iss + "/token",
		"jwks_uri":                              iss + "/jwks",
		"response_types_supported":              []string{"code"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"client_secret_post"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
	})
}

func (p *testProvider) handleJWKS(w http.ResponseWriter, r *http.Request) {
	pub := p.key.Public().(*rsa.PublicKey)
	var eBuf [4]byte
	binary.BigEndian.PutUint32(eBuf[:], uint32(pub.E))
	eBytes := eBuf[:]
	for len(eBytes) > 1 && eBytes[0] == 0 {
		eBytes = eBytes[1:]
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"keys": []map[string]any{
			{
				"kty": "RSA",
				"use": "sig",
				"alg": "RS256",
				"kid": testKID,
				"n":   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
				"e":   base64.RawURLEncoding.EncodeToString(eBytes),
			},
		},
	})
}

func (p *testProvider) handleToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseForm(); err != nil {
		writeTokenError(w, "invalid_request", "parse form: "+err.Error())
		return
	}
	if r.Form.Get("grant_type") != "authorization_code" {
		writeTokenError(w, "unsupported_grant_type", "grant_type="+r.Form.Get("grant_type"))
		return
	}
	if r.Form.Get("client_id") != testClientID || r.Form.Get("client_secret") != testClientSecret {
		writeTokenError(w, "invalid_client", "bad client credentials")
		return
	}
	if r.Form.Get("redirect_uri") != testRedirect {
		writeTokenError(w, "invalid_request", "redirect_uri="+r.Form.Get("redirect_uri"))
		return
	}

	now := time.Now()
	claims := map[string]any{
		"iss":                issuerOf(r),
		"sub":                "user-123",
		"aud":                testClientID,
		"exp":                now.Add(time.Hour).Unix(),
		"iat":                now.Add(-time.Minute).Unix(),
		"auth_time":          now.Add(-time.Minute).Unix(),
		"nonce":              testNonce,
		"email":              "ada@example.com",
		"email_verified":     true,
		"name":               "Ada Lovelace",
		"preferred_username": "ada",
		"groups":             []string{"admins", "devs"},
	}

	code := r.Form.Get("code")
	switch code {
	case "expired":
		claims["exp"] = now.Add(-time.Hour).Unix()
	case "wrongaud":
		claims["aud"] = "someone-else"
	}

	token, err := signIDToken(p.key, testKID, claims)
	if err != nil {
		writeTokenError(w, "server_error", err.Error())
		return
	}
	if code == "badsig" {
		token = tamperSignature(token)
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": "access-token-1",
		"id_token":     token,
		"token_type":   "Bearer",
		"expires_in":   3600,
	})
}

func writeTokenError(w http.ResponseWriter, code, desc string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": code, "error_description": desc})
}

// signIDToken builds a compact JWT and signs it RS256.
func signIDToken(key *rsa.PrivateKey, kid string, claims map[string]any) (string, error) {
	headerJSON, err := json.Marshal(map[string]any{"alg": "RS256", "kid": kid, "typ": "JWT"})
	if err != nil {
		return "", err
	}
	payloadJSON, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	signingInput := enc.EncodeToString(headerJSON) + "." + enc.EncodeToString(payloadJSON)
	sum := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signingInput + "." + enc.EncodeToString(sig), nil
}

func tamperSignature(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return token
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) == 0 {
		return token
	}
	sig[0] ^= 0xff
	parts[2] = base64.RawURLEncoding.EncodeToString(sig)
	return strings.Join(parts, ".")
}

func TestPKCEVerifier(t *testing.T) {
	verifier, challenge, err := PKCEVerifier()
	if err != nil {
		t.Fatalf("PKCEVerifier: %v", err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(verifier)
	if err != nil {
		t.Fatalf("verifier not base64url: %v", err)
	}
	if len(raw) != 32 {
		t.Fatalf("verifier decoded to %d bytes, want 32", len(raw))
	}
	sum := sha256.Sum256([]byte(verifier))
	want := base64.RawURLEncoding.EncodeToString(sum[:])
	if challenge != want {
		t.Fatalf("challenge = %q, want S256 %q", challenge, want)
	}
	verifier2, _, err := PKCEVerifier()
	if err != nil {
		t.Fatalf("PKCEVerifier second call: %v", err)
	}
	if verifier2 == verifier {
		t.Fatal("two PKCE verifiers must differ")
	}
}

func TestNewState(t *testing.T) {
	s1, s2 := NewState(), NewState()
	if len(s1) != 32 {
		t.Fatalf("NewState length = %d, want 32 (24 bytes base64url): %q", len(s1), s1)
	}
	raw, err := base64.RawURLEncoding.DecodeString(s1)
	if err != nil || len(raw) != 24 {
		t.Fatalf("NewState not 24 base64url bytes: err=%v len=%d", err, len(raw))
	}
	if s1 == s2 {
		t.Fatal("two states must differ")
	}
}

func TestEnabled(t *testing.T) {
	if New(Config{}).Enabled() {
		t.Fatal("empty config must be disabled")
	}
	full := Config{Issuer: "https://issuer.example", ClientID: "id", ClientSecret: "secret", RedirectURL: "http://localhost/cb"}
	if !New(full).Enabled() {
		t.Fatal("full config must be enabled")
	}
	full.ClientSecret = ""
	if New(full).Enabled() {
		t.Fatal("missing client secret must be disabled")
	}
}

func TestAuthURL(t *testing.T) {
	_, client := newTestProvider(t)
	_, challenge, err := PKCEVerifier()
	if err != nil {
		t.Fatalf("PKCEVerifier: %v", err)
	}
	rawURL, err := client.AuthURL("state-xyz", testNonce, challenge)
	if err != nil {
		t.Fatalf("AuthURL: %v", err)
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse AuthURL: %v", err)
	}
	q := u.Query()
	checks := map[string]string{
		"response_type":         "code",
		"client_id":             testClientID,
		"redirect_uri":          testRedirect,
		"state":                 "state-xyz",
		"nonce":                 testNonce,
		"code_challenge":        challenge,
		"code_challenge_method": "S256",
		"scope":                 "openid email profile",
	}
	for k, want := range checks {
		if got := q.Get(k); got != want {
			t.Errorf("AuthURL param %s = %q, want %q (url: %s)", k, got, want, rawURL)
		}
	}
	if u.Path != "/authorize" {
		t.Errorf("AuthURL path = %q, want /authorize", u.Path)
	}
}

func TestExchangeSuccess(t *testing.T) {
	srv, client := newTestProvider(t)
	verifier, _, err := PKCEVerifier()
	if err != nil {
		t.Fatalf("PKCEVerifier: %v", err)
	}
	claims, err := client.Exchange(context.Background(), "good", verifier, testNonce)
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if claims.Issuer != srv.URL {
		t.Errorf("Issuer = %q, want %q", claims.Issuer, srv.URL)
	}
	if claims.Subject != "user-123" {
		t.Errorf("Subject = %q, want user-123", claims.Subject)
	}
	if claims.Audience != testClientID {
		t.Errorf("Audience = %q, want %q", claims.Audience, testClientID)
	}
	if !claims.ExpiresAt.After(time.Now()) {
		t.Errorf("ExpiresAt = %v, want future", claims.ExpiresAt)
	}
	if claims.IssuedAt.IsZero() || claims.IssuedAt.After(time.Now()) {
		t.Errorf("IssuedAt = %v, want past non-zero", claims.IssuedAt)
	}
	if claims.Email != "ada@example.com" {
		t.Errorf("Email = %q", claims.Email)
	}
	if !claims.EmailVerified {
		t.Error("EmailVerified = false, want true")
	}
	if claims.Name != "Ada Lovelace" {
		t.Errorf("Name = %q", claims.Name)
	}
	if claims.PreferredUsername != "ada" {
		t.Errorf("PreferredUsername = %q", claims.PreferredUsername)
	}
	if !reflect.DeepEqual(claims.Groups, []string{"admins", "devs"}) {
		t.Errorf("Groups = %v, want [admins devs]", claims.Groups)
	}
	if claims.Nonce != testNonce {
		t.Errorf("Nonce = %q, want %q", claims.Nonce, testNonce)
	}
	if claims.Raw["sub"] != "user-123" {
		t.Errorf("Raw[sub] = %v", claims.Raw["sub"])
	}
}

func TestExchangeWrongNonce(t *testing.T) {
	_, client := newTestProvider(t)
	_, err := client.Exchange(context.Background(), "good", "", "wrong-nonce")
	assertStage(t, err, "verify")
}

func TestExchangeExpired(t *testing.T) {
	_, client := newTestProvider(t)
	_, err := client.Exchange(context.Background(), "expired", "", testNonce)
	assertStage(t, err, "verify")
	if err != nil && !strings.Contains(err.Error(), "expired") {
		t.Errorf("expired error should mention expiry, got: %v", err)
	}
}

func TestExchangeBadSignature(t *testing.T) {
	_, client := newTestProvider(t)
	_, err := client.Exchange(context.Background(), "badsig", "", testNonce)
	assertStage(t, err, "verify")
}

func TestExchangeWrongAudience(t *testing.T) {
	_, client := newTestProvider(t)
	_, err := client.Exchange(context.Background(), "wrongaud", "", testNonce)
	assertStage(t, err, "verify")
}

func assertStage(t *testing.T, err error, wantStage string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error (stage %s), got nil", wantStage)
	}
	var oerr *Error
	if !errors.As(err, &oerr) {
		t.Fatalf("error is %T (%v), want *oidc.Error", err, err)
	}
	if oerr.Stage != wantStage {
		t.Fatalf("error stage = %q, want %q (err: %v)", oerr.Stage, wantStage, err)
	}
}

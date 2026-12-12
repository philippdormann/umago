// Package oidc is a stdlib-only OpenID Connect client: discovery,
// authorization URL construction with PKCE (S256), authorization-code
// exchange and RS256 ID-token verification against the issuer's remote JWKS.
//
// It deliberately owns no HTTP handlers and no storage: callers generate
// state/nonce/verifier, persist them however they like, drive the browser
// to AuthURL, and pass the returned code back to Exchange.
package oidc

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultScopes     = "openid email profile"
	defaultGroupClaim = "groups"
	defaultTimeout    = 10 * time.Second
	discoveryTTL      = time.Hour
	jwksTTL           = time.Hour
	maxBodyBytes      = 1 << 20
)

// Config configures a Client. Scopes defaults to "openid email profile"
// and GroupClaim to "groups" when empty.
type Config struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	RedirectURL  string
	Scopes       string
	GroupClaim   string
}

// endpoints is the parsed discovery document, cached on the client.
type endpoints struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	JWKSURI               string `json:"jwks_uri"`

	fetchedAt time.Time `json:"-"`
}

// jwk is a single key from a JWKS document.
type jwk struct {
	Kty string   `json:"kty"`
	Use string   `json:"use"`
	Alg string   `json:"alg"`
	Kid string   `json:"kid"`
	N   string   `json:"n"`
	E   string   `json:"e"`
	X5c []string `json:"x5c"`
}

// jwksDoc is a parsed JWKS document, cached on the client.
type jwksDoc struct {
	Keys []jwk `json:"keys"`

	fetchedAt time.Time `json:"-"`
	uri       string    `json:"-"`
}

// Client is an OIDC client for a single issuer. It is safe for concurrent use.
type Client struct {
	cfg  Config
	http *http.Client

	mu        sync.Mutex
	endpoints endpoints
	jwks      jwksDoc
	fetchedAt time.Time
}

// Error describes a failure at a protocol stage: discovery, token, jwks,
// verify (signature/alg/iss/aud/exp/nonce) or claims (malformed token or
// claim values).
type Error struct {
	Stage string
	Msg   string
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	switch {
	case e.Stage != "" && e.Msg != "":
		return "oidc: " + e.Stage + ": " + e.Msg
	case e.Stage != "":
		return "oidc: " + e.Stage
	default:
		return "oidc: " + e.Msg
	}
}

func stageError(stage, format string, args ...any) *Error {
	return &Error{Stage: stage, Msg: fmt.Sprintf(format, args...)}
}

func verifyError(format string, args ...any) *Error { return stageError("verify", format, args...) }
func claimsError(format string, args ...any) *Error { return stageError("claims", format, args...) }
func discoveryError(format string, args ...any) *Error {
	return stageError("discovery", format, args...)
}
func jwksError(format string, args ...any) *Error  { return stageError("jwks", format, args...) }
func tokenError(format string, args ...any) *Error { return stageError("token", format, args...) }

// New returns a Client for cfg, applying defaults for Scopes and GroupClaim
// and trimming whitespace/trailing slashes from Issuer.
func New(cfg Config) *Client {
	cfg.Issuer = strings.TrimRight(strings.TrimSpace(cfg.Issuer), "/")
	cfg.ClientID = strings.TrimSpace(cfg.ClientID)
	cfg.ClientSecret = strings.TrimSpace(cfg.ClientSecret)
	cfg.RedirectURL = strings.TrimSpace(cfg.RedirectURL)
	cfg.Scopes = strings.TrimSpace(cfg.Scopes)
	if cfg.Scopes == "" {
		cfg.Scopes = defaultScopes
	}
	cfg.GroupClaim = strings.TrimSpace(cfg.GroupClaim)
	if cfg.GroupClaim == "" {
		cfg.GroupClaim = defaultGroupClaim
	}
	return &Client{
		cfg:  cfg,
		http: &http.Client{Timeout: defaultTimeout},
	}
}

// WithHTTPClient replaces the HTTP client used for discovery, token and
// JWKS requests (mainly for tests) and returns the client for chaining.
// A nil client leaves the current one unchanged.
func (c *Client) WithHTTPClient(h *http.Client) *Client {
	if c == nil || h == nil {
		return c
	}
	c.mu.Lock()
	c.http = h
	c.mu.Unlock()
	return c
}

// Enabled reports whether all values required for the authorization-code
// flow are configured.
func (c *Client) Enabled() bool {
	if c == nil {
		return false
	}
	return cfgNonEmpty(c.cfg.Issuer) && cfgNonEmpty(c.cfg.ClientID) &&
		cfgNonEmpty(c.cfg.ClientSecret) && cfgNonEmpty(c.cfg.RedirectURL)
}

func cfgNonEmpty(s string) bool { return strings.TrimSpace(s) != "" }

// httpClient returns the configured HTTP client (or a default one).
func (c *Client) httpClient() *http.Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.http != nil {
		return c.http
	}
	return &http.Client{Timeout: defaultTimeout}
}

// PKCEVerifier returns a fresh PKCE code verifier (32 random bytes,
// base64url) and its S256 challenge.
func PKCEVerifier() (verifier, challenge string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", stageError("token", "generate PKCE verifier: %v", err)
	}
	verifier = base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge, nil
}

// NewState returns a fresh opaque state value (24 random bytes, base64url)
// for round-tripping through the authorization request. It panics if the
// system random source fails, mirroring internal/ids.
func NewState() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic("oidc: crypto/rand failed: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// AuthURL fetches discovery (cached for 1h) and builds the authorization
// URL: response_type=code, scope, state, nonce (when given) and, when a
// challenge is given, code_challenge with code_challenge_method=S256.
func (c *Client) AuthURL(state, nonce, codeChallenge string) (string, error) {
	if c == nil || !c.Enabled() {
		return "", discoveryError("oidc client is not configured (issuer, client ID, client secret and redirect URL are required)")
	}
	ep, err := c.discovery(context.Background())
	if err != nil {
		return "", err
	}
	u, err := url.Parse(ep.AuthorizationEndpoint)
	if err != nil {
		return "", discoveryError("parse authorization_endpoint %q: %v", ep.AuthorizationEndpoint, err)
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", c.cfg.ClientID)
	if c.cfg.RedirectURL != "" {
		q.Set("redirect_uri", c.cfg.RedirectURL)
	}
	q.Set("scope", c.cfg.Scopes)
	if state != "" {
		q.Set("state", state)
	}
	if nonce != "" {
		q.Set("nonce", nonce)
	}
	if codeChallenge != "" {
		q.Set("code_challenge", codeChallenge)
		q.Set("code_challenge_method", "S256")
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Claims is the validated payload of an ID token.
type Claims struct {
	Issuer            string
	Subject           string
	Audience          string // single aud value, or space-joined when several
	ExpiresAt         time.Time
	IssuedAt          time.Time
	Email             string
	EmailVerified     bool
	Name              string
	PreferredUsername string
	Groups            []string
	Nonce             string
	Raw               map[string]any
}

// Exchange swaps an authorization code for tokens at the token endpoint and
// verifies the returned ID token: RS256 signature against the JWKS (unknown
// kid triggers one refetch), iss, aud containing the client ID, exp in the
// future and, when expectedNonce is non-empty, the nonce claim.
func (c *Client) Exchange(ctx context.Context, code, verifier, expectedNonce string) (*Claims, error) {
	if c == nil || !c.Enabled() {
		return nil, tokenError("oidc client is not configured (issuer, client ID, client secret and redirect URL are required)")
	}
	if strings.TrimSpace(code) == "" {
		return nil, tokenError("authorization code is empty")
	}
	ep, err := c.discovery(ctx)
	if err != nil {
		return nil, err
	}
	idToken, err := c.exchangeCode(ctx, ep.TokenEndpoint, code, verifier)
	if err != nil {
		return nil, err
	}
	return c.verifyIDToken(ctx, ep, idToken, expectedNonce)
}

// exchangeCode performs the token request and returns the raw id_token.
func (c *Client) exchangeCode(ctx context.Context, tokenEndpoint, code, verifier string) (string, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", c.cfg.RedirectURL)
	form.Set("client_id", c.cfg.ClientID)
	form.Set("client_secret", c.cfg.ClientSecret)
	if verifier != "" {
		form.Set("code_verifier", verifier)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", tokenError("build token request: %v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return "", tokenError("token request failed: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return "", tokenError("read token response: %v", err)
	}

	var tr struct {
		AccessToken string `json:"access_token"`
		IDToken     string `json:"id_token"`
		TokenType   string `json:"token_type"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(body, &tr)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := tr.Error
		if tr.Description != "" {
			if msg != "" {
				msg += ": "
			}
			msg += tr.Description
		}
		if msg == "" {
			msg = strings.TrimSpace(string(body))
			if msg == "" {
				msg = resp.Status
			}
		}
		return "", tokenError("token endpoint returned status %d: %s", resp.StatusCode, truncate(msg, 512))
	}
	if tr.Error != "" {
		msg := tr.Error
		if tr.Description != "" {
			msg += ": " + tr.Description
		}
		return "", tokenError("token endpoint error: %s", truncate(msg, 512))
	}
	if tr.IDToken == "" {
		return "", tokenError("token response missing id_token")
	}
	return tr.IDToken, nil
}

// discovery returns cached endpoints when fresh (1h TTL), otherwise fetches
// /.well-known/openid-configuration again.
func (c *Client) discovery(ctx context.Context) (endpoints, error) {
	c.mu.Lock()
	if !c.endpoints.fetchedAt.IsZero() && time.Since(c.endpoints.fetchedAt) < discoveryTTL &&
		c.endpoints.AuthorizationEndpoint != "" && c.endpoints.TokenEndpoint != "" && c.endpoints.JWKSURI != "" {
		ep := c.endpoints
		c.mu.Unlock()
		return ep, nil
	}
	c.mu.Unlock()

	ep, err := c.fetchDiscovery(ctx)
	if err != nil {
		return endpoints{}, err
	}
	c.mu.Lock()
	c.endpoints = ep
	c.fetchedAt = ep.fetchedAt
	c.mu.Unlock()
	return ep, nil
}

func (c *Client) fetchDiscovery(ctx context.Context) (endpoints, error) {
	issuer := strings.TrimRight(strings.TrimSpace(c.cfg.Issuer), "/")
	if issuer == "" {
		return endpoints{}, discoveryError("issuer is not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, issuer+"/.well-known/openid-configuration", nil)
	if err != nil {
		return endpoints{}, discoveryError("build discovery request: %v", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return endpoints{}, discoveryError("discovery request failed: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return endpoints{}, discoveryError("read discovery response: %v", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return endpoints{}, discoveryError("discovery endpoint returned status %d: %s", resp.StatusCode, truncate(strings.TrimSpace(string(body)), 512))
	}

	var ep endpoints
	if err := json.Unmarshal(body, &ep); err != nil {
		return endpoints{}, discoveryError("parse discovery document: %v", err)
	}
	ep.Issuer = strings.TrimRight(strings.TrimSpace(ep.Issuer), "/")
	if ep.Issuer == "" {
		ep.Issuer = issuer
	}
	// The discovery issuer is authoritative for iss validation in Exchange;
	// Config.Issuer is only used to locate the discovery document.
	if ep.AuthorizationEndpoint == "" || ep.TokenEndpoint == "" || ep.JWKSURI == "" {
		return endpoints{}, discoveryError("discovery document missing authorization_endpoint, token_endpoint or jwks_uri")
	}
	ep.fetchedAt = time.Now()
	return ep, nil
}

// getJWKS returns the cached JWKS when fresh (1h TTL, same jwks_uri) unless
// force is set.
func (c *Client) getJWKS(ctx context.Context, uri string, force bool) (jwksDoc, error) {
	c.mu.Lock()
	if !force && !c.jwks.fetchedAt.IsZero() && time.Since(c.jwks.fetchedAt) < jwksTTL &&
		c.jwks.uri == uri && len(c.jwks.Keys) > 0 {
		doc := c.jwks
		c.mu.Unlock()
		return doc, nil
	}
	c.mu.Unlock()

	doc, err := c.fetchJWKS(ctx, uri)
	if err != nil {
		return jwksDoc{}, err
	}
	c.mu.Lock()
	c.jwks = doc
	c.mu.Unlock()
	return doc, nil
}

func (c *Client) fetchJWKS(ctx context.Context, uri string) (jwksDoc, error) {
	if strings.TrimSpace(uri) == "" {
		return jwksDoc{}, jwksError("jwks_uri is not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, uri, nil)
	if err != nil {
		return jwksDoc{}, jwksError("build JWKS request: %v", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return jwksDoc{}, jwksError("JWKS request failed: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return jwksDoc{}, jwksError("read JWKS response: %v", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return jwksDoc{}, jwksError("JWKS endpoint returned status %d: %s", resp.StatusCode, truncate(strings.TrimSpace(string(body)), 512))
	}

	var doc jwksDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		return jwksDoc{}, jwksError("parse JWKS document: %v", err)
	}
	if len(doc.Keys) == 0 {
		return jwksDoc{}, jwksError("JWKS document contains no keys")
	}
	doc.fetchedAt = time.Now()
	doc.uri = uri
	return doc, nil
}

var errKeyNotFound = errors.New("oidc: key not found in JWKS")

// findKey selects the RSA public key for kid. It returns errKeyNotFound when
// no key matches, so callers can refetch the JWKS once.
func findKey(doc jwksDoc, kid string) (*rsa.PublicKey, error) {
	if kid == "" {
		if len(doc.Keys) == 1 {
			return doc.Keys[0].rsaPublicKey()
		}
		return nil, verifyError("id_token header missing kid and JWKS contains %d keys", len(doc.Keys))
	}
	for _, k := range doc.Keys {
		if k.Kid != kid {
			continue
		}
		if k.Alg != "" && k.Alg != "RS256" {
			continue
		}
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		pub, err := k.rsaPublicKey()
		if err != nil {
			return nil, jwksError("parse key %q: %v", kid, err)
		}
		return pub, nil
	}
	return nil, errKeyNotFound
}

// rsaPublicKey builds an RSA public key from n/e, preferring the first x5c
// certificate when present.
func (k jwk) rsaPublicKey() (*rsa.PublicKey, error) {
	if k.Kty != "" && k.Kty != "RSA" {
		return nil, fmt.Errorf("unsupported kty %q", k.Kty)
	}
	if len(k.X5c) > 0 && strings.TrimSpace(k.X5c[0]) != "" {
		pub, err := publicKeyFromX5c(k.X5c[0])
		if err == nil {
			return pub, nil
		}
		if k.N == "" || k.E == "" {
			return nil, fmt.Errorf("parse x5c certificate: %v", err)
		}
		// Fall through to n/e.
	}
	if k.N == "" || k.E == "" {
		return nil, errors.New("missing n/e")
	}
	nBytes, err := decodeB64URL(k.N)
	if err != nil {
		return nil, fmt.Errorf("decode n: %v", err)
	}
	eBytes, err := decodeB64URL(k.E)
	if err != nil {
		return nil, fmt.Errorf("decode e: %v", err)
	}
	n := new(big.Int).SetBytes(nBytes)
	if n.Sign() <= 0 {
		return nil, errors.New("invalid modulus n")
	}
	eBig := new(big.Int).SetBytes(eBytes)
	if !eBig.IsInt64() || eBig.Int64() < 3 || eBig.Int64() > int64(^uint(0)>>1) {
		return nil, fmt.Errorf("invalid exponent e %s", eBig.String())
	}
	return &rsa.PublicKey{N: n, E: int(eBig.Int64())}, nil
}

func publicKeyFromX5c(s string) (*rsa.PublicKey, error) {
	der, err := decodeX5c(s)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	pub, ok := cert.PublicKey.(*rsa.PublicKey)
	if !ok {
		return nil, fmt.Errorf("x5c certificate public key is %T, not RSA", cert.PublicKey)
	}
	return pub, nil
}

// verifyIDToken checks the JWT structure, RS256 signature and claims.
func (c *Client) verifyIDToken(ctx context.Context, ep endpoints, token, expectedNonce string) (*Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, claimsError("id_token is not a compact JWT (got %d segments)", len(parts))
	}

	headerBytes, err := decodeB64URL(parts[0])
	if err != nil {
		return nil, claimsError("decode JWT header: %v", err)
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
		Typ string `json:"typ"`
	}
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		return nil, claimsError("parse JWT header: %v", err)
	}
	if header.Alg != "RS256" {
		return nil, verifyError("unsupported id_token alg %q (only RS256 is accepted)", header.Alg)
	}

	payloadBytes, err := decodeB64URL(parts[1])
	if err != nil {
		return nil, claimsError("decode JWT payload: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(payloadBytes, &raw); err != nil {
		return nil, claimsError("parse JWT payload: %v", err)
	}
	if raw == nil {
		return nil, claimsError("empty JWT payload")
	}

	sig, err := decodeB64URL(parts[2])
	if err != nil {
		return nil, claimsError("decode JWT signature: %v", err)
	}

	doc, err := c.getJWKS(ctx, ep.JWKSURI, false)
	if err != nil {
		return nil, err
	}
	pub, err := findKey(doc, header.Kid)
	if errors.Is(err, errKeyNotFound) {
		// Keys rotate: refetch once and try again.
		doc, err = c.getJWKS(ctx, ep.JWKSURI, true)
		if err != nil {
			return nil, err
		}
		pub, err = findKey(doc, header.Kid)
		if errors.Is(err, errKeyNotFound) {
			return nil, jwksError("no key with kid %q in JWKS", header.Kid)
		}
	}
	if err != nil {
		return nil, err
	}

	signingInput := parts[0] + "." + parts[1]
	sum := sha256.Sum256([]byte(signingInput))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig); err != nil {
		return nil, verifyError("id_token signature verification failed: %v", err)
	}

	return parseClaims(raw, ep.Issuer, c.cfg.ClientID, c.cfg.GroupClaim, expectedNonce)
}

// parseClaims validates and extracts ID-token claims.
func parseClaims(raw map[string]any, expectedIssuer, clientID, groupClaim, expectedNonce string) (*Claims, error) {
	if groupClaim == "" {
		groupClaim = defaultGroupClaim
	}

	issuerVal, present := raw["iss"]
	if !present || issuerVal == nil {
		return nil, claimsError("missing iss claim")
	}
	issuer, ok := issuerVal.(string)
	if !ok || issuer == "" {
		return nil, claimsError("iss claim is not a non-empty string")
	}
	if normalizeIssuer(issuer) != normalizeIssuer(expectedIssuer) {
		return nil, verifyError("iss claim %q does not match issuer %q", issuer, expectedIssuer)
	}

	subject, err := stringClaim(raw, "sub")
	if err != nil {
		return nil, err
	}
	if subject == "" {
		return nil, claimsError("missing sub claim")
	}

	audVal, present := raw["aud"]
	if !present || audVal == nil {
		return nil, claimsError("missing aud claim")
	}
	audiences, err := stringListClaim(audVal, "aud")
	if err != nil {
		return nil, err
	}
	if len(audiences) == 0 {
		return nil, claimsError("aud claim is empty")
	}
	audContains := false
	for _, a := range audiences {
		if a == clientID {
			audContains = true
			break
		}
	}
	if !audContains {
		return nil, verifyError("aud claim %q does not contain client ID %q", strings.Join(audiences, " "), clientID)
	}

	expVal, present := raw["exp"]
	if !present || expVal == nil {
		return nil, claimsError("missing exp claim")
	}
	expiresAt, ok := numericDate(expVal)
	if !ok {
		return nil, claimsError("exp claim is not a numeric date")
	}
	if !expiresAt.After(time.Now()) {
		return nil, verifyError("id_token expired at %s", expiresAt.UTC().Format(time.RFC3339))
	}

	var issuedAt time.Time
	if iatVal, present := raw["iat"]; present && iatVal != nil {
		t, ok := numericDate(iatVal)
		if !ok {
			return nil, claimsError("iat claim is not a numeric date")
		}
		issuedAt = t
	}

	nonce, err := stringClaim(raw, "nonce")
	if err != nil {
		return nil, err
	}
	if expectedNonce != "" && nonce != expectedNonce {
		return nil, verifyError("nonce mismatch")
	}

	email, err := stringClaim(raw, "email")
	if err != nil {
		return nil, err
	}
	emailVerified, err := boolClaim(raw, "email_verified")
	if err != nil {
		return nil, err
	}
	name, err := stringClaim(raw, "name")
	if err != nil {
		return nil, err
	}
	preferredUsername, err := stringClaim(raw, "preferred_username")
	if err != nil {
		return nil, err
	}

	var groups []string
	if gv, present := raw[groupClaim]; present && gv != nil {
		groups, err = stringListClaim(gv, groupClaim)
		if err != nil {
			return nil, err
		}
	}

	audience := audiences[0]
	if len(audiences) > 1 {
		audience = strings.Join(audiences, " ")
	}

	return &Claims{
		Issuer:            issuer,
		Subject:           subject,
		Audience:          audience,
		ExpiresAt:         expiresAt,
		IssuedAt:          issuedAt,
		Email:             email,
		EmailVerified:     emailVerified,
		Name:              name,
		PreferredUsername: preferredUsername,
		Groups:            groups,
		Nonce:             nonce,
		Raw:               raw,
	}, nil
}

func normalizeIssuer(s string) string {
	return strings.TrimRight(strings.TrimSpace(s), "/")
}

// stringClaim returns a string claim, or "" when absent.
func stringClaim(raw map[string]any, key string) (string, error) {
	v, present := raw[key]
	if !present || v == nil {
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", claimsError("%s claim is not a string", key)
	}
	return s, nil
}

// boolClaim returns a bool claim, accepting booleans and "true"/"false"
// strings (some providers encode email_verified as a string).
func boolClaim(raw map[string]any, key string) (bool, error) {
	v, present := raw[key]
	if !present || v == nil {
		return false, nil
	}
	switch t := v.(type) {
	case bool:
		return t, nil
	case string:
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
	}
	return false, claimsError("%s claim is not a boolean", key)
}

// stringListClaim accepts a single string or a JSON array of strings.
func stringListClaim(v any, key string) ([]string, error) {
	switch t := v.(type) {
	case string:
		if t == "" {
			return nil, nil
		}
		return []string{t}, nil
	case []any:
		out := make([]string, 0, len(t))
		for _, el := range t {
			s, ok := el.(string)
			if !ok {
				return nil, claimsError("%s claim contains a non-string value", key)
			}
			out = append(out, s)
		}
		return out, nil
	case []string:
		return append([]string(nil), t...), nil
	default:
		return nil, claimsError("%s claim has unexpected type %T", key, v)
	}
}

// numericDate converts a JSON numeric date (seconds since epoch, possibly
// fractional or string-encoded) to a time.
func numericDate(v any) (time.Time, bool) {
	var f float64
	switch t := v.(type) {
	case float64:
		f = t
	case json.Number:
		parsed, err := t.Float64()
		if err != nil {
			return time.Time{}, false
		}
		f = parsed
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		if err != nil {
			return time.Time{}, false
		}
		f = parsed
	default:
		return time.Time{}, false
	}
	sec := math.Floor(f)
	return time.Unix(int64(sec), int64((f-sec)*1e9)).UTC(), true
}

// decodeB64URL decodes base64url with or without padding.
func decodeB64URL(s string) ([]byte, error) {
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	s2 := s
	if m := len(s2) % 4; m > 0 {
		s2 += strings.Repeat("=", 4-m)
	}
	return base64.URLEncoding.DecodeString(s2)
}

// decodeX5c decodes a standard-base64 (per RFC 7517) certificate, tolerating
// missing padding and URL-safe alphabets.
func decodeX5c(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
		if b, err := enc.DecodeString(s); err == nil {
			return b, nil
		}
	}
	return decodeB64URL(s)
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}

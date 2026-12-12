package passkeys

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/ids"
)

// Mirrors the webauthn tables from the identity migration; IF NOT EXISTS
// keeps this harmless when migrations already created them.
const testDDL = `
CREATE TABLE IF NOT EXISTS webauthn_credentials (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL,
	credential_id TEXT NOT NULL UNIQUE,
	public_key BLOB,
	sign_count INTEGER NOT NULL DEFAULT 0,
	transports TEXT NOT NULL DEFAULT '',
	name TEXT NOT NULL DEFAULT '',
	aaguid TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	last_used_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS webauthn_challenges (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL DEFAULT '',
	kind TEXT NOT NULL,
	challenge TEXT NOT NULL,
	credential_ids TEXT NOT NULL DEFAULT '',
	expires_at TEXT NOT NULL,
	created_at TEXT NOT NULL
);`

func setup(t *testing.T) (*Store, *database.DB) {
	t.Helper()
	db, err := database.OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(testDDL); err != nil {
		t.Fatalf("create tables: %v", err)
	}
	s, err := New(db, "example.com", "Example", []string{"https://example.com"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return s, db
}

func insertCred(t *testing.T, db *database.DB, r credRow) {
	t.Helper()
	if r.id == "" {
		r.id = ids.New("pkc")
	}
	if r.createdAt == "" {
		r.createdAt = "2026-01-01T00:00:00.000000000Z"
	}
	_, err := db.Exec(
		`INSERT INTO webauthn_credentials (id, user_id, credential_id, public_key, sign_count, transports, name, aaguid, created_at, last_used_at)
		 VALUES (?,?,?,?,?,?,?,?,?,?)`,
		r.id, r.userID, r.credentialID, r.publicKey, r.signCount,
		r.transports, r.name, r.aaguid, r.createdAt, r.lastUsedAt)
	if err != nil {
		t.Fatalf("insert credential %s: %v", r.id, err)
	}
}

func credIDStr(raw string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func TestNewValidation(t *testing.T) {
	_, db := setup(t)
	if _, err := New(nil, "example.com", "Example", []string{"https://example.com"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("nil db: err = %v, want ErrInvalid", err)
	}
	if _, err := New(db, "", "Example", []string{"https://example.com"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("empty rpID: err = %v, want ErrInvalid", err)
	}
	if _, err := New(db, "example.com", "Example", nil); !errors.Is(err, ErrInvalid) {
		t.Errorf("no origins: err = %v, want ErrInvalid", err)
	}
	if _, err := New(db, "example.com", "", []string{"https://example.com"}); err != nil {
		t.Errorf("empty rpName should default: %v", err)
	}
}

func TestListDeleteCount(t *testing.T) {
	s, db := setup(t)
	ctx := context.Background()

	insertCred(t, db, credRow{
		id: "pkc_a", userID: "usr_1", credentialID: credIDStr("raw-cred-1"),
		publicKey: []byte("pk-secret-1"), signCount: 3, transports: "internal,hybrid",
		name: "Laptop", aaguid: credIDStr("aaguid-1"),
		createdAt: "2026-01-01T00:00:00.000000000Z", lastUsedAt: "2026-01-02T00:00:00.000000000Z",
	})
	insertCred(t, db, credRow{
		id: "pkc_b", userID: "usr_1", credentialID: credIDStr("raw-cred-2"),
		publicKey: []byte("pk-secret-2"), signCount: 0, transports: "",
		name: "Phone", createdAt: "2026-01-03T00:00:00.000000000Z",
	})
	insertCred(t, db, credRow{
		id: "pkc_c", userID: "usr_2", credentialID: credIDStr("raw-cred-3"),
		publicKey: []byte("pk-secret-3"), name: "Other user key",
		createdAt: "2026-01-01T00:00:00.000000000Z",
	})

	list, err := s.List(ctx, "usr_1")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("List(usr_1) = %d rows, want 2: %+v", len(list), list)
	}
	first := list[0]
	if first.ID != "pkc_a" || first.UserID != "usr_1" || first.CredentialID != credIDStr("raw-cred-1") ||
		first.Name != "Laptop" || first.SignCount != 3 ||
		first.CreatedAt != "2026-01-01T00:00:00.000000000Z" ||
		first.LastUsedAt != "2026-01-02T00:00:00.000000000Z" {
		t.Errorf("first credential = %+v", first)
	}
	if len(first.Transports) != 2 || first.Transports[0] != "internal" || first.Transports[1] != "hybrid" {
		t.Errorf("transports = %v, want [internal hybrid]", first.Transports)
	}
	if list[1].Transports != nil {
		t.Errorf("empty transports = %v, want nil", list[1].Transports)
	}
	// Public keys must never leak into the API representation.
	raw, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "pk-secret") || strings.Contains(string(raw), "public_key") {
		t.Errorf("List JSON leaks public key: %s", raw)
	}

	empty, err := s.List(ctx, "usr_none")
	if err != nil || empty == nil || len(empty) != 0 {
		t.Errorf("List(unknown) = %v, %v; want empty non-nil, nil", empty, err)
	}
	if _, err := s.List(ctx, ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("List(empty user): err = %v, want ErrInvalid", err)
	}

	for user, want := range map[string]int{"usr_1": 2, "usr_2": 1, "usr_none": 0} {
		n, err := s.Count(ctx, user)
		if err != nil || n != want {
			t.Errorf("Count(%s) = %d, %v; want %d, nil", user, n, err, want)
		}
	}

	// Wrong owner cannot delete; row survives.
	if err := s.Delete(ctx, "usr_2", "pkc_a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Delete by wrong user: err = %v, want ErrNotFound", err)
	}
	if n, _ := s.Count(ctx, "usr_1"); n != 2 {
		t.Fatalf("Count(usr_1) after wrong-owner delete = %d, want 2", n)
	}
	if err := s.Delete(ctx, "usr_1", "pkc_a"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if n, _ := s.Count(ctx, "usr_1"); n != 1 {
		t.Errorf("Count(usr_1) after delete = %d, want 1", n)
	}
	if err := s.Delete(ctx, "usr_1", "pkc_a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second Delete: err = %v, want ErrNotFound", err)
	}
}

func TestBeginRegistrationAndFinishBogus(t *testing.T) {
	s, db := setup(t)
	ctx := context.Background()
	insertCred(t, db, credRow{
		userID: "usr_1", credentialID: credIDStr("existing-cred"),
		publicKey: []byte("pk"), transports: "internal", name: "Existing",
	})

	sessionID, options, err := s.BeginRegistration(ctx, "usr_1", "alice@example.com")
	if err != nil {
		t.Fatalf("BeginRegistration: %v", err)
	}
	if !strings.HasPrefix(sessionID, "wbc_") {
		t.Errorf("session id = %q, want wbc_ prefix", sessionID)
	}
	var opts struct {
		PublicKey struct {
			Challenge string `json:"challenge"`
			RP        struct {
				ID string `json:"id"`
			} `json:"rp"`
			User struct {
				ID string `json:"id"`
			} `json:"user"`
			ExcludeCredentials []struct {
				ID string `json:"id"`
			} `json:"excludeCredentials"`
			AuthenticatorSelection struct {
				ResidentKey        string `json:"residentKey"`
				RequireResidentKey *bool  `json:"requireResidentKey"`
				UserVerification   string `json:"userVerification"`
			} `json:"authenticatorSelection"`
			Attestation string `json:"attestation"`
		} `json:"publicKey"`
	}
	if err := json.Unmarshal(options, &opts); err != nil {
		t.Fatalf("options not JSON: %v (%s)", err, options)
	}
	pk := opts.PublicKey
	if pk.Challenge == "" || pk.RP.ID != "example.com" {
		t.Errorf("options = %+v", pk)
	}
	// Discoverable credential required (with the legacy requireResidentKey
	// flag older clients such as Bitwarden key off), UV only preferred at
	// registration — requiring it aborts creation in authenticators that
	// cannot verify at create time (e.g. Bitwarden without PIN/biometric).
	if pk.AuthenticatorSelection.ResidentKey != "required" ||
		pk.AuthenticatorSelection.RequireResidentKey == nil ||
		!*pk.AuthenticatorSelection.RequireResidentKey ||
		pk.AuthenticatorSelection.UserVerification != "preferred" ||
		pk.Attestation != "none" {
		t.Errorf("authenticator selection/attestation = %+v attestation=%q", pk.AuthenticatorSelection, pk.Attestation)
	}
	if len(pk.ExcludeCredentials) != 1 || pk.ExcludeCredentials[0].ID != credIDStr("existing-cred") {
		t.Errorf("excludeCredentials = %+v, want the existing credential", pk.ExcludeCredentials)
	}

	// Challenge row stored with kind register and a future expiry.
	var kind, userID, challenge, expires string
	err = db.QueryRow(`SELECT kind, user_id, challenge, expires_at FROM webauthn_challenges WHERE id = ?`, sessionID).
		Scan(&kind, &userID, &challenge, &expires)
	if err != nil {
		t.Fatalf("load challenge row: %v", err)
	}
	if kind != kindRegister || userID != "usr_1" || challenge != pk.Challenge {
		t.Errorf("challenge row = kind=%q user=%q challenge=%q, want register/usr_1/%q", kind, userID, challenge, pk.Challenge)
	}
	if exp, err := ids.Parse(expires); err != nil || !exp.After(time.Now().UTC()) {
		t.Errorf("expires_at = %q (%v)", expires, err)
	}

	// Bogus attestation is rejected and burns the challenge (single use).
	if _, err := s.FinishRegistration(ctx, sessionID, "usr_1", "My key", []byte(`{"bogus":true}`)); !errors.Is(err, ErrInvalid) {
		t.Errorf("FinishRegistration(bogus): err = %v, want ErrInvalid", err)
	}
	if _, err := s.FinishRegistration(ctx, sessionID, "usr_1", "My key", []byte(`{"bogus":true}`)); !errors.Is(err, ErrNotFound) {
		t.Errorf("FinishRegistration(consumed): err = %v, want ErrNotFound", err)
	}

	// A challenge issued for one user cannot be finished by another.
	sid2, _, err := s.BeginRegistration(ctx, "usr_1", "alice@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishRegistration(ctx, sid2, "usr_2", "My key", []byte(`{}`)); !errors.Is(err, ErrInvalid) {
		t.Errorf("FinishRegistration(wrong user): err = %v, want ErrInvalid", err)
	}

	// Unknown session and bad inputs.
	if _, err := s.FinishRegistration(ctx, "wbc_nope", "usr_1", "k", []byte(`{}`)); !errors.Is(err, ErrNotFound) {
		t.Errorf("FinishRegistration(unknown session): err = %v, want ErrNotFound", err)
	}
	if _, _, err := s.BeginRegistration(ctx, "", "alice"); !errors.Is(err, ErrInvalid) {
		t.Errorf("BeginRegistration(empty user): err = %v, want ErrInvalid", err)
	}
	if _, _, err := s.BeginRegistration(ctx, strings.Repeat("u", 65), "alice"); !errors.Is(err, ErrInvalid) {
		t.Errorf("BeginRegistration(oversized user): err = %v, want ErrInvalid", err)
	}
}

func TestBeginLoginAndFinishBogus(t *testing.T) {
	s, db := setup(t)
	ctx := context.Background()
	insertCred(t, db, credRow{
		userID: "usr_1", credentialID: credIDStr("raw-cred-1"),
		publicKey: []byte("pk"), transports: "internal", name: "Laptop",
	})

	sessionID, options, err := s.BeginLogin(ctx, [][]byte{[]byte("raw-cred-1")})
	if err != nil {
		t.Fatalf("BeginLogin: %v", err)
	}
	if !strings.HasPrefix(sessionID, "wbc_") {
		t.Errorf("session id = %q, want wbc_ prefix", sessionID)
	}
	var opts struct {
		PublicKey struct {
			Challenge        string `json:"challenge"`
			RPID             string `json:"rpId"`
			UserVerification string `json:"userVerification"`
			AllowCredentials []struct {
				ID string `json:"id"`
			} `json:"allowCredentials"`
		} `json:"publicKey"`
	}
	if err := json.Unmarshal(options, &opts); err != nil {
		t.Fatalf("options not JSON: %v (%s)", err, options)
	}
	pk := opts.PublicKey
	if pk.Challenge == "" || pk.RPID != "example.com" || pk.UserVerification != "required" {
		t.Errorf("options = %+v", pk)
	}
	if len(pk.AllowCredentials) != 1 || pk.AllowCredentials[0].ID != credIDStr("raw-cred-1") {
		t.Errorf("allowCredentials = %+v, want raw-cred-1", pk.AllowCredentials)
	}

	// Challenge row: kind login, no user, allowed ids recorded.
	var kind, userID, credIDs string
	err = db.QueryRow(`SELECT kind, user_id, credential_ids FROM webauthn_challenges WHERE id = ?`, sessionID).
		Scan(&kind, &userID, &credIDs)
	if err != nil {
		t.Fatalf("load challenge row: %v", err)
	}
	if kind != kindLogin || userID != "" || credIDs != credIDStr("raw-cred-1") {
		t.Errorf("challenge row = kind=%q user=%q creds=%q", kind, userID, credIDs)
	}

	if _, _, err := s.FinishLogin(ctx, sessionID, []byte(`not json`)); !errors.Is(err, ErrInvalid) {
		t.Errorf("FinishLogin(bogus): err = %v, want ErrInvalid", err)
	}
	if _, _, err := s.FinishLogin(ctx, sessionID, []byte(`not json`)); !errors.Is(err, ErrNotFound) {
		t.Errorf("FinishLogin(consumed): err = %v, want ErrNotFound", err)
	}
	if _, _, err := s.FinishLogin(ctx, "wbc_nope", []byte(`{}`)); !errors.Is(err, ErrNotFound) {
		t.Errorf("FinishLogin(unknown session): err = %v, want ErrNotFound", err)
	}

	// Discoverable begin (no allow list) also works.
	sid2, discoverable, err := s.BeginLogin(ctx, nil)
	if err != nil {
		t.Fatalf("BeginLogin(discoverable): %v", err)
	}
	if strings.Contains(string(discoverable), "allowCredentials") {
		t.Errorf("discoverable options carry allowCredentials: %s", discoverable)
	}
	// A register challenge cannot be used to log in (and vice versa).
	regSID, _, err := s.BeginRegistration(ctx, "usr_1", "alice@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.FinishLogin(ctx, regSID, []byte(`{}`)); !errors.Is(err, ErrInvalid) {
		t.Errorf("FinishLogin(register session): err = %v, want ErrInvalid", err)
	}
	if _, err := s.FinishRegistration(ctx, sid2, "usr_1", "k", []byte(`{}`)); !errors.Is(err, ErrInvalid) {
		t.Errorf("FinishRegistration(login session): err = %v, want ErrInvalid", err)
	}
}

func TestExpiredChallenge(t *testing.T) {
	s, db := setup(t)
	ctx := context.Background()
	past := ids.Format(time.Now().UTC().Add(-time.Hour))

	// Expired registration challenge issued by BeginRegistration.
	sessionID, _, err := s.BeginRegistration(ctx, "usr_1", "alice@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE webauthn_challenges SET expires_at = ? WHERE id = ?`, past, sessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishRegistration(ctx, sessionID, "usr_1", "k", []byte(`{}`)); !errors.Is(err, ErrExpired) {
		t.Errorf("FinishRegistration(expired): err = %v, want ErrExpired", err)
	}
	// Expired challenges are deleted on consume.
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM webauthn_challenges WHERE id = ?`, sessionID).Scan(&n); err != nil || n != 0 {
		t.Errorf("expired challenge row count = %d, %v; want 0", n, err)
	}

	// Expired login challenge inserted directly (no Begin involved).
	_, err = db.Exec(
		`INSERT INTO webauthn_challenges (id, user_id, kind, challenge, credential_ids, expires_at, created_at)
		 VALUES (?,?,?,?,?,?,?)`,
		"wbc_expired", "", kindLogin, credIDStr("some-challenge-bytes-123456"),
		"", past, past)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.FinishLogin(ctx, "wbc_expired", []byte(`{}`)); !errors.Is(err, ErrExpired) {
		t.Errorf("FinishLogin(expired): err = %v, want ErrExpired", err)
	}
}

func TestPruneExpiredOnBegin(t *testing.T) {
	s, db := setup(t)
	ctx := context.Background()
	past := ids.Format(time.Now().UTC().Add(-time.Hour))
	future := ids.Format(time.Now().UTC().Add(time.Hour))
	for _, ch := range []challengeRow{
		{id: "wbc_old", kind: kindLogin, challenge: "YQ", expiresAt: past, createdAt: past},
		{id: "wbc_fresh", kind: kindLogin, challenge: "YQ", expiresAt: future, createdAt: past},
	} {
		if err := s.storeChallenge(ctx, ch); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.BeginLogin(ctx, nil); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM webauthn_challenges WHERE id = 'wbc_old'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("expired challenge not pruned: count=%d err=%v", n, err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM webauthn_challenges WHERE id = 'wbc_fresh'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("fresh challenge pruned: count=%d err=%v", n, err)
	}
}

// --- Bitwarden-style authenticator simulation ------------------------------
//
// A Bitwarden browser-extension credential has: ES256 key, attestation
// fmt "none" with empty attStmt, flags UP|AT|BE|BS (plus UV only when the
// vault verified the user), signature counter 0, the Bitwarden AAGUID
// (d548826e-79b4-db40-a3d8-11116f7e8349), a 16-byte UUID credential id and
// transports internal+hybrid, serialized in Bitwarden's toJSON shape
// (authenticatorAttachment "platform", extra response fields). All CBOR
// below is hand-encoded the way Bitwarden encodes it.

var bitwardenAAGUID = []byte{0xd5, 0x48, 0x82, 0x6e, 0x79, 0xb4, 0xdb, 0x40,
	0xa3, 0xd8, 0x11, 0x11, 0x6f, 0x7e, 0x83, 0x49}

const (
	flagUP byte = 0x01
	flagUV byte = 0x04
	flagBE byte = 0x08
	flagBS byte = 0x10
	flagAT byte = 0x40
)

func coseES256(pub *ecdsa.PublicKey) []byte {
	pad32 := func(n []byte) []byte {
		out := make([]byte, 32)
		copy(out[32-len(n):], n)
		return out
	}
	// {1: 2, 3: -7, -1: 1, -2: x, -3: y} in canonical CBOR key order.
	out := []byte{0xa5, 0x01, 0x02, 0x03, 0x26, 0x20, 0x01, 0x21, 0x58, 0x20}
	out = append(out, pad32(pub.X.Bytes())...)
	out = append(out, 0x22, 0x58, 0x20)
	out = append(out, pad32(pub.Y.Bytes())...)
	return out
}

func attestationObject(authData []byte) []byte {
	// {"fmt":"none","attStmt":{},"authData":<bytes>} — authData fits one
	// length byte here (148 bytes for the ES256 shape built below).
	out := []byte{0xa3, 0x63, 'f', 'm', 't', 0x64, 'n', 'o', 'n', 'e',
		0x67, 'a', 't', 't', 'S', 't', 'm', 't', 0xa0,
		0x68, 'a', 'u', 't', 'h', 'D', 'a', 't', 'a', 0x58, byte(len(authData))}
	return append(out, authData...)
}

func beginChallenge(t *testing.T, options []byte) string {
	t.Helper()
	var opts struct {
		PublicKey struct {
			Challenge string `json:"challenge"`
		} `json:"publicKey"`
	}
	if err := json.Unmarshal(options, &opts); err != nil {
		t.Fatalf("options not JSON: %v", err)
	}
	if opts.PublicKey.Challenge == "" {
		t.Fatalf("empty challenge in options: %s", options)
	}
	return opts.PublicKey.Challenge
}

func bitwardenAttestation(t *testing.T, challenge string, uv bool, credID []byte) ([]byte, *ecdsa.PrivateKey) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	flags := flagUP | flagAT | flagBE | flagBS
	if uv {
		flags |= flagUV
	}
	rpHash := sha256.Sum256([]byte("example.com"))
	authData := append([]byte(nil), rpHash[:]...)
	authData = append(authData, flags, 0, 0, 0, 0) // counter (Bitwarden stays at 0)
	authData = append(authData, bitwardenAAGUID...)
	authData = append(authData, byte(len(credID)>>8), byte(len(credID)))
	authData = append(authData, credID...)
	authData = append(authData, coseES256(&priv.PublicKey)...)

	clientData := fmt.Sprintf(`{"type":"webauthn.create","challenge":%q,"origin":"https://example.com","crossOrigin":false}`, challenge)
	raw, err := json.Marshal(map[string]any{
		"id":                      b64enc(credID),
		"rawId":                   b64enc(credID),
		"type":                    "public-key",
		"authenticatorAttachment": "platform",
		"clientExtensionResults":  map[string]any{},
		"response": map[string]any{
			"clientDataJSON":     b64enc([]byte(clientData)),
			"attestationObject":  b64enc(attestationObject(authData)),
			"authenticatorData":  b64enc(authData),
			"transports":         []string{"internal", "hybrid"},
			"publicKeyAlgorithm": -7,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw, priv
}

func bitwardenAssertion(t *testing.T, challenge string, uv bool, credID []byte, priv *ecdsa.PrivateKey, userID string) []byte {
	t.Helper()
	flags := flagUP | flagBE | flagBS
	if uv {
		flags |= flagUV
	}
	rpHash := sha256.Sum256([]byte("example.com"))
	authData := append([]byte(nil), rpHash[:]...)
	authData = append(authData, flags, 0, 0, 0, 0)

	clientData := fmt.Sprintf(`{"type":"webauthn.get","challenge":%q,"origin":"https://example.com","crossOrigin":false}`, challenge)
	clientHash := sha256.Sum256([]byte(clientData))
	signed := sha256.Sum256(append(append([]byte(nil), authData...), clientHash[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, priv, signed[:])
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{
		"id":                      b64enc(credID),
		"rawId":                   b64enc(credID),
		"type":                    "public-key",
		"authenticatorAttachment": "platform",
		"clientExtensionResults":  map[string]any{},
		"response": map[string]any{
			"clientDataJSON":    b64enc([]byte(clientData)),
			"authenticatorData": b64enc(authData),
			"signature":         b64enc(sig),
			"userHandle":        b64enc([]byte(userID)),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestBitwardenStyleRoundTrip(t *testing.T) {
	s, _ := setup(t)
	ctx := context.Background()
	credID1 := []byte{0x10, 0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17,
		0x18, 0x19, 0x1a, 0x1b, 0x1c, 0x1d, 0x1e, 0x1f}
	credID2 := []byte{0x20, 0x21, 0x22, 0x23, 0x24, 0x25, 0x26, 0x27,
		0x28, 0x29, 0x2a, 0x2b, 0x2c, 0x2d, 0x2e, 0x2f}

	// Registration with UV (Bitwarden verified the user).
	sid, opts, err := s.BeginRegistration(ctx, "usr_1", "alice@example.com")
	if err != nil {
		t.Fatal(err)
	}
	att, priv1 := bitwardenAttestation(t, beginChallenge(t, opts), true, credID1)
	cred, err := s.FinishRegistration(ctx, sid, "usr_1", "Bitwarden", att)
	if err != nil {
		t.Fatalf("FinishRegistration(Bitwarden, UV): %v", err)
	}
	if cred.CredentialID != b64enc(credID1) || len(cred.Transports) != 2 {
		t.Errorf("stored credential = %+v", cred)
	}

	// Registration without UV must also succeed: UV is only preferred at
	// creation (Bitwarden without PIN/biometric verification cannot set
	// the flag yet, and requiring it aborted the whole registration).
	sid, opts, err = s.BeginRegistration(ctx, "usr_2", "bob@example.com")
	if err != nil {
		t.Fatal(err)
	}
	att, _ = bitwardenAttestation(t, beginChallenge(t, opts), false, credID2)
	if _, err := s.FinishRegistration(ctx, sid, "usr_2", "Bitwarden", att); err != nil {
		t.Fatalf("FinishRegistration(Bitwarden, no UV): %v", err)
	}

	// Login with UV succeeds and identifies the user.
	loginSID, opts, err := s.BeginLogin(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertion := bitwardenAssertion(t, beginChallenge(t, opts), true, credID1, priv1, "usr_1")
	userID, gotCredID, err := s.FinishLogin(ctx, loginSID, assertion)
	if err != nil {
		t.Fatalf("FinishLogin(Bitwarden, UV): %v", err)
	}
	if userID != "usr_1" || gotCredID != b64enc(credID1) {
		t.Errorf("FinishLogin = user %q cred %q", userID, gotCredID)
	}

	// Login without UV is still rejected: UV is enforced at sign-in.
	loginSID, opts, err = s.BeginLogin(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertion = bitwardenAssertion(t, beginChallenge(t, opts), false, credID1, priv1, "usr_1")
	if _, _, err := s.FinishLogin(ctx, loginSID, assertion); !errors.Is(err, ErrInvalid) {
		t.Errorf("FinishLogin(no UV): err = %v, want ErrInvalid", err)
	}
}

// Package passkeys implements WebAuthn/passkey registration and login on
// top of github.com/go-webauthn/webauthn. Credentials and single-use
// challenges are persisted in the webauthn_credentials and
// webauthn_challenges tables (created by migration, see Store).
package passkeys

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/ids"
)

// Errors returned by Store. Match with errors.Is.
var (
	ErrNotFound = errors.New("passkeys: not found")
	ErrInvalid  = errors.New("passkeys: invalid")
	ErrExpired  = errors.New("passkeys: expired")
)

const (
	kindRegister = "register"
	kindLogin    = "login"

	challengeTTL = 5 * time.Minute

	sessionPrefix = "wbc" // challenge/session row ids
	credPrefix    = "pkc" // credential row ids
)

// Credential is one stored passkey. It never carries the public key.
type Credential struct {
	ID           string   `json:"id"`
	UserID       string   `json:"-"`
	CredentialID string   `json:"credential_id"`
	Name         string   `json:"name"`
	Transports   []string `json:"transports,omitempty"`
	SignCount    uint32   `json:"sign_count"`
	CreatedAt    string   `json:"created_at"`
	LastUsedAt   string   `json:"last_used_at,omitempty"`
}

// Store persists passkeys and runs WebAuthn ceremonies. It expects these
// tables (added by migration):
//
//	webauthn_credentials(id, user_id, credential_id UNIQUE, public_key,
//	    sign_count, transports, name, aaguid, created_at, last_used_at)
//	webauthn_challenges(id, user_id, kind, challenge, credential_ids,
//	    expires_at, created_at)
//
// credential_id and challenge are base64url (raw, no padding) of the raw
// bytes; public_key is the COSE-encoded credential public key as returned
// by go-webauthn (Credential.PublicKey, i.e. []byte in v0.18); transports
// are comma-joined; aaguid is base64url raw.
type Store struct {
	db *database.DB
	wa *webauthn.WebAuthn
}

// New builds a Store requesting discoverable credentials (residentKey
// "required" plus the legacy requireResidentKey flag, which older clients
// — notably older Bitwarden — need, as "preferred" alone yields a
// non-discoverable credential there). User verification is only preferred
// at registration: authenticators such as Bitwarden abort creation when UV
// is required but the vault cannot verify (no biometric/PIN set up), and
// the passkey is created while the user is already signed in. Login still
// requires UV (see BeginLogin), so a passkey sign-in remains a full
// password + TOTP replacement. No attestation is requested.
func New(db *database.DB, rpID, rpName string, origins []string) (*Store, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: nil database", ErrInvalid)
	}
	rpID = strings.TrimSpace(rpID)
	if rpID == "" {
		return nil, fmt.Errorf("%w: empty RP ID", ErrInvalid)
	}
	clean := make([]string, 0, len(origins))
	for _, o := range origins {
		if o = strings.TrimSpace(o); o != "" {
			clean = append(clean, o)
		}
	}
	if len(clean) == 0 {
		return nil, fmt.Errorf("%w: no RP origins", ErrInvalid)
	}
	if rpName = strings.TrimSpace(rpName); rpName == "" {
		rpName = rpID
	}
	wa, err := webauthn.New(&webauthn.Config{
		RPID:                  rpID,
		RPDisplayName:         rpName,
		RPOrigins:             clean,
		AttestationPreference: protocol.PreferNoAttestation,
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			ResidentKey:        protocol.ResidentKeyRequirementRequired,
			RequireResidentKey: protocol.ResidentKeyRequired(),
			UserVerification:   protocol.VerificationPreferred,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("passkeys: initialize webauthn: %w", err)
	}
	return &Store{db: db, wa: wa}, nil
}

// --- internal row types ---------------------------------------------------

type credRow struct {
	id           string
	userID       string
	credentialID string // base64url raw
	publicKey    []byte // COSE-encoded, as stored
	signCount    int64
	transports   string // comma-joined
	name         string
	aaguid       string // base64url raw
	createdAt    string
	lastUsedAt   string
}

func (r credRow) toCredential() Credential {
	sign := uint32(0)
	if r.signCount > 0 {
		sign = uint32(r.signCount)
	}
	return Credential{
		ID:           r.id,
		UserID:       r.userID,
		CredentialID: r.credentialID,
		Name:         r.name,
		Transports:   splitList(r.transports),
		SignCount:    sign,
		CreatedAt:    r.createdAt,
		LastUsedAt:   r.lastUsedAt,
	}
}

// toWebAuthn converts a row to a go-webauthn Credential (for descriptors).
func (r credRow) toWebAuthn() webauthn.Credential {
	rawID, err := b64dec(r.credentialID)
	if err != nil || len(rawID) == 0 {
		rawID = []byte(r.credentialID)
	}
	sign := uint32(0)
	if r.signCount > 0 {
		sign = uint32(r.signCount)
	}
	transports := splitList(r.transports)
	waTransports := make([]protocol.AuthenticatorTransport, len(transports))
	for i, t := range transports {
		waTransports[i] = protocol.AuthenticatorTransport(t)
	}
	var aaguid []byte
	if r.aaguid != "" {
		if b, err := b64dec(r.aaguid); err == nil {
			aaguid = b
		} else {
			aaguid = []byte(r.aaguid)
		}
	}
	return webauthn.Credential{
		ID:        rawID,
		PublicKey: r.publicKey,
		Transport: waTransports,
		Authenticator: webauthn.Authenticator{
			AAGUID:    aaguid,
			SignCount: sign,
		},
	}
}

type challengeRow struct {
	id            string
	userID        string
	kind          string
	challenge     string // base64url raw
	credentialIDs string // comma-joined base64url raw, may be empty
	expiresAt     string
	createdAt     string
}

// waUser adapts a Umago user to webauthn.User. The WebAuthn user handle is
// the raw bytes of the Umago user id, so login assertions echo it back.
type waUser struct {
	id    string
	name  string
	creds []webauthn.Credential
}

func (u *waUser) WebAuthnID() []byte          { return []byte(u.id) }
func (u *waUser) WebAuthnName() string        { return u.name }
func (u *waUser) WebAuthnDisplayName() string { return u.name }
func (u *waUser) WebAuthnCredentials() []webauthn.Credential {
	return u.creds
}

func (s *Store) waUserFor(userID, username string, rows []credRow) *waUser {
	creds := make([]webauthn.Credential, len(rows))
	for i, r := range rows {
		creds[i] = r.toWebAuthn()
	}
	return &waUser{id: userID, name: username, creds: creds}
}

// --- encoding helpers -----------------------------------------------------

func b64enc(b []byte) string {
	return base64.RawURLEncoding.EncodeToString(b)
}

func b64dec(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	for _, enc := range []*base64.Encoding{
		base64.RawURLEncoding, base64.URLEncoding,
		base64.RawStdEncoding, base64.StdEncoding,
	} {
		if b, err := enc.DecodeString(s); err == nil {
			return b, nil
		}
	}
	return nil, fmt.Errorf("%w: bad base64url value", ErrInvalid)
}

// canonicalChallenge normalizes a challenge string to base64url raw.
func canonicalChallenge(s string) string {
	if b, err := b64dec(s); err == nil && len(b) > 0 {
		return b64enc(b)
	}
	return s
}

func splitList(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func joinTransports(ts []protocol.AuthenticatorTransport) string {
	parts := make([]string, len(ts))
	for i, t := range ts {
		parts[i] = string(t)
	}
	return strings.Join(parts, ",")
}

// containsCredID reports whether the comma-joined list holds raw id.
func containsCredID(list string, raw []byte) bool {
	for _, item := range splitList(list) {
		if item == b64enc(raw) {
			return true
		}
		if b, err := b64dec(item); err == nil && bytes.Equal(b, raw) {
			return true
		}
	}
	return false
}

// --- credential rows ------------------------------------------------------

const credCols = `id, user_id, credential_id, public_key, sign_count, transports, name, aaguid, created_at, last_used_at`

func scanCredRow(scan func(...any) error) (credRow, error) {
	var r credRow
	var pk []byte
	err := scan(&r.id, &r.userID, &r.credentialID, &pk, &r.signCount,
		&r.transports, &r.name, &r.aaguid, &r.createdAt, &r.lastUsedAt)
	if err != nil {
		return credRow{}, err
	}
	r.publicKey = append([]byte(nil), pk...)
	return r, nil
}

func (s *Store) loadCredRows(ctx context.Context, userID string) ([]credRow, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+credCols+` FROM webauthn_credentials WHERE user_id = ? ORDER BY created_at, id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []credRow{}
	for rows.Next() {
		r, err := scanCredRow(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) findCredByCredID(ctx context.Context, credID string) (credRow, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+credCols+` FROM webauthn_credentials WHERE credential_id = ?`, credID)
	r, err := scanCredRow(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return credRow{}, ErrNotFound
	}
	return r, err
}

// List returns a user's credentials, oldest first.
func (s *Store) List(ctx context.Context, userID string) ([]Credential, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, fmt.Errorf("%w: empty user id", ErrInvalid)
	}
	rows, err := s.loadCredRows(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]Credential, len(rows))
	for i, r := range rows {
		out[i] = r.toCredential()
	}
	return out, nil
}

// Delete removes one of a user's credentials by row id.
func (s *Store) Delete(ctx context.Context, userID, credRowID string) error {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(credRowID) == "" {
		return fmt.Errorf("%w: user id and credential id are required", ErrInvalid)
	}
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM webauthn_credentials WHERE id = ? AND user_id = ?`, credRowID, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Count returns how many credentials a user has.
func (s *Store) Count(ctx context.Context, userID string) (int, error) {
	if strings.TrimSpace(userID) == "" {
		return 0, fmt.Errorf("%w: empty user id", ErrInvalid)
	}
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM webauthn_credentials WHERE user_id = ?`, userID).Scan(&n)
	return n, err
}

// --- challenges -----------------------------------------------------------

// pruneChallenges deletes expired challenges. Best effort.
func (s *Store) pruneChallenges(ctx context.Context) {
	_, _ = s.db.ExecContext(ctx, `DELETE FROM webauthn_challenges WHERE expires_at <= ?`, ids.Now())
}

func (s *Store) storeChallenge(ctx context.Context, ch challengeRow) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO webauthn_challenges (id, user_id, kind, challenge, credential_ids, expires_at, created_at)
		 VALUES (?,?,?,?,?,?,?)`,
		ch.id, ch.userID, ch.kind, ch.challenge, ch.credentialIDs, ch.expiresAt, ch.createdAt)
	return err
}

// consumeChallenge loads and deletes a challenge (single use, deleted even
// when a later check fails), then applies expiry and kind checks.
func (s *Store) consumeChallenge(ctx context.Context, sessionID, kind string) (challengeRow, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return challengeRow{}, fmt.Errorf("%w: empty session id", ErrInvalid)
	}
	var ch challengeRow
	err := s.db.QueryRowContext(ctx,
		`SELECT id, user_id, kind, challenge, credential_ids, expires_at, created_at
		 FROM webauthn_challenges WHERE id = ?`, sessionID).
		Scan(&ch.id, &ch.userID, &ch.kind, &ch.challenge, &ch.credentialIDs, &ch.expiresAt, &ch.createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return challengeRow{}, fmt.Errorf("%w: unknown challenge", ErrNotFound)
	}
	if err != nil {
		return challengeRow{}, err
	}
	// Single use: burn the challenge before any further validation.
	if _, err := s.db.ExecContext(ctx, `DELETE FROM webauthn_challenges WHERE id = ?`, sessionID); err != nil {
		return challengeRow{}, err
	}
	exp, err := ids.Parse(ch.expiresAt)
	if err != nil {
		return challengeRow{}, fmt.Errorf("%w: bad challenge expiry %q", ErrInvalid, ch.expiresAt)
	}
	if time.Now().UTC().After(exp) {
		return challengeRow{}, fmt.Errorf("%w: challenge expired", ErrExpired)
	}
	if ch.kind != kind {
		return challengeRow{}, fmt.Errorf("%w: challenge kind %q, want %q", ErrInvalid, ch.kind, kind)
	}
	return ch, nil
}

func newChallenge(kind, userID, challenge, credIDs string) challengeRow {
	now := time.Now().UTC()
	return challengeRow{
		id:            ids.New(sessionPrefix),
		userID:        userID,
		kind:          kind,
		challenge:     canonicalChallenge(challenge),
		credentialIDs: credIDs,
		expiresAt:     ids.Format(now.Add(challengeTTL)),
		createdAt:     ids.Format(now),
	}
}

// --- registration ---------------------------------------------------------

// BeginRegistration starts a registration ceremony for userID, excluding
// credentials the user already has. It returns a session id for
// FinishRegistration and the creation options JSON for the client.
func (s *Store) BeginRegistration(ctx context.Context, userID, username string) (string, []byte, error) {
	userID = strings.TrimSpace(userID)
	username = strings.TrimSpace(username)
	if userID == "" || len(userID) > 64 {
		return "", nil, fmt.Errorf("%w: user id must be 1-64 bytes", ErrInvalid)
	}
	if username == "" {
		username = userID
	}
	s.pruneChallenges(ctx)

	rows, err := s.loadCredRows(ctx, userID)
	if err != nil {
		return "", nil, err
	}
	user := s.waUserFor(userID, username, rows)

	var opts []webauthn.RegistrationOption
	if len(rows) > 0 {
		opts = append(opts, webauthn.WithExclusions(
			webauthn.Credentials(user.creds).CredentialDescriptors()))
	}
	creation, session, err := s.wa.BeginRegistration(user, opts...)
	if err != nil {
		return "", nil, fmt.Errorf("passkeys: begin registration: %w", err)
	}
	options, err := json.Marshal(creation)
	if err != nil {
		return "", nil, fmt.Errorf("passkeys: marshal creation options: %w", err)
	}
	ch := newChallenge(kindRegister, userID, session.Challenge, "")
	if err := s.storeChallenge(ctx, ch); err != nil {
		return "", nil, err
	}
	return ch.id, options, nil
}

// FinishRegistration validates an attestation response against the stored
// challenge and stores the new credential under name.
func (s *Store) FinishRegistration(ctx context.Context, sessionID, userID, name string, attestationJSON []byte) (Credential, error) {
	if len(attestationJSON) == 0 {
		return Credential{}, fmt.Errorf("%w: empty attestation response", ErrInvalid)
	}
	userID = strings.TrimSpace(userID)
	name = strings.TrimSpace(name)
	if len(name) > 200 {
		return Credential{}, fmt.Errorf("%w: credential name too long", ErrInvalid)
	}
	ch, err := s.consumeChallenge(ctx, sessionID, kindRegister)
	if err != nil {
		return Credential{}, err
	}
	if userID == "" || ch.userID != userID {
		return Credential{}, fmt.Errorf("%w: challenge user mismatch", ErrInvalid)
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(attestationJSON)
	if err != nil {
		return Credential{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	rows, err := s.loadCredRows(ctx, userID)
	if err != nil {
		return Credential{}, err
	}
	user := s.waUserFor(userID, userID, rows)
	// Reconstructed from the stored challenge; the Begin step requested no
	// extensions and used the default credential parameters, so the zero
	// SessionData extensions and defaults match what was issued. User
	// verification is preferred (not required) at registration, matching
	// the AuthenticatorSelection in New; it is enforced at login instead.
	session := webauthn.SessionData{
		Challenge:        ch.challenge,
		RelyingPartyID:   s.wa.Config.RPID,
		UserID:           []byte(userID),
		UserVerification: protocol.VerificationPreferred,
		CredParams:       webauthn.CredentialParametersDefault(),
	}
	cred, err := s.wa.CreateCredential(user, session, parsed)
	if err != nil {
		return Credential{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if len(cred.ID) == 0 || len(cred.PublicKey) == 0 {
		return Credential{}, fmt.Errorf("%w: credential missing id or public key", ErrInvalid)
	}
	row := credRow{
		id:           ids.New(credPrefix),
		userID:       userID,
		credentialID: b64enc(cred.ID),
		publicKey:    append([]byte(nil), cred.PublicKey...),
		signCount:    int64(cred.Authenticator.SignCount),
		transports:   joinTransports(cred.Transport),
		name:         name,
		aaguid:       b64enc(cred.Authenticator.AAGUID),
		createdAt:    ids.Now(),
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO webauthn_credentials (`+credCols+`) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		row.id, row.userID, row.credentialID, row.publicKey, row.signCount,
		row.transports, row.name, row.aaguid, row.createdAt, row.lastUsedAt)
	if err != nil {
		if database.IsUniqueViolation(err) {
			return Credential{}, fmt.Errorf("%w: credential already registered", ErrInvalid)
		}
		return Credential{}, err
	}
	return row.toCredential(), nil
}

// --- login ----------------------------------------------------------------

// BeginLogin starts a login ceremony. allowCredentialIDs are raw credential
// ids (from List output, base64url-decoded); empty means discoverable.
func (s *Store) BeginLogin(ctx context.Context, allowCredentialIDs [][]byte) (string, []byte, error) {
	s.pruneChallenges(ctx)

	descriptors := make([]protocol.CredentialDescriptor, 0, len(allowCredentialIDs))
	credIDParts := make([]string, 0, len(allowCredentialIDs))
	for _, raw := range allowCredentialIDs {
		if len(raw) == 0 {
			continue
		}
		desc := protocol.CredentialDescriptor{
			Type:         protocol.PublicKeyCredentialType,
			CredentialID: protocol.URLEncodedBase64(raw),
		}
		// Best effort: fill in known transports for the descriptor.
		if row, err := s.findCredByCredID(ctx, b64enc(raw)); err == nil {
			for _, t := range splitList(row.transports) {
				desc.Transport = append(desc.Transport, protocol.AuthenticatorTransport(t))
			}
		}
		descriptors = append(descriptors, desc)
		credIDParts = append(credIDParts, b64enc(raw))
	}

	// Login requires user verification even though registration only
	// prefers it: a passkey sign-in replaces the password (and the TOTP
	// step), so the authenticator must verify the user at assertion time.
	// Requesting it explicitly also makes authenticators such as Bitwarden
	// show their verification prompt (PIN/biometric) when signing in.
	opts := []webauthn.LoginOption{
		webauthn.WithUserVerification(protocol.VerificationRequired),
	}
	if len(descriptors) > 0 {
		opts = append(opts, webauthn.WithAllowedCredentials(descriptors))
	}
	assertion, session, err := s.wa.BeginDiscoverableLogin(opts...)
	if err != nil {
		return "", nil, fmt.Errorf("passkeys: begin login: %w", err)
	}
	options, err := json.Marshal(assertion)
	if err != nil {
		return "", nil, fmt.Errorf("passkeys: marshal assertion options: %w", err)
	}
	ch := newChallenge(kindLogin, "", session.Challenge, strings.Join(credIDParts, ","))
	if err := s.storeChallenge(ctx, ch); err != nil {
		return "", nil, err
	}
	return ch.id, options, nil
}

// FinishLogin validates an assertion against the stored challenge, updates
// the credential's sign count and last-used time, and returns the owning
// user id and the (base64url) credential id.
func (s *Store) FinishLogin(ctx context.Context, sessionID string, assertionJSON []byte) (string, string, error) {
	if len(assertionJSON) == 0 {
		return "", "", fmt.Errorf("%w: empty assertion response", ErrInvalid)
	}
	ch, err := s.consumeChallenge(ctx, sessionID, kindLogin)
	if err != nil {
		return "", "", err
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(assertionJSON)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if len(parsed.RawID) == 0 {
		return "", "", fmt.Errorf("%w: assertion missing credential id", ErrInvalid)
	}
	credID := b64enc(parsed.RawID)
	if ch.credentialIDs != "" && !containsCredID(ch.credentialIDs, parsed.RawID) {
		return "", "", fmt.Errorf("%w: credential not in allowed list", ErrInvalid)
	}
	row, err := s.findCredByCredID(ctx, credID)
	if errors.Is(err, ErrNotFound) {
		return "", "", fmt.Errorf("%w: unknown credential", ErrInvalid)
	}
	if err != nil {
		return "", "", err
	}
	if len(parsed.Response.UserHandle) > 0 &&
		!bytes.Equal(parsed.Response.UserHandle, []byte(row.userID)) {
		return "", "", fmt.Errorf("%w: user handle mismatch", ErrInvalid)
	}
	// Verify the assertion directly instead of webauthn.ValidateLogin: the
	// schema stores no credential flags, and ValidateLogin rejects when the
	// backup-eligible flag differs from the stored record, which we cannot
	// persist. Challenge, RP, origin, signature and counter checks are
	// done here (last two via protocol Verify).
	cfg := s.wa.Config
	err = parsed.Verify(ch.challenge, cfg.RPID, "", cfg.RPOrigins, cfg.RPOpaqueOrigins,
		cfg.RPTopOrigins, cfg.RPTopOriginVerificationMode, cfg.RPAllowCrossOrigin,
		true, true, row.publicKey, cfg.Signature)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if err := parsed.ClientExtensionResults.Verify(protocol.SessionExtensions{},
		protocol.AssertCeremony, protocol.UnsolicitedOutputPolicyReject); err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	// Mirror Authenticator.UpdateCounter: advance only, synced passkeys
	// legitimately stay at 0.
	signCount := row.signCount
	if c := int64(parsed.Response.AuthenticatorData.Counter); c > signCount {
		signCount = c
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE webauthn_credentials SET sign_count = ?, last_used_at = ? WHERE id = ?`,
		signCount, ids.Now(), row.id); err != nil {
		return "", "", err
	}
	return row.userID, credID, nil
}

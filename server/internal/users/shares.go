package users

import (
	"context"
	"regexp"
	"strings"

	"github.com/philippdormann/umago/server/internal/ids"
	"golang.org/x/crypto/bcrypt"
)

// Share is a public read-only link to a site's dashboard data. PasswordHash
// and UnlockToken stay internal: a GET response can never reveal either.
type Share struct {
	ID        string `json:"id"`
	SiteID    string `json:"site_id"`
	Slug      string `json:"slug"`
	CreatedAt string `json:"created_at"`
	CreatedBy string `json:"created_by"`

	PasswordProtected bool   `json:"password_protected"`
	SegmentID         string `json:"segment_id,omitempty"`
	SegmentName       string `json:"segment_name,omitempty"`

	passwordHash string
	unlockToken  string
}

// ShareInput is the writable part of a link. On update a missing password
// keeps the current one; ClearPassword removes it. The same applies to the
// segment lock.
type ShareInput struct {
	Password      string `json:"password,omitempty"`
	ClearPassword bool   `json:"clear_password,omitempty"`
	SegmentID     string `json:"segment_id,omitempty"`
	ClearSegment  bool   `json:"clear_segment,omitempty"`
}

const maxSharePassword = 72 // bcrypt truncates longer inputs

var shareSlugRe = regexp.MustCompile(`^[A-Za-z0-9_-]{4,100}$`)

const shareCols = `id, site_id, slug, created_at, created_by, password_hash, unlock_token, segment_id`

// ListShares returns a site's shares.
func (s *Store) ListShares(ctx context.Context, siteID string) ([]Share, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+shareCols+` FROM shares WHERE site_id = ? ORDER BY created_at`, siteID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Share{}
	for rows.Next() {
		var sh Share
		if err := scanShare(rows, &sh); err != nil {
			return nil, err
		}
		out = append(out, sh)
	}
	return out, rows.Err()
}

func scanShare(row interface{ Scan(...any) error }, sh *Share) error {
	err := row.Scan(&sh.ID, &sh.SiteID, &sh.Slug, &sh.CreatedAt, &sh.CreatedBy,
		&sh.passwordHash, &sh.unlockToken, &sh.SegmentID)
	if err != nil {
		return err
	}
	sh.PasswordProtected = sh.passwordHash != ""
	return nil
}

// Token is the value stored in the unlock cookie. It is rotated whenever the
// password changes or is removed.
func (sh Share) Token() string { return sh.unlockToken }

// CheckPassword verifies a share password against its bcrypt hash.
func (sh Share) CheckPassword(password string) bool {
	return sh.passwordHash != "" && bcrypt.CompareHashAndPassword([]byte(sh.passwordHash), []byte(password)) == nil
}

// CreateShare mints a share slug for a site, recording who created it.
// The optional input is accepted for backward compatibility with callers that
// only need a plain link.
func (s *Store) CreateShare(ctx context.Context, siteID, createdBy string, input ...ShareInput) (Share, error) {
	var in ShareInput
	if len(input) > 0 {
		in = input[0]
	}
	sh := Share{ID: ids.New("shr"), SiteID: siteID, Slug: ids.Random(8), CreatedAt: ids.Now(), CreatedBy: strings.TrimSpace(createdBy)}
	if in.Password != "" {
		if err := sh.setPassword(in.Password); err != nil {
			return Share{}, err
		}
	}
	if in.SegmentID != "" {
		sh.SegmentID = in.SegmentID
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO shares (`+shareCols+`) VALUES (?,?,?,?,?,?,?,?)`,
		sh.ID, sh.SiteID, sh.Slug, sh.CreatedAt, sh.CreatedBy, sh.passwordHash, sh.unlockToken, sh.SegmentID); err != nil {
		return Share{}, err
	}
	return sh, nil
}

// UpdateShare changes a link's password and segment lock without changing its
// slug, so existing bookmarks keep working.
func (s *Store) UpdateShare(ctx context.Context, siteID, id string, in ShareInput) (Share, error) {
	sh, err := s.get(ctx, `WHERE site_id = ? AND id = ?`, siteID, id)
	if err != nil {
		return Share{}, err
	}
	switch {
	case in.ClearPassword:
		sh.passwordHash, sh.unlockToken = "", ""
		sh.PasswordProtected = false
	case in.Password != "":
		if err := sh.setPassword(in.Password); err != nil {
			return Share{}, err
		}
	}
	switch {
	case in.ClearSegment:
		sh.SegmentID = ""
	case in.SegmentID != "":
		sh.SegmentID = in.SegmentID
	}
	res, err := s.db.ExecContext(ctx, `UPDATE shares SET password_hash=?, unlock_token=?, segment_id=? WHERE site_id=? AND id=?`,
		sh.passwordHash, sh.unlockToken, sh.SegmentID, siteID, id)
	if err != nil {
		return Share{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Share{}, ErrNotFound
	}
	return sh, nil
}

func (sh *Share) setPassword(password string) error {
	if len(password) > maxSharePassword {
		return ErrInvalid
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	sh.passwordHash, sh.unlockToken = string(hash), ids.Random(24)
	sh.PasswordProtected = true
	return nil
}

// GetShare returns one of a site's shares.
func (s *Store) GetShare(ctx context.Context, siteID, id string) (Share, error) {
	return s.get(ctx, `WHERE site_id = ? AND id = ?`, siteID, id)
}

// ShareBySlug resolves a public slug.
func (s *Store) ShareBySlug(ctx context.Context, slug string) (Share, error) {
	slug = strings.TrimSpace(slug)
	if !shareSlugRe.MatchString(slug) {
		return Share{}, ErrNotFound
	}
	return s.get(ctx, `WHERE slug = ?`, slug)
}

func (s *Store) get(ctx context.Context, where string, args ...any) (Share, error) {
	var sh Share
	err := scanShare(s.db.QueryRowContext(ctx, `SELECT `+shareCols+` FROM shares `+where, args...), &sh)
	if err != nil {
		return Share{}, ErrNotFound
	}
	return sh, nil
}

// DeleteShare revokes a share.
func (s *Store) DeleteShare(ctx context.Context, siteID, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM shares WHERE id = ? AND site_id = ?`, id, siteID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Package sites manages the tracked websites.
package sites

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/enrich"
	"github.com/philippdormann/umago/server/internal/ids"
	"github.com/philippdormann/umago/server/internal/stats"
)

// ErrNotFound is returned when a site does not exist.
var ErrNotFound = errors.New("site not found")

// ErrInvalid wraps validation failures.
var ErrInvalid = errors.New("invalid site")

// Site is a tracked website.
type Site struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Domain      string `json:"domain"`
	HomeCountry string `json:"home_country"`
	// Accent overrides the account-wide colour on this site's dashboard.
	// Empty follows the global setting.
	Accent string `json:"accent"`
	// DefaultRange is the range this site's dashboard opens on. Empty means
	// the server default.
	DefaultRange string `json:"default_range"`
	// OwnerTeamID pins the site to a team; empty is visible to everyone.
	OwnerTeamID string `json:"owner_team_id"`
	// BadgeEnabled allows the public visitor badge SVG for this site.
	BadgeEnabled bool `json:"badge_enabled"`
	// BehaviorRollupsEnabled keeps the forever event-property and identified
	// user rollups (daily_event_props, daily_users) for this site.
	BehaviorRollupsEnabled bool   `json:"behavior_rollups_enabled"`
	HasFavicon             bool   `json:"has_favicon"`
	Position               int    `json:"position"`
	CreatedAt              string `json:"created_at"`
	UpdatedAt              string `json:"updated_at"`
}

// Input is the writable subset of a site.
type Input struct {
	Name                   *string `json:"name"`
	Domain                 *string `json:"domain"`
	HomeCountry            *string `json:"home_country"`
	Accent                 *string `json:"accent"`
	DefaultRange           *string `json:"default_range"`
	OwnerTeamID            *string `json:"owner_team_id"`
	BadgeEnabled           *bool   `json:"badge_enabled"`
	BehaviorRollupsEnabled *bool   `json:"behavior_rollups_enabled"`
}

// Store persists sites and keeps an in-memory index for the ingest path.
type Store struct {
	db *database.DB

	mu    sync.RWMutex
	byID  map[string]Site
	ready bool
}

// New returns a Store.
func New(db *database.DB) *Store { return &Store{db: db, byID: map[string]Site{}} }

const cols = `id, name, domain, home_country, accent, default_range, owner_team_id, favicon IS NOT NULL, position, created_at, updated_at, badge_enabled, behavior_rollups_enabled`

func scan(row interface{ Scan(...any) error }) (Site, error) {
	var s Site
	var fav any
	var badge, behavior int
	err := row.Scan(&s.ID, &s.Name, &s.Domain, &s.HomeCountry, &s.Accent, &s.DefaultRange, &s.OwnerTeamID, &fav, &s.Position, &s.CreatedAt, &s.UpdatedAt, &badge, &behavior)
	s.HasFavicon = hasFavicon(fav)
	s.BadgeEnabled = badge != 0
	s.BehaviorRollupsEnabled = behavior != 0
	return s, err
}

func boolIntSite(v bool) int {
	if v {
		return 1
	}
	return 0
}

// hasFavicon interprets `favicon IS NOT NULL`: Postgres returns bool,
// SQLite returns 0/1.
func hasFavicon(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case int64:
		return t == 1
	case int32:
		return t == 1
	case int:
		return t == 1
	case []byte:
		return len(t) == 1 && t[0] == '1'
	case string:
		return t == "1" || t == "true" || t == "t"
	default:
		return false
	}
}

// A host is either a dotted name with an alphabetic suffix, or a single
// label like localhost or an intranet name. IP literals stay out.
var domainRe = regexp.MustCompile(`^([a-z0-9-]+(\.[a-z0-9-]+)*\.[a-z]{2,63}|[a-z0-9]([a-z0-9-]*[a-z0-9])?)(:\d{1,5})?$`)

// NormaliseDomain lower-cases, strips scheme, path and a leading www.
func NormaliseDomain(raw string) (string, error) {
	d := strings.ToLower(strings.TrimSpace(raw))
	d = strings.TrimPrefix(strings.TrimPrefix(d, "https://"), "http://")
	if i := strings.IndexAny(d, "/?#"); i >= 0 {
		d = d[:i]
	}
	d = strings.TrimPrefix(d, "www.")
	if d == "" {
		return "", fmt.Errorf("%w: domain is required", ErrInvalid)
	}
	if !domainRe.MatchString(d) {
		return "", fmt.Errorf("%w: %q is not a valid domain", ErrInvalid, d)
	}
	return d, nil
}

var hexRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// validAccent accepts an empty string (follow the global accent) or a hex
// colour, stored upper-case like the account-wide one.
func validAccent(a string) (string, error) {
	a = strings.TrimSpace(a)
	if a == "" {
		return "", nil
	}
	if !hexRe.MatchString(a) {
		return "", fmt.Errorf("%w: accent must be a hex colour like #7C83E8", ErrInvalid)
	}
	return strings.ToUpper(a), nil
}

// validRange accepts an empty string (use the server default) or one of the
// ranges the dashboard supports.
func validRange(r string) (string, error) {
	r = strings.TrimSpace(r)
	if r == "" {
		return "", nil
	}
	if !stats.ValidRange(r) || r == "custom" {
		return "", fmt.Errorf("%w: default_range must be one of %s", ErrInvalid, strings.Join(stats.Ranges, ", "))
	}
	return r, nil
}

func validCountry(cc string) (string, error) {
	if strings.TrimSpace(cc) == "" {
		return "", nil
	}
	if code := enrich.CountryCode(cc); code != "" {
		return code, nil
	}
	return "", fmt.Errorf("%w: home_country must be a two-letter country code", ErrInvalid)
}

// Create inserts a site.
func (s *Store) Create(ctx context.Context, in Input) (Site, error) {
	if in.Domain == nil {
		return Site{}, fmt.Errorf("%w: domain is required", ErrInvalid)
	}
	d, err := NormaliseDomain(*in.Domain)
	if err != nil {
		return Site{}, err
	}
	site := Site{ID: ids.New("site"), Domain: d}
	if in.Name != nil {
		site.Name = strings.TrimSpace(*in.Name)
	}
	if site.Name == "" {
		site.Name = d
	}
	if len(site.Name) > 80 {
		return Site{}, fmt.Errorf("%w: name must be 80 characters or fewer", ErrInvalid)
	}
	if in.HomeCountry != nil {
		if site.HomeCountry, err = validCountry(*in.HomeCountry); err != nil {
			return Site{}, err
		}
	}
	if in.Accent != nil {
		if site.Accent, err = validAccent(*in.Accent); err != nil {
			return Site{}, err
		}
	}
	if in.DefaultRange != nil {
		if site.DefaultRange, err = validRange(*in.DefaultRange); err != nil {
			return Site{}, err
		}
	}
	now := ids.Now()
	site.CreatedAt, site.UpdatedAt = now, now
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(position), 0) + 1 FROM sites`).Scan(&site.Position); err != nil {
		return Site{}, err
	}
	if in.OwnerTeamID != nil {
		site.OwnerTeamID = strings.TrimSpace(*in.OwnerTeamID)
	}
	site.BadgeEnabled = true
	if in.BadgeEnabled != nil {
		site.BadgeEnabled = *in.BadgeEnabled
	}
	site.BehaviorRollupsEnabled = true
	if in.BehaviorRollupsEnabled != nil {
		site.BehaviorRollupsEnabled = *in.BehaviorRollupsEnabled
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO sites (id, name, domain, home_country, accent, default_range, owner_team_id, position, created_at, updated_at, badge_enabled, behavior_rollups_enabled) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		site.ID, site.Name, site.Domain, site.HomeCountry, site.Accent, site.DefaultRange, site.OwnerTeamID, site.Position, site.CreatedAt, site.UpdatedAt, boolIntSite(site.BadgeEnabled), boolIntSite(site.BehaviorRollupsEnabled))
	if database.IsUniqueViolation(err) {
		return Site{}, fmt.Errorf("%w: %s is already tracked", ErrInvalid, d)
	}
	if err != nil {
		return Site{}, err
	}
	s.invalidate()
	return site, nil
}

// Update applies the non-nil fields of in.
func (s *Store) Update(ctx context.Context, id string, in Input) (Site, error) {
	site, err := s.Get(ctx, id)
	if err != nil {
		return Site{}, err
	}
	if in.Name != nil {
		n := strings.TrimSpace(*in.Name)
		if n == "" || len(n) > 80 {
			return Site{}, fmt.Errorf("%w: name must be 1-80 characters", ErrInvalid)
		}
		site.Name = n
	}
	if in.Domain != nil {
		d, err := NormaliseDomain(*in.Domain)
		if err != nil {
			return Site{}, err
		}
		site.Domain = d
	}
	if in.HomeCountry != nil {
		if site.HomeCountry, err = validCountry(*in.HomeCountry); err != nil {
			return Site{}, err
		}
	}
	if in.Accent != nil {
		if site.Accent, err = validAccent(*in.Accent); err != nil {
			return Site{}, err
		}
	}
	if in.DefaultRange != nil {
		if site.DefaultRange, err = validRange(*in.DefaultRange); err != nil {
			return Site{}, err
		}
	}
	if in.OwnerTeamID != nil {
		site.OwnerTeamID = strings.TrimSpace(*in.OwnerTeamID)
	}
	if in.BadgeEnabled != nil {
		site.BadgeEnabled = *in.BadgeEnabled
	}
	if in.BehaviorRollupsEnabled != nil {
		site.BehaviorRollupsEnabled = *in.BehaviorRollupsEnabled
	}
	site.UpdatedAt = ids.Now()
	_, err = s.db.ExecContext(ctx, `UPDATE sites SET name=?, domain=?, home_country=?, accent=?, default_range=?, owner_team_id=?, badge_enabled=?, behavior_rollups_enabled=?, updated_at=? WHERE id=?`,
		site.Name, site.Domain, site.HomeCountry, site.Accent, site.DefaultRange, site.OwnerTeamID, boolIntSite(site.BadgeEnabled), boolIntSite(site.BehaviorRollupsEnabled), site.UpdatedAt, site.ID)
	if database.IsUniqueViolation(err) {
		return Site{}, fmt.Errorf("%w: %s is already tracked", ErrInvalid, site.Domain)
	}
	if err != nil {
		return Site{}, err
	}
	s.invalidate()
	return site, nil
}

// List returns every site in display order.
func (s *Store) List(ctx context.Context) ([]Site, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+cols+` FROM sites ORDER BY position ASC, created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Site{}
	for rows.Next() {
		st, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// Get returns a site by id.
func (s *Store) Get(ctx context.Context, id string) (Site, error) {
	st, err := scan(s.db.QueryRowContext(ctx, `SELECT `+cols+` FROM sites WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Site{}, ErrNotFound
	}
	return st, err
}

// Lookup resolves a site id from the in-memory index; used on the ingest
// path so no query runs per event.
func (s *Store) Lookup(ctx context.Context, id string) (Site, bool) {
	s.mu.RLock()
	if s.ready {
		st, ok := s.byID[id]
		s.mu.RUnlock()
		return st, ok
	}
	s.mu.RUnlock()
	list, err := s.List(ctx)
	if err != nil {
		return Site{}, false
	}
	s.mu.Lock()
	s.byID = map[string]Site{}
	for _, st := range list {
		s.byID[st.ID] = st
	}
	s.ready = true
	st, ok := s.byID[id]
	s.mu.Unlock()
	return st, ok
}

func (s *Store) invalidate() {
	s.mu.Lock()
	s.ready = false
	s.mu.Unlock()
}

// Reorder sets display positions to follow idList.
func (s *Store) Reorder(ctx context.Context, idList []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE sites SET position = position + ?`, len(idList)); err != nil {
		return err
	}
	for i, id := range idList {
		if _, err := tx.ExecContext(ctx, `UPDATE sites SET position = ? WHERE id = ?`, i+1, id); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.invalidate()
	return nil
}

// siteTables are every table keyed by site_id. Delete clears all of them so a
// removed site leaves no events, rollups, connections, links, shares or
// notification rules behind.
var siteTables = []string{
	"event_data", "events", "visits", "hourly_stats", "daily_stats", "visit_stats", "daily_event_props", "daily_users",
	"google_connections", "search_terms", "polar_connections", "polar_orders",
	"links", "funnels", "shares", "mail_reports", "mail_report_sent", "annotations", "notification_rules",
	"goals", "site_grants", "segments",
}

// Delete removes a site and all of its data.
func (s *Store) Delete(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM sites WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	for _, table := range siteTables {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE site_id = ?`, id); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.invalidate()
	return nil
}

// SetFavicon stores the site's icon bytes.
func (s *Store) SetFavicon(ctx context.Context, id string, data []byte, ctype string) error {
	var blob any
	if len(data) > 0 {
		blob = data
	}
	_, err := s.db.ExecContext(ctx, `UPDATE sites SET favicon=?, favicon_type=?, favicon_at=? WHERE id=?`, blob, ctype, ids.Now(), id)
	s.invalidate()
	return err
}

// Favicon returns the stored icon.
func (s *Store) Favicon(ctx context.Context, id string) (data []byte, ctype string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT favicon, favicon_type FROM sites WHERE id = ?`, id).Scan(&data, &ctype)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrNotFound
	}
	return data, ctype, err
}

// StaleFavicons returns sites whose icon is missing or older than `before`.
func (s *Store) StaleFavicons(ctx context.Context, before string) ([]Site, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+cols+` FROM sites WHERE favicon_at = '' OR favicon_at < ?`, before)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Site
	for rows.Next() {
		st, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

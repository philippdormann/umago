// Package notifications sends per-site alerts to chat webhooks and generic
// endpoints. Ingest only drops a candidate onto a buffered channel; matching,
// rendering and delivery run in background workers with a short timeout and
// bounded retries. No third-party client library is used.
package notifications

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/events"
	"github.com/philippdormann/umago/server/internal/ids"
	"github.com/philippdormann/umago/server/internal/netguard"
	"github.com/philippdormann/umago/server/internal/secret"
)

// Channel and trigger values stored in notification_rules.
const (
	ChannelSlack      = "slack"
	ChannelMattermost = "mattermost"
	ChannelTelegram   = "telegram"
	ChannelWebhook    = "webhook"

	TriggerEvent   = "event"
	TriggerTraffic = "traffic"
	TriggerAnomaly = "anomaly"

	WindowHourly = "hourly"
	WindowDaily  = "daily"

	MetricPageviews = "pageviews"
	MetricVisitors  = "visitors"

	ModeThreshold = "threshold"
	ModeSpike     = "spike"
	// Anomaly modes name the direction that fires; the deviation floor is
	// SpikePercent (default 30) and the materiality floor is Threshold.
	ModeAnomalyUp   = "anomaly_up"
	ModeAnomalyDown = "anomaly_down"
	ModeAnomalyBoth = "anomaly_both"

	DirectionUp   = "up"
	DirectionDown = "down"
	DirectionBoth = "both"

	DefaultTemplate = "{{site}}: {{metric}} {{value}} at {{time}}"

	maxTargetLen   = 2000
	maxTemplateLen = 2000
	maxChatIDLen   = 100
	maxNameLen     = 80
	maxProps       = 20
	maxPropKey     = 100
	maxPropValue   = 500
)

// Errors returned by the store; the API maps both to 404 and 422.
var (
	ErrNotFound = errors.New("notification rule not found")
	ErrInvalid  = errors.New("invalid notification rule")
)

// Rule is one per-site notification rule. URL and Token hold plaintext only
// in memory: they are sealed before reaching the database and tagged json:"-"
// so a GET response can never include them.
type Rule struct {
	ID           string         `json:"id"`
	SiteID       string         `json:"site_id"`
	SiteName     string         `json:"site_name"`
	Name         string         `json:"name"`
	Channel      string         `json:"channel"`
	Enabled      bool           `json:"enabled"`
	URL          string         `json:"-"`
	Token        string         `json:"-"`
	ChatID       string         `json:"chat_id"`
	URLSet       bool           `json:"url_set"`
	TokenSet     bool           `json:"token_set"`
	URLHint      string         `json:"url_hint,omitempty"`
	TargetHash   string         `json:"target_hash,omitempty"`
	Trigger      string         `json:"trigger"`
	EventName    string         `json:"event_name"`
	PropFilters  string         `json:"-"`
	Props        map[string]any `json:"props"`
	Window       string         `json:"window"`
	Metric       string         `json:"metric"`
	Mode         string         `json:"mode"`
	Threshold    int            `json:"threshold"`
	SpikePercent int            `json:"spike_percent"`
	Template     string         `json:"template"`
	LastFired    string         `json:"last_fired"`
	CreatedAt    string         `json:"created_at"`
	UpdatedAt    string         `json:"updated_at"`
	// Dim/DimKey narrow an anomaly rule to one breakdown key ("" = site
	// total). Direction is both|up|down for anomaly triggers.
	Dim       string `json:"dim"`
	DimKey    string `json:"dim_key"`
	Direction string `json:"direction"`
}

// Input is the writable subset of a rule. Empty URL/Token values on an update
// keep the stored secret; the API never asks a client to echo one back.
type Input struct {
	Name         string         `json:"name"`
	Channel      string         `json:"channel"`
	Enabled      *bool          `json:"enabled"`
	URL          string         `json:"url"`
	Token        string         `json:"token"`
	ChatID       string         `json:"chat_id"`
	Trigger      string         `json:"trigger"`
	EventName    string         `json:"event_name"`
	Props        map[string]any `json:"props"`
	Window       string         `json:"window"`
	Metric       string         `json:"metric"`
	Mode         string         `json:"mode"`
	Threshold    int            `json:"threshold"`
	SpikePercent int            `json:"spike_percent"`
	Template     string         `json:"template"`
	Dim          string         `json:"dim"`
	DimKey       string         `json:"dim_key"`
	Direction    string         `json:"direction"`
}

// Store persists rules, sealing secrets when a box is configured.
type Store struct {
	db  *database.DB
	box *secret.Box
	// AllowPrivateTargets permits loopback, private and link-local webhook
	// destinations for self-hosted setups. Off by default; the delivery
	// client still refuses them unless this is set.
	AllowPrivateTargets bool
	// RequireEncryption refuses to store webhook URLs or bot tokens when
	// no encryption box is configured, so a secret never lands in the
	// database in plaintext by accident. Set by the server entrypoint.
	RequireEncryption bool
}

func (s *Store) checkEncryption() error {
	if s.RequireEncryption && s.box == nil {
		return fmt.Errorf("%w: UMAGO_ENCRYPTION_KEY is required before storing notification secrets", ErrInvalid)
	}
	return nil
}

// New returns a Store. A nil box stores secrets in plaintext, matching the
// behaviour of other integrations when UMAGO_ENCRYPTION_KEY is not set.
func New(db *database.DB, box *secret.Box) *Store { return &Store{db: db, box: box} }

const ruleCols = `r.id, r.site_id, s.name, r.name, r.channel, r.enabled, r.url, r.token,
	r.chat_id, r.trigger_kind, r.event_name, r.prop_filters, r.rollup_window, r.metric,
	r.compare_mode, r.threshold, r.spike_percent, r.template, r.last_fired, r.created_at, r.updated_at,
	r.dim, r.dim_key, r.direction`

const ruleFrom = ` FROM notification_rules r JOIN sites s ON s.id = r.site_id`

// Fingerprint marks a secret in logs and API views without revealing it.
func Fingerprint(value string) string {
	if value == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(value))
	return "sha256:" + hex.EncodeToString(sum[:6])
}

// maskURL keeps only the scheme and host: webhook paths carry the credential.
func maskURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host + "/***"
}

// targetSecret is the value that identifies the destination for logging: the
// webhook URL, or the bot token plus chat id for Telegram.
func (r Rule) targetSecret() string {
	if r.Channel == ChannelTelegram {
		return r.Token + "|" + r.ChatID
	}
	return r.URL
}

// decorate fills derived, non-secret fields used in API responses.
func (r *Rule) decorate() {
	r.URLSet, r.TokenSet = r.URL != "", r.Token != ""
	r.URLHint = maskURL(r.URL)
	r.TargetHash = Fingerprint(r.targetSecret())
	r.Props = map[string]any{}
	if r.PropFilters != "" {
		_ = json.Unmarshal([]byte(r.PropFilters), &r.Props)
	}
}

func (s *Store) scan(row interface{ Scan(...any) error }) (Rule, error) {
	var r Rule
	var enabled int64
	err := row.Scan(&r.ID, &r.SiteID, &r.SiteName, &r.Name, &r.Channel, &enabled, &r.URL, &r.Token,
		&r.ChatID, &r.Trigger, &r.EventName, &r.PropFilters, &r.Window, &r.Metric,
		&r.Mode, &r.Threshold, &r.SpikePercent, &r.Template, &r.LastFired, &r.CreatedAt, &r.UpdatedAt,
		&r.Dim, &r.DimKey, &r.Direction)
	if err != nil {
		return r, err
	}
	r.Enabled = enabled != 0
	for _, field := range []*string{&r.URL, &r.Token} {
		plain, err := s.box.Open(*field)
		if err != nil {
			return Rule{}, fmt.Errorf("open notification secret for rule %s: %w", r.ID, err)
		}
		*field = plain
	}
	r.decorate()
	return r, nil
}

// normalise validates in and applies defaults. When existing is not nil, an
// empty URL or token keeps the stored secret.
func (s *Store) normalise(in Input, existing *Rule) (Rule, error) {
	r := Rule{}
	if existing != nil {
		r = *existing
	}
	r.Name = strings.TrimSpace(in.Name)
	if len(r.Name) > maxNameLen {
		return r, fmt.Errorf("%w: name must be %d characters or fewer", ErrInvalid, maxNameLen)
	}
	channel := strings.ToLower(strings.TrimSpace(in.Channel))
	if channel == "" {
		channel = ChannelWebhook
	}
	if channel != ChannelSlack && channel != ChannelMattermost && channel != ChannelTelegram && channel != ChannelWebhook {
		return r, fmt.Errorf("%w: channel must be slack, mattermost, telegram or webhook", ErrInvalid)
	}
	r.Channel = channel
	if in.Enabled != nil {
		r.Enabled = *in.Enabled
	} else if existing == nil {
		r.Enabled = true
	}
	r.URL, r.Token = strings.TrimSpace(in.URL), strings.TrimSpace(in.Token)
	if existing != nil {
		// A blank secret keeps the stored one, so editing a rule never
		// requires the client to echo a credential back.
		if r.URL == "" {
			r.URL = existing.URL
		}
		if r.Token == "" {
			r.Token = existing.Token
		}
	}
	if r.URL != "" {
		if len(r.URL) > maxTargetLen || !netguard.ValidTarget(r.URL) || !s.targetAllowed(r.URL) {
			return r, fmt.Errorf("%w: url must be an absolute http(s) target with a public address (set UMAGO_NOTIFICATIONS_ALLOW_PRIVATE_TARGETS for internal destinations)", ErrInvalid)
		}
	}
	if r.Token != "" && len(r.Token) > maxTargetLen {
		return r, fmt.Errorf("%w: token is too long", ErrInvalid)
	}
	r.ChatID = strings.TrimSpace(in.ChatID)
	if len(r.ChatID) > maxChatIDLen {
		return r, fmt.Errorf("%w: chat_id must be %d characters or fewer", ErrInvalid, maxChatIDLen)
	}
	if channel == ChannelTelegram {
		if r.Token == "" {
			return r, fmt.Errorf("%w: telegram needs a bot token", ErrInvalid)
		}
		if r.ChatID == "" {
			return r, fmt.Errorf("%w: telegram needs a chat_id", ErrInvalid)
		}
		// The bot token travels in the request path to the configured
		// API base. Changing that host while silently keeping the
		// stored token would hand the token to the new host, so a host
		// change requires the token to be supplied again.
		if existing != nil && strings.TrimSpace(in.Token) == "" {
			baseHost := func(raw string) string {
				if strings.TrimSpace(raw) == "" {
					return "api.telegram.org"
				}
				u, err := url.Parse(raw)
				if err != nil {
					return ""
				}
				return strings.ToLower(u.Hostname())
			}
			if baseHost(r.URL) != baseHost(existing.URL) {
				return r, fmt.Errorf("%w: supply the bot token again when changing the Telegram API host", ErrInvalid)
			}
		}
	} else if r.URL == "" {
		return r, fmt.Errorf("%w: url is required for %s", ErrInvalid, channel)
	}

	r.Trigger = strings.ToLower(strings.TrimSpace(in.Trigger))
	if r.Trigger == "" {
		r.Trigger = TriggerEvent
	}
	if r.Trigger != TriggerEvent && r.Trigger != TriggerTraffic && r.Trigger != TriggerAnomaly {
		return r, fmt.Errorf("%w: trigger must be event, traffic or anomaly", ErrInvalid)
	}
	r.Dim = strings.ToLower(strings.TrimSpace(in.Dim))
	r.DimKey = strings.TrimSpace(in.DimKey)
	if len(r.Dim) > 40 || len(r.DimKey) > 500 {
		return r, fmt.Errorf("%w: dim and dim_key are too long", ErrInvalid)
	}
	r.Direction = strings.ToLower(strings.TrimSpace(in.Direction))
	if r.Direction == "" {
		r.Direction = DirectionBoth
	}
	if r.Direction != DirectionUp && r.Direction != DirectionDown && r.Direction != DirectionBoth {
		return r, fmt.Errorf("%w: direction must be up, down or both", ErrInvalid)
	}
	r.EventName = strings.TrimSpace(in.EventName)
	r.Window = strings.ToLower(strings.TrimSpace(in.Window))
	if r.Window == "" {
		r.Window = WindowHourly
	}
	r.Metric = strings.ToLower(strings.TrimSpace(in.Metric))
	if r.Metric == "" {
		r.Metric = MetricPageviews
	}
	r.Mode = strings.ToLower(strings.TrimSpace(in.Mode))
	if r.Mode == "" {
		r.Mode = ModeThreshold
	}
	r.Threshold, r.SpikePercent = in.Threshold, in.SpikePercent
	switch r.Trigger {
	case TriggerEvent:
		if r.EventName == "" || len(r.EventName) > 50 {
			return r, fmt.Errorf("%w: event_name must be 1-50 characters", ErrInvalid)
		}
	case TriggerTraffic:
		if r.Window != WindowHourly && r.Window != WindowDaily {
			return r, fmt.Errorf("%w: window must be hourly or daily", ErrInvalid)
		}
		if r.Metric != MetricPageviews && r.Metric != MetricVisitors {
			return r, fmt.Errorf("%w: metric must be pageviews or visitors", ErrInvalid)
		}
		if r.Mode != ModeThreshold && r.Mode != ModeSpike {
			return r, fmt.Errorf("%w: mode must be threshold or spike", ErrInvalid)
		}
		if r.Threshold < 0 || r.SpikePercent < 0 || r.Threshold > 1_000_000 || r.SpikePercent > 10000 {
			return r, fmt.Errorf("%w: threshold and spike_percent are out of range", ErrInvalid)
		}
		if r.Mode == ModeThreshold && r.Threshold == 0 {
			return r, fmt.Errorf("%w: threshold must be positive", ErrInvalid)
		}
		if r.Mode == ModeSpike && r.SpikePercent == 0 {
			return r, fmt.Errorf("%w: spike_percent must be positive", ErrInvalid)
		}
	case TriggerAnomaly:
		if r.Window != WindowHourly && r.Window != WindowDaily {
			return r, fmt.Errorf("%w: window must be hourly or daily", ErrInvalid)
		}
		if r.Metric != MetricPageviews && r.Metric != MetricVisitors {
			return r, fmt.Errorf("%w: metric must be pageviews or visitors", ErrInvalid)
		}
		// Mode is optional for anomalies: anomaly_up/down/both, with the
		// direction field as the fallback spelling.
		switch r.Mode {
		case "", ModeAnomalyUp, ModeAnomalyDown, ModeAnomalyBoth:
			if r.Mode == ModeAnomalyUp {
				r.Direction = DirectionUp
			} else if r.Mode == ModeAnomalyDown {
				r.Direction = DirectionDown
			}
			if r.Mode == "" {
				r.Mode = ModeAnomalyBoth
				if r.Direction == DirectionUp {
					r.Mode = ModeAnomalyUp
				} else if r.Direction == DirectionDown {
					r.Mode = ModeAnomalyDown
				}
			}
		default:
			return r, fmt.Errorf("%w: mode must be anomaly_up, anomaly_down or anomaly_both", ErrInvalid)
		}
		if r.SpikePercent == 0 {
			r.SpikePercent = 30 // deviation floor in percent
		}
		if r.Threshold < 0 || r.SpikePercent < 0 || r.Threshold > 1_000_000 || r.SpikePercent > 10000 {
			return r, fmt.Errorf("%w: threshold and spike_percent are out of range", ErrInvalid)
		}
		if r.Dim != "" && r.DimKey == "" {
			return r, fmt.Errorf("%w: dim_key is required when dim is set", ErrInvalid)
		}
		if r.Dim == "total" {
			r.Dim = ""
		}
	}

	if len(in.Props) > maxProps {
		return r, fmt.Errorf("%w: at most %d property filters are allowed", ErrInvalid, maxProps)
	}
	filters := map[string]any{}
	for k, v := range in.Props {
		if len(k) > maxPropKey {
			return r, fmt.Errorf("%w: property key must be %d characters or fewer", ErrInvalid, maxPropKey)
		}
		s := events.Scalar(v)
		if len(s) > maxPropValue {
			return r, fmt.Errorf("%w: property value must be %d characters or fewer", ErrInvalid, maxPropValue)
		}
		filters[k] = s
	}
	b, err := json.Marshal(filters)
	if err != nil {
		return r, fmt.Errorf("%w: property filters cannot be encoded", ErrInvalid)
	}
	r.PropFilters = string(b)
	r.Template = strings.TrimSpace(in.Template)
	if r.Template == "" {
		r.Template = DefaultTemplate
	}
	if len(r.Template) > maxTemplateLen {
		return r, fmt.Errorf("%w: template must be %d characters or fewer", ErrInvalid, maxTemplateLen)
	}
	r.decorate()
	return r, nil
}

// targetAllowed rejects non-public addresses when private targets are not
// opted into. A failed DNS lookup is not fatal here: the delivery client
// checks every connection again, including redirects.
func (s *Store) targetAllowed(raw string) bool {
	if s.AllowPrivateTargets {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil {
		return netguard.Allowed(ip)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, u.Hostname())
	if err != nil || len(ips) == 0 {
		return true
	}
	for _, candidate := range ips {
		if !netguard.Allowed(candidate.IP) {
			return false
		}
	}
	return true
}

// Create validates and stores a new rule for siteID.
func (s *Store) Create(ctx context.Context, siteID string, in Input) (Rule, error) {
	if err := s.checkEncryption(); err != nil {
		return Rule{}, err
	}
	r, err := s.normalise(in, nil)
	if err != nil {
		return Rule{}, err
	}
	r.ID, r.SiteID = ids.New("ntf"), siteID
	if err := s.db.QueryRowContext(ctx, `SELECT name FROM sites WHERE id = ?`, siteID).Scan(&r.SiteName); err != nil {
		return Rule{}, err
	}
	now := ids.Now()
	r.CreatedAt, r.UpdatedAt = now, now
	target, err := s.box.Seal(r.URL)
	if err != nil {
		return Rule{}, fmt.Errorf("seal notification url: %w", err)
	}
	token, err := s.box.Seal(r.Token)
	if err != nil {
		return Rule{}, fmt.Errorf("seal notification token: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO notification_rules (`+ruleInsertCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.ID, r.SiteID, r.Name, r.Channel, boolInt(r.Enabled), target, token, r.ChatID, r.Trigger, r.EventName,
		r.PropFilters, r.Window, r.Metric, r.Mode, r.Threshold, r.SpikePercent, r.Template, r.LastFired, r.CreatedAt, r.UpdatedAt,
		r.Dim, r.DimKey, r.Direction)
	if err != nil {
		return Rule{}, err
	}
	return r, nil
}

const ruleInsertCols = `id, site_id, name, channel, enabled, url, token, chat_id, trigger_kind, event_name,
	prop_filters, rollup_window, metric, compare_mode, threshold, spike_percent, template, last_fired, created_at, updated_at,
	dim, dim_key, direction`

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// List returns a site's rules newest first, without secrets.
func (s *Store) List(ctx context.Context, siteID string) ([]Rule, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+ruleCols+ruleFrom+` WHERE r.site_id = ? ORDER BY r.created_at DESC`, siteID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAll(s, rows)
}

// AllAnomalies returns every enabled anomaly rule, joined with its site name.
func (s *Store) AllAnomalies(ctx context.Context) ([]Rule, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+ruleCols+ruleFrom+` WHERE r.trigger_kind = ? AND r.enabled = 1 ORDER BY r.site_id`, TriggerAnomaly)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAll(s, rows)
}

// AllTraffic returns every enabled rollup rule, joined with its site name.
func (s *Store) AllTraffic(ctx context.Context) ([]Rule, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+ruleCols+ruleFrom+` WHERE r.trigger_kind = ? AND r.enabled = 1 ORDER BY r.site_id`, TriggerTraffic)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAll(s, rows)
}

func scanAll(s *Store, rows *sql.Rows) ([]Rule, error) {
	out := []Rule{}
	for rows.Next() {
		r, err := s.scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Get returns one rule or ErrNotFound.
func (s *Store) Get(ctx context.Context, siteID, id string) (Rule, error) {
	r, err := s.scan(s.db.QueryRowContext(ctx, `SELECT `+ruleCols+ruleFrom+` WHERE r.site_id = ? AND r.id = ?`, siteID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Rule{}, ErrNotFound
	}
	return r, err
}

// Update replaces a rule's writable fields. A blank url or token in in keeps
// the stored value, so the API can edit a rule without echoing its secrets.
func (s *Store) Update(ctx context.Context, siteID, id string, in Input) (Rule, error) {
	if err := s.checkEncryption(); err != nil {
		return Rule{}, err
	}
	old, err := s.Get(ctx, siteID, id)
	if err != nil {
		return Rule{}, err
	}
	r, err := s.normalise(in, &old)
	if err != nil {
		return Rule{}, err
	}
	r.ID, r.SiteID, r.CreatedAt, r.LastFired = old.ID, old.SiteID, old.CreatedAt, old.LastFired
	r.UpdatedAt = ids.Now()
	target, err := s.box.Seal(r.URL)
	if err != nil {
		return Rule{}, err
	}
	token, err := s.box.Seal(r.Token)
	if err != nil {
		return Rule{}, err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE notification_rules SET name=?, channel=?, enabled=?, url=?, token=?, chat_id=?,
		trigger_kind=?, event_name=?, prop_filters=?, rollup_window=?, metric=?, compare_mode=?, threshold=?,
		spike_percent=?, template=?, dim=?, dim_key=?, direction=?, updated_at=? WHERE site_id=? AND id=?`,
		r.Name, r.Channel, boolInt(r.Enabled), target, token, r.ChatID, r.Trigger, r.EventName, r.PropFilters,
		r.Window, r.Metric, r.Mode, r.Threshold, r.SpikePercent, r.Template, r.Dim, r.DimKey, r.Direction, r.UpdatedAt, siteID, id)
	if err != nil {
		return Rule{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Rule{}, ErrNotFound
	}
	return r, nil
}

// Delete removes a rule.
func (s *Store) Delete(ctx context.Context, siteID, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM notification_rules WHERE site_id = ? AND id = ?`, siteID, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// MarkFired claims period for ruleID. The conditional update makes repeated
// rollup checks in the same period deliver at most one alert.
func (s *Store) MarkFired(ctx context.Context, ruleID, period string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE notification_rules SET last_fired = ? WHERE id = ? AND last_fired <> ?`, period, ruleID, period)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

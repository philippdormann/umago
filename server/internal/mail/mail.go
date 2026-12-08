// Package mail renders and delivers scheduled site reports over SMTP.
package mail

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	htmltemplate "html/template"
	"io"
	"log/slog"
	stdmail "net/mail"
	"strings"
	texttemplate "text/template"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/ids"
)

// Schedules a site can pick. "" (also written "off") disables reports.
const (
	ScheduleOff     = ""
	ScheduleWeekly  = "weekly"
	ScheduleMonthly = "monthly"
	ScheduleBoth    = "both"
)

// ErrInvalid wraps validation failures on saved settings.
var ErrInvalid = errors.New("invalid mail report setting")

// Sender delivers one message to all of its recipients. Tests use a fake.
type Sender interface {
	Send(ctx context.Context, to []string, subject, html, text string) error
}

// Config holds the SMTP connection settings and the report time zone.
type Config struct {
	Host, User, Password, From, TLSMode string
	Port                                int
	Location                            *time.Location
	Log                                 *slog.Logger
}

// Site identifies the site named in a report.
type Site struct {
	Name   string
	Domain string
}

type configRow struct {
	SiteID     string
	Schedule   string
	Recipients string
	Site       Site
}

// Period is a completed window in the report time zone. From is inclusive and
// To exclusive; both fall on local midnight.
type Period struct {
	Key       string // idempotency key, e.g. weekly:2026-12-07
	Frequency string // weekly | monthly
	Label     string // Weekly report | Monthly report
	Timezone  string // IANA name used for the window
	From      time.Time
	To        time.Time
}

// View is the API representation of a site's report settings.
type View struct {
	Schedule       string            `json:"schedule"`
	Recipients     string            `json:"recipients"`
	SMTPConfigured bool              `json:"smtp_configured"`
	Timezone       string            `json:"timezone"`
	LastSent       map[string]string `json:"last_sent"`
}

// Patch is a partial update to a site's report settings.
type Patch struct {
	Schedule   *string `json:"schedule"`
	Recipients *string `json:"recipients"`
}

// Store reads report settings, figures and delivery markers.
type Store struct {
	db     *database.DB
	cfg    Config
	sender Sender
}

// New returns a Store. A nil sender (or unconfigured SMTP) disables delivery.
func New(db *database.DB, cfg Config, sender Sender) *Store {
	if cfg.Location == nil {
		cfg.Location = time.UTC
	}
	if cfg.Port == 0 {
		cfg.Port = 587
	}
	if cfg.TLSMode == "" {
		cfg.TLSMode = "starttls"
	}
	return &Store{db: db, cfg: cfg, sender: sender}
}

func (s *Store) log() *slog.Logger {
	if s.cfg.Log != nil {
		return s.cfg.Log
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// View reads the saved settings and the periods already delivered.
func (s *Store) View(ctx context.Context, siteID string) (View, error) {
	v := View{
		LastSent:       map[string]string{},
		SMTPConfigured: s.sender != nil && s.cfg.Host != "" && s.cfg.From != "",
		Timezone:       s.cfg.Location.String(),
	}
	err := s.db.QueryRowContext(ctx, `SELECT schedule, recipients FROM mail_reports WHERE site_id = ?`, siteID).Scan(&v.Schedule, &v.Recipients)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return v, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT period_key, sent_at FROM mail_report_sent WHERE site_id = ? ORDER BY period_key`, siteID)
	if err != nil {
		return v, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, at string
		if err := rows.Scan(&key, &at); err != nil {
			return v, err
		}
		v.LastSent[key] = at
	}
	return v, rows.Err()
}

// Apply validates and saves the non-nil fields of p.
func (s *Store) Apply(ctx context.Context, siteID string, p Patch) (View, error) {
	v, err := s.View(ctx, siteID)
	if err != nil {
		return v, err
	}
	if p.Schedule != nil {
		sch := strings.ToLower(strings.TrimSpace(*p.Schedule))
		if sch == "off" {
			sch = ScheduleOff
		}
		switch sch {
		case ScheduleOff, ScheduleWeekly, ScheduleMonthly, ScheduleBoth:
		default:
			return v, fmt.Errorf("%w: schedule must be off, weekly, monthly or both", ErrInvalid)
		}
		v.Schedule = sch
	}
	if p.Recipients != nil {
		if v.Recipients, err = normalizeRecipients(*p.Recipients); err != nil {
			return v, err
		}
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO mail_reports (site_id, schedule, recipients, updated_at) VALUES (?,?,?,?)
		ON CONFLICT(site_id) DO UPDATE SET schedule = excluded.schedule, recipients = excluded.recipients, updated_at = excluded.updated_at`,
		siteID, v.Schedule, v.Recipients, ids.Now())
	return v, err
}

func normalizeRecipients(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if len(raw) > 2048 {
		return "", fmt.Errorf("%w: recipients must be 2048 characters or fewer", ErrInvalid)
	}
	addrs, err := stdmail.ParseAddressList(raw)
	if err != nil || len(addrs) == 0 {
		return "", fmt.Errorf("%w: recipients must be comma-separated email addresses", ErrInvalid)
	}
	if len(addrs) > 20 {
		return "", fmt.Errorf("%w: at most 20 recipients", ErrInvalid)
	}
	out := make([]string, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, strings.ToLower(a.Address))
	}
	return strings.Join(out, ", "), nil
}

// RunResult counts what one tick did. A single site's failure is logged and
// counted; it never stops the other sites.
type RunResult struct {
	Sent, Skipped, Failed int
}

// RunOnce sends every report due at now. Repeated ticks for the same site
// and period are no-ops: the marker is written only after a successful send.
func (s *Store) RunOnce(ctx context.Context, now time.Time) (RunResult, error) {
	var out RunResult
	if s.sender == nil || s.cfg.Host == "" || s.cfg.From == "" {
		return out, nil
	}
	due := duePeriods(now.In(s.cfg.Location))
	if len(due) == 0 {
		return out, nil
	}
	configs, err := s.configs(ctx)
	if err != nil {
		return out, err
	}
	for _, c := range configs {
		for _, p := range due {
			if !wants(c.Schedule, p.Frequency) {
				continue
			}
			already, err := s.alreadySent(ctx, c.SiteID, p.Key)
			if err != nil {
				out.Failed++
				s.log().Error("mail.check_failed", "site", c.SiteID, "error", err.Error())
				continue
			}
			if already {
				out.Skipped++
				continue
			}
			n, err := s.numbers(ctx, c.SiteID, p)
			if err != nil {
				out.Failed++
				s.log().Error("mail.figures_failed", "site", c.SiteID, "period", p.Key, "error", err.Error())
				continue
			}
			if n.Visitors == 0 && n.Pageviews == 0 {
				out.Skipped++
				continue
			}
			to := strings.Split(c.Recipients, ", ")
			msg := Render(c.Site, p, n, s.cfg.From)
			if err := s.sender.Send(ctx, to, msg.Subject, msg.HTML, msg.Text); err != nil {
				out.Failed++
				s.log().Error("mail.send_failed", "site", c.SiteID, "period", p.Key, "error", err.Error())
				continue
			}
			if err := s.markSent(ctx, c.SiteID, p.Key, ids.Format(now)); err != nil {
				out.Failed++
				s.log().Error("mail.marker_failed", "site", c.SiteID, "period", p.Key, "error", err.Error())
				continue
			}
			out.Sent++
			s.log().Info("mail.sent", "site", c.SiteID, "period", p.Key, "recipients", len(to))
		}
	}
	return out, nil
}

// duePeriods returns the windows that end at local midnight on the given day.
func duePeriods(local time.Time) []Period {
	day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, local.Location())
	var out []Period
	if local.Weekday() == time.Monday {
		from := day.AddDate(0, 0, -7)
		out = append(out, Period{
			Key: "weekly:" + from.Format("2006-01-02"), Frequency: ScheduleWeekly, Label: "Weekly report",
			Timezone: day.Location().String(), From: from, To: day,
		})
	}
	if local.Day() == 1 {
		from := time.Date(day.Year(), day.Month()-1, 1, 0, 0, 0, 0, local.Location())
		out = append(out, Period{
			Key: "monthly:" + from.Format("2006-01-02"), Frequency: ScheduleMonthly, Label: "Monthly report",
			Timezone: day.Location().String(), From: from, To: day,
		})
	}
	return out
}

func wants(schedule, frequency string) bool {
	return schedule == frequency || schedule == ScheduleBoth
}

func (s *Store) configs(ctx context.Context) ([]configRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT m.site_id, m.schedule, m.recipients, s.name, s.domain
		FROM mail_reports m JOIN sites s ON s.id = m.site_id
		WHERE m.schedule != '' AND m.recipients != ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []configRow{}
	for rows.Next() {
		var c configRow
		if err := rows.Scan(&c.SiteID, &c.Schedule, &c.Recipients, &c.Site.Name, &c.Site.Domain); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) alreadySent(ctx context.Context, siteID, periodKey string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM mail_report_sent WHERE site_id = ? AND period_key = ?`, siteID, periodKey).Scan(&n)
	return n > 0, err
}

func (s *Store) markSent(ctx context.Context, siteID, periodKey, sentAt string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO mail_report_sent (site_id, period_key, sent_at) VALUES (?,?,?)
		ON CONFLICT(site_id, period_key) DO NOTHING`, siteID, periodKey, sentAt)
	return err
}

// Numbers are the figures embedded in the report body.
type Numbers struct {
	Visitors, Pageviews, Visits, Bounces, Duration int
	TopPages, TopSources                           []Row
}

// Row is one ranked page or source.
type Row struct {
	Key       string
	Pageviews int
	Visitors  int
}

// numbers reads the finished rollups for a window. Rollups are stored per UTC
// day, so a non-UTC report zone shifts the edge days by at most a few hours;
// the window itself always starts and ends at local midnight.
func (s *Store) numbers(ctx context.Context, siteID string, p Period) (Numbers, error) {
	var n Numbers
	from, to := p.From.Format("2006-01-02"), p.To.Add(-time.Second).Format("2006-01-02")
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(pageviews),0), COALESCE(SUM(visitors),0)
		FROM daily_stats WHERE site_id = ? AND dim = 'total' AND day >= ? AND day <= ?`, siteID, from, to).Scan(&n.Pageviews, &n.Visitors); err != nil {
		return n, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(visits),0), COALESCE(SUM(bounces),0), COALESCE(SUM(duration),0)
		FROM visit_stats WHERE site_id = ? AND day >= ? AND day <= ?`, siteID, from, to).Scan(&n.Visits, &n.Bounces, &n.Duration); err != nil {
		return n, err
	}
	var err error
	if n.TopPages, err = s.top(ctx, siteID, "page", from, to); err != nil {
		return n, err
	}
	n.TopSources, err = s.top(ctx, siteID, "ref", from, to)
	return n, err
}

func (s *Store) top(ctx context.Context, siteID, dim, from, to string) ([]Row, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, SUM(pageviews), SUM(visitors) FROM daily_stats
		WHERE site_id = ? AND dim = ? AND day >= ? AND day <= ?
		GROUP BY key ORDER BY SUM(pageviews) DESC, key ASC LIMIT 5`, siteID, dim, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Row{}
	for rows.Next() {
		var r Row
		if err := rows.Scan(&r.Key, &r.Pageviews, &r.Visitors); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Message is a rendered email, kept separate from delivery so tests can
// assert its subject and both body parts.
type Message struct {
	Subject string
	HTML    string
	Text    string
}

type renderData struct {
	SiteName, Domain, Label, From, To, Timezone string
	Visitors, Pageviews, Visits                 int
	BounceRate, AvgDuration                     string
	TopPages, TopSources                        []Row
	FromAddress                                 string
}

const htmlBody = `<!doctype html>
<html><body style="margin:0;padding:24px;background:#ffffff;color:#1c1c1e;font-family:-apple-system,BlinkMacSystemFont,Segoe UI,Roboto,sans-serif">
<h1 style="font-size:20px;margin:0 0 4px">Umago {{.Label}} — {{.SiteName}}</h1>
<p style="color:#6e6e73;margin:0 0 20px">{{.Domain}} · {{.From}} to {{.To}} · {{.Timezone}}</p>
<table cellpadding="6" cellspacing="0" style="border-collapse:collapse;margin-bottom:24px">
<tr><td>Visitors</td><td style="font-weight:600">{{.Visitors}}</td></tr>
<tr><td>Page views</td><td style="font-weight:600">{{.Pageviews}}</td></tr>
<tr><td>Visits</td><td style="font-weight:600">{{.Visits}}</td></tr>
<tr><td>Bounce rate</td><td style="font-weight:600">{{.BounceRate}}</td></tr>
<tr><td>Average visit duration</td><td style="font-weight:600">{{.AvgDuration}}</td></tr>
</table>
<h2 style="font-size:15px">Top pages</h2>
<ol style="padding-left:20px">
{{range .TopPages}}<li>{{.Key}} — {{.Pageviews}} views, {{.Visitors}} visitors</li>
{{end}}</ol>
<h2 style="font-size:15px">Top sources</h2>
<ol style="padding-left:20px">
{{range .TopSources}}<li>{{.Key}} — {{.Pageviews}} views, {{.Visitors}} visitors</li>
{{end}}</ol>
<p style="color:#6e6e73;font-size:12px;margin-top:24px">Sent by Umago from {{.FromAddress}}.</p>
</body></html>
`

const textBody = `Umago {{.Label}} — {{.SiteName}} ({{.Domain}})
{{.From}} to {{.To}} · {{.Timezone}}

Visitors: {{.Visitors}}
Page views: {{.Pageviews}}
Visits: {{.Visits}}
Bounce rate: {{.BounceRate}}
Average visit duration: {{.AvgDuration}}

Top pages
{{range $i, $r := .TopPages}}{{add1 $i}}. {{$r.Key}} — {{$r.Pageviews}} views, {{$r.Visitors}} visitors
{{end}}
Top sources
{{range $i, $r := .TopSources}}{{add1 $i}}. {{$r.Key}} — {{$r.Pageviews}} views, {{$r.Visitors}} visitors
{{end}}
Sent by Umago from {{.FromAddress}}.
`

var (
	htmlTpl = htmltemplate.Must(htmltemplate.New("report").Parse(htmlBody))
	textTpl = texttemplate.Must(texttemplate.New("report").Funcs(texttemplate.FuncMap{"add1": func(i int) int { return i + 1 }}).Parse(textBody))
)

// Render builds the subject, HTML body and plain-text alternative for one
// site and window.
func Render(site Site, p Period, n Numbers, fromAddress string) Message {
	bounce, avg := "0%", "0s"
	if n.Visits > 0 {
		bounce = fmt.Sprintf("%.1f%%", float64(n.Bounces)/float64(n.Visits)*100)
		avg = fmt.Sprintf("%.0fs", float64(n.Duration)/float64(n.Visits))
	}
	d := renderData{
		SiteName: site.Name, Domain: site.Domain, Label: p.Label,
		From: p.From.Format("2006-01-02"), To: p.To.AddDate(0, 0, -1).Format("2006-01-02"),
		Timezone: p.Timezone, Visitors: n.Visitors, Pageviews: n.Pageviews, Visits: n.Visits,
		BounceRate: bounce, AvgDuration: avg, TopPages: n.TopPages, TopSources: n.TopSources,
		FromAddress: fromAddress,
	}
	var text strings.Builder
	_ = textTpl.Execute(&text, d)
	var html strings.Builder
	_ = htmlTpl.Execute(&html, d)
	return Message{
		Subject: sanitizeHeader(fmt.Sprintf("Umago %s report for %s: %s to %s", strings.ToLower(p.Frequency), site.Name, d.From, d.To)),
		HTML:    html.String(),
		Text:    text.String(),
	}
}

// sanitizeHeader keeps site names from injecting extra headers into a message.
func sanitizeHeader(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' {
			return ' '
		}
		return r
	}, s)
}

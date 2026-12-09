package mail

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
)

type sentMessage struct {
	to                  []string
	subject, html, text string
}

type fakeSender struct {
	messages []sentMessage
	err      error
}

func (f *fakeSender) Send(_ context.Context, to []string, subject, html, text string) error {
	if f.err != nil {
		return f.err
	}
	f.messages = append(f.messages, sentMessage{
		to: append([]string(nil), to...), subject: subject, html: html, text: text,
	})
	return nil
}

func newTestStore(t *testing.T, loc *time.Location, sender Sender) *Store {
	t.Helper()
	db, err := database.OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return New(db, Config{
		Host: "smtp.example.com", Port: 2525, From: "umago@example.com", TLSMode: "none",
		Location: loc, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, sender)
}

func mustExec(t *testing.T, s *Store, query string, args ...any) {
	t.Helper()
	if _, err := s.db.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func seedSite(t *testing.T, s *Store, id, name, domain, schedule, recipients string) {
	t.Helper()
	const at = "2026-01-01T00:00:00Z"
	mustExec(t, s, `INSERT INTO sites (id, name, domain, created_at, updated_at) VALUES (?,?,?,?,?)`, id, name, domain, at, at)
	mustExec(t, s, `INSERT INTO mail_reports (site_id, schedule, recipients, updated_at) VALUES (?,?,?,?)`, id, schedule, recipients, at)
}

func seedDay(t *testing.T, s *Store, id, day string, views, visitors int) {
	t.Helper()
	mustExec(t, s, `INSERT INTO daily_stats (site_id, day, dim, key, pageviews, visitors) VALUES (?,?,'total','',?,?)`, id, day, views, visitors)
}

func strptr(s string) *string { return &s }

func TestDuePeriods(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}

	// 23:30 UTC on Sunday is already Monday morning in Berlin.
	sunday := time.Date(2026, 12, 13, 23, 30, 0, 0, time.UTC)
	if got := duePeriods(sunday); len(got) != 0 {
		t.Fatalf("UTC Sunday: got %d periods, want 0", len(got))
	}
	got := duePeriods(sunday.In(berlin))
	if len(got) != 1 || got[0].Frequency != ScheduleWeekly {
		t.Fatalf("Berlin Monday: got %+v, want one weekly period", got)
	}
	if want := "2026-12-07"; got[0].Key != "weekly:"+want || got[0].From.Format("2006-01-02") != want || got[0].To.Format("2006-01-02") != "2026-12-14" {
		t.Fatalf("weekly window: %+v", got[0])
	}

	// A Monday that is also the 1st is both a weekly and a monthly boundary.
	both := time.Date(2026, 6, 1, 0, 30, 0, 0, berlin)
	periods := duePeriods(both)
	if len(periods) != 2 || periods[0].Frequency != ScheduleWeekly || periods[1].Frequency != ScheduleMonthly {
		t.Fatalf("Monday the 1st: got %+v, want weekly and monthly", periods)
	}
	if periods[1].Key != "monthly:2026-05-01" || periods[1].From.Format("2006-01-02") != "2026-05-01" || periods[1].To.Format("2006-01-02") != "2026-06-01" {
		t.Fatalf("monthly window: %+v", periods[1])
	}
}

func TestRunOnceWeeklyIdempotent(t *testing.T) {
	ctx := context.Background()
	fake := &fakeSender{}
	s := newTestStore(t, time.UTC, fake)
	seedSite(t, s, "site_1", "Example", "example.com", ScheduleWeekly, "a@example.com")

	for _, day := range []string{"2026-12-07", "2026-12-08", "2026-12-13"} {
		seedDay(t, s, "site_1", day, 4, 3)
	}
	mustExec(t, s, `INSERT INTO visit_stats (site_id, day, visits, bounces, duration) VALUES ('site_1','2026-12-08',3,1,120)`)
	mustExec(t, s, `INSERT INTO daily_stats (site_id, day, dim, key, pageviews, visitors) VALUES ('site_1','2026-12-08','page','/blog',6,4)`)
	mustExec(t, s, `INSERT INTO daily_stats (site_id, day, dim, key, pageviews, visitors) VALUES ('site_1','2026-12-08','ref','google.com',5,4)`)

	monday := time.Date(2026, 12, 14, 9, 30, 0, 0, time.UTC)
	res, err := s.RunOnce(ctx, monday)
	if err != nil {
		t.Fatal(err)
	}
	if res.Sent != 1 || res.Failed != 0 || len(fake.messages) != 1 {
		t.Fatalf("first tick: %+v, %d messages", res, len(fake.messages))
	}
	if len(fake.messages[0].to) != 1 || fake.messages[0].to[0] != "a@example.com" {
		t.Fatalf("recipients: %v", fake.messages[0].to)
	}

	// Repeated ticks in the same period must not resend.
	res, err = s.RunOnce(ctx, monday.Add(5*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if res.Sent != 0 || res.Skipped != 1 || len(fake.messages) != 1 {
		t.Fatalf("second tick: %+v, %d messages", res, len(fake.messages))
	}

	// The next period has no data, so it is skipped rather than sent empty.
	res, err = s.RunOnce(ctx, monday.AddDate(0, 0, 7))
	if err != nil {
		t.Fatal(err)
	}
	if res.Sent != 0 || res.Skipped != 1 || len(fake.messages) != 1 {
		t.Fatalf("empty period: %+v, %d messages", res, len(fake.messages))
	}
}

func TestRunOnceMonthlyAndBoth(t *testing.T) {
	ctx := context.Background()
	fake := &fakeSender{}
	s := newTestStore(t, time.UTC, fake)
	seedSite(t, s, "site_1", "Example", "example.com", ScheduleBoth, "a@example.com")
	// Data in both the previous week (25–31 May) and the previous month.
	for _, day := range []string{"2026-05-01", "2026-05-25", "2026-05-31"} {
		seedDay(t, s, "site_1", day, 2, 1)
	}

	// 1 June 2026 is a Monday, so both schedules are due on one tick.
	res, err := s.RunOnce(ctx, time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if res.Sent != 2 || len(fake.messages) != 2 {
		t.Fatalf("both: %+v, %d messages", res, len(fake.messages))
	}
	if !strings.Contains(fake.messages[0].subject, "weekly") || !strings.Contains(fake.messages[1].subject, "monthly") {
		t.Fatalf("subjects: %q, %q", fake.messages[0].subject, fake.messages[1].subject)
	}
	res, err = s.RunOnce(ctx, time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC))
	if err != nil || res.Sent != 0 || res.Skipped != 2 {
		t.Fatalf("both repeated: %+v, %v", res, err)
	}

	v, err := s.View(ctx, "site_1")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.LastSent) != 2 || v.LastSent["weekly:2026-05-25"] == "" || v.LastSent["monthly:2026-05-01"] == "" {
		t.Fatalf("last sent markers: %+v", v.LastSent)
	}
}

func TestRenderedBody(t *testing.T) {
	ctx := context.Background()
	fake := &fakeSender{}
	s := newTestStore(t, time.UTC, fake)
	seedSite(t, s, "site_1", "Example", "example.com", ScheduleWeekly, "a@example.com")
	seedDay(t, s, "site_1", "2026-12-07", 10, 7)
	mustExec(t, s, `INSERT INTO visit_stats (site_id, day, visits, bounces, duration) VALUES ('site_1','2026-12-07',3,1,120)`)
	mustExec(t, s, `INSERT INTO daily_stats (site_id, day, dim, key, pageviews, visitors) VALUES ('site_1','2026-12-07','page','/blog',6,4)`)
	mustExec(t, s, `INSERT INTO daily_stats (site_id, day, dim, key, pageviews, visitors) VALUES ('site_1','2026-12-07','ref','google.com',5,4)`)

	if _, err := s.RunOnce(ctx, time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if len(fake.messages) != 1 {
		t.Fatalf("got %d messages", len(fake.messages))
	}
	m := fake.messages[0]
	if !strings.Contains(m.subject, "Umago weekly report for Example") || !strings.Contains(m.subject, "2026-12-07") {
		t.Fatalf("subject: %q", m.subject)
	}
	for _, want := range []string{"Visitors: 7", "Page views: 10", "Visits: 3", "Bounce rate: 33.3%", "Average visit duration: 40s", "Top pages", "/blog", "Top sources", "google.com", "2026-12-07 to 2026-12-13", "UTC", "umago@example.com"} {
		if !strings.Contains(m.text, want) {
			t.Fatalf("plain text missing %q:\n%s", want, m.text)
		}
	}
	for _, want := range []string{"<h1", "Weekly report", "Example", "Visitors", ">7<", ">/blog", "google.com", "<!doctype html>"} {
		if !strings.Contains(m.html, want) {
			t.Fatalf("HTML missing %q:\n%s", want, m.html)
		}
	}

	msg := mimeMessage("umago@example.com", []string{"a@example.com"}, m.subject, m.html, m.text)
	for _, want := range []string{"Content-Type: multipart/alternative", "text/plain; charset=UTF-8", "text/html; charset=UTF-8", "Visitors: 7", "<!doctype html>"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("MIME message missing %q", want)
		}
	}
}

func TestRunOnceRetriesFailedSend(t *testing.T) {
	ctx := context.Background()
	fake := &fakeSender{err: errors.New("smtp down")}
	s := newTestStore(t, time.UTC, fake)
	seedSite(t, s, "site_1", "Example", "example.com", ScheduleWeekly, "a@example.com")
	seedDay(t, s, "site_1", "2026-12-07", 4, 2)
	monday := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

	res, err := s.RunOnce(ctx, monday)
	if err != nil || res.Failed != 1 || res.Sent != 0 {
		t.Fatalf("failed send: %+v, %v", res, err)
	}
	fake.err = nil
	res, err = s.RunOnce(ctx, monday)
	if err != nil || res.Sent != 1 || len(fake.messages) != 1 {
		t.Fatalf("retry: %+v, %d messages, %v", res, len(fake.messages), err)
	}
}

func TestRunOnceSkipsInactiveSites(t *testing.T) {
	ctx := context.Background()
	fake := &fakeSender{}
	s := newTestStore(t, time.UTC, fake)
	seedSite(t, s, "off", "Off", "off.example.com", ScheduleOff, "a@example.com")
	seedSite(t, s, "empty", "Empty", "empty.example.com", ScheduleWeekly, "")
	seedSite(t, s, "nodata", "No data", "empty2.example.com", ScheduleWeekly, "b@example.com")
	seedDay(t, s, "off", "2026-12-07", 5, 3)
	seedDay(t, s, "empty", "2026-12-07", 5, 3)

	res, err := s.RunOnce(ctx, time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC))
	if err != nil || res.Sent != 0 || res.Skipped != 1 || len(fake.messages) != 0 {
		t.Fatalf("inactive sites: %+v, %d messages, %v", res, len(fake.messages), err)
	}

	// Without SMTP configured no delivery is attempted at all.
	senderless := newTestStore(t, time.UTC, nil)
	res, err = senderless.RunOnce(ctx, time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC))
	if err != nil || res != (RunResult{}) {
		t.Fatalf("no sender: %+v, %v", res, err)
	}
}

func TestApplyAndView(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, time.UTC, &fakeSender{})
	seedSite(t, s, "site_1", "Example", "example.com", ScheduleOff, "")

	if _, err := s.Apply(ctx, "site_1", Patch{Schedule: strptr("quarterly")}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad schedule: %v", err)
	}
	if _, err := s.Apply(ctx, "site_1", Patch{Recipients: strptr("not-an-email")}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad recipients: %v", err)
	}
	v, err := s.Apply(ctx, "site_1", Patch{
		Schedule: strptr("Monthly"), Recipients: strptr("A@Example.com, Name <b@example.com>"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if v.Schedule != ScheduleMonthly || v.Recipients != "a@example.com, b@example.com" || !v.SMTPConfigured {
		t.Fatalf("saved view: %+v", v)
	}
	v, err = s.View(ctx, "site_1")
	if err != nil || v.Schedule != ScheduleMonthly || v.Recipients != "a@example.com, b@example.com" {
		t.Fatalf("reloaded view: %+v, %v", v, err)
	}
	if v.Timezone != "UTC" || v.LastSent == nil {
		t.Fatalf("view extras: %+v", v)
	}
}

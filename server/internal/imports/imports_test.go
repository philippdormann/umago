package imports

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/settings"
	"github.com/philippdormann/umago/server/internal/sites"
)

// Fixtures are generated here, not copied from any tool's repository. They
// only need to resemble the shape of the exported rows.
func fixture(format Format) []byte {
	switch format {
	case FormatUmami:
		return []byte(`[
			{"website_id":"w1","session_id":"s1","created_at":1756874400000,"event_type":1,"url":"/pricing?utm_source=news","hostname":"example.com","title":"Pricing","referrer":"https://www.google.com/","browser":"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/126.0.0.0 Safari/537.36","os":"macOS","device":"desktop","country":"GB","language":"en-GB","distinct_id":"u1"},
			{"website_id":"w1","session_id":"s1","created_at":1756874401000,"event_type":2,"event_name":"signup","url":"/pricing","hostname":"example.com","referrer":"","browser":"Mozilla/5.0 Chrome/126.0.0.0","country":"GB","data":{"plan":"pro","seats":3}},
			{"website_id":"w1","session_id":"s2","created_at":1756878000000,"event_type":1,"url":"https://evil.example.org/","hostname":"evil.example.org","title":"Other site","referrer":""}
		]`)
	case FormatPlausible:
		return []byte("date,hostname,path,referrer_source,country_code,browser,operating_system,device,pageviews,visitors,utm_source,utm_medium\n" +
			"2026-09-03,example.com,/blog,google.com,US,Chrome,macOS,Desktop,3,2,newsletter,email\n" +
			"2026-09-04,example.com,/pricing,,DE,Safari,iOS,Mobile,1,1,,\n")
	case FormatSimpleAnalytics:
		return []byte("date,path,hostname,views,visitors,country,browser,os,referrer,source,medium,campaign\n" +
			"2026-09-03,/docs,example.com,2,1,FR,Firefox,Linux,github.com,github,referral,launch\n")
	case FormatGoatCounter:
		return []byte("date,path,title,referrer,browser,os,country,views\n" +
			"2026-09-03,/about,About us,https://twitter.com/,Chrome,Windows,GB,2\n")
	}
	return nil
}

func newTestService(t *testing.T) (*Service, sites.Site, *database.DB) {
	t.Helper()
	db, err := database.OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	st := settings.New(db)
	svc := New(db, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.RollupDays = 30
	site := sites.Site{ID: "site_1", Name: "Example", Domain: "example.com"}
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := db.Exec(`INSERT INTO sites (id, name, domain, created_at, updated_at) VALUES (?,?,?,?,?)`, site.ID, site.Name, site.Domain, now, now); err != nil {
		t.Fatal(err)
	}
	return svc, site, db
}

func waitJob(t *testing.T, svc *Service, id string) Job {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		job, err := svc.Job(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if job.Status == StatusComplete || job.Status == StatusFailed {
			return job
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("job %s did not finish", id)
	return Job{}
}

func TestImportFormatsPreviewRunAndReplay(t *testing.T) {
	cases := []struct {
		format  Format
		rows    int
		want    int
		pv      int
		skipped int
	}{
		{FormatUmami, 3, 2, 1, 1}, // one row is another domain, one is a custom event
		{FormatPlausible, 2, 4, 4, 0},
		{FormatSimpleAnalytics, 1, 2, 2, 0},
		{FormatGoatCounter, 1, 2, 2, 0},
	}
	for _, tc := range cases {
		t.Run(string(tc.format), func(t *testing.T) {
			svc, site, db := newTestService(t)
			ctx := context.Background()
			body := fixture(tc.format)
			name := string(tc.format) + ".csv"

			p, err := svc.Preview(ctx, site, tc.format, name, bytes.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			if p.Rows != tc.rows || p.Events != tc.want || p.Skipped != tc.skipped {
				t.Fatalf("preview: %+v", p)
			}
			if p.Duplicate || len(p.Sample) == 0 || p.Sample[0].Path == "" || p.Fingerprint == "" {
				t.Fatalf("preview sample/fingerprint: %+v", p)
			}
			// A dry run must not write anything.
			var raw int
			_ = db.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&raw)
			if raw != 0 {
				t.Fatalf("preview wrote %d events", raw)
			}

			job, err := svc.Start(ctx, site, tc.format, name, bytes.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			done := waitJob(t, svc, job.ID)
			if done.Status != StatusComplete || done.EventsInserted != tc.want || done.EventsDuplicate != 0 || done.RowsProcessed != tc.want {
				t.Fatalf("job: %+v", done)
			}
			_ = db.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&raw)
			if raw != tc.want {
				t.Fatalf("events: want %d, got %d", tc.want, raw)
			}
			var keys int
			_ = db.QueryRow(`SELECT COUNT(*) FROM events WHERE import_key != ''`).Scan(&keys)
			if keys != tc.want {
				t.Fatalf("import keys: want %d, got %d", tc.want, keys)
			}
			var total int
			_ = db.QueryRow(`SELECT COALESCE(SUM(pageviews), 0) FROM daily_stats WHERE dim = 'total'`).Scan(&total)
			if total != tc.pv {
				t.Fatalf("rolled-up pageviews: want %d, got %d", tc.pv, total)
			}

			// Replaying the same bytes is a no-op, even via a fresh job.
			again, err := svc.Start(ctx, site, tc.format, "renamed-"+name, bytes.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			if again.ID != job.ID {
				t.Fatalf("replay created a second job: %s vs %s", again.ID, job.ID)
			}
			_ = db.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&raw)
			if raw != tc.want {
				t.Fatalf("replay duplicated events: %d", raw)
			}
			p2, err := svc.Preview(ctx, site, tc.format, name, bytes.NewReader(body))
			if err != nil || !p2.Duplicate {
				t.Fatalf("replay preview should flag duplicate: %+v %v", p2, err)
			}

			// A different file is a new job, but identical rows still dedupe.
			changed := append([]byte{}, body...)
			switch tc.format {
			case FormatUmami:
				changed = bytes.Replace(changed, []byte(`"title":"Pricing"`), []byte(`"title":"Pricing v2"`), 1)
			case FormatPlausible, FormatGoatCounter:
				changed = bytes.Replace(changed, []byte("Chrome"), []byte("Firefox"), 1)
			case FormatSimpleAnalytics:
				changed = bytes.Replace(changed, []byte("Firefox"), []byte("Chrome"), 1)
			}
			next, err := svc.Start(ctx, site, tc.format, name, bytes.NewReader(changed))
			if err != nil {
				t.Fatal(err)
			}
			nextDone := waitJob(t, svc, next.ID)
			if nextDone.Status != StatusComplete {
				t.Fatalf("second job failed: %+v", nextDone)
			}
			_ = db.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&raw)
			if raw != tc.want {
				t.Fatalf("changed file changed the event count: %d", raw)
			}
		})
	}
}

func TestDomainValidationAndSkippedRows(t *testing.T) {
	svc, site, db := newTestService(t)
	body := []byte(`[{"created_at":1756874400000,"event_type":1,"url":"https://evil.example.org/","hostname":"evil.example.org"},{"created_at":1756874401000,"event_type":1,"url":"https://www.example.com/ok"}]`)
	p, err := svc.Preview(context.Background(), site, FormatUmami, "u.json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if p.Rows != 2 || p.Events != 1 || p.Skipped != 1 {
		t.Fatalf("preview: %+v", p)
	}
	job, err := svc.Start(context.Background(), site, FormatUmami, "u.json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	done := waitJob(t, svc, job.ID)
	if done.RowsSkipped != 1 || done.EventsInserted != 1 {
		t.Fatalf("job: %+v", done)
	}
	var host string
	_ = db.QueryRow(`SELECT hostname FROM events`).Scan(&host)
	if host != "example.com" {
		t.Fatalf("stored host: %q", host)
	}
}

func TestZipMembersAndProps(t *testing.T) {
	svc, site, db := newTestService(t)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("export/events.json")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write(fixture(FormatUmami))
	w, err = zw.Create("export/extra.csv")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write(fixture(FormatGoatCounter))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	job, err := svc.Start(context.Background(), site, FormatUmami, "archive.zip", bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	done := waitJob(t, svc, job.ID)
	if done.Status != StatusComplete || done.EventsInserted != 4 {
		t.Fatalf("zip job: %+v", done)
	}
	var props int
	_ = db.QueryRow(`SELECT COUNT(*) FROM event_data WHERE key = 'plan'`).Scan(&props)
	if props != 1 {
		t.Fatalf("custom properties not stored: %d", props)
	}
}

// repeatReader streams n identical lines without building them in memory.
type repeatReader struct {
	line string
	left int
}

func (r *repeatReader) Read(p []byte) (int, error) {
	if r.left <= 0 {
		return 0, io.EOF
	}
	n := copy(p, r.line)
	r.left--
	return n, nil
}

func TestRowCapIsBounded(t *testing.T) {
	svc, site, _ := newTestService(t)
	body := &repeatReader{line: "date,path,hostname,views\n2026-09-03,/bounded,example.com,1\n", left: MaxRows + 5}
	p, err := svc.Preview(context.Background(), site, FormatPlausible, "huge.csv", body)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Truncated || p.Rows != MaxRows {
		t.Fatalf("row cap: rows=%d truncated=%v", p.Rows, p.Truncated)
	}
}

func TestInvalidInput(t *testing.T) {
	svc, site, _ := newTestService(t)
	if _, err := svc.Preview(context.Background(), site, Format("nope"), "x.json", strings.NewReader("[]")); err == nil {
		t.Fatal("unknown format accepted")
	}
	if _, err := svc.Preview(context.Background(), site, FormatUmami, "x.json", strings.NewReader("")); err == nil {
		t.Fatal("empty upload accepted")
	}
	if _, err := svc.Preview(context.Background(), site, FormatUmami, "x.json", strings.NewReader("not JSON at all")); err == nil {
		t.Fatal("garbage accepted")
	}
	if path, _, err := spool(bytes.NewReader(bytes.Repeat([]byte("x"), 1024))); err != nil {
		t.Fatal(err)
	} else {
		defer os.Remove(path)
	}
}

func TestWrapperAndJSONLines(t *testing.T) {
	svc, site, _ := newTestService(t)
	wrapped := []byte(`{"website_id":"w1","events":[{"created_at":1756874400000,"event_type":1,"url":"/one","hostname":"example.com"},{"created_at":1756874401000,"event_type":1,"url":"/two","hostname":"example.com"}]}`)
	p, err := svc.Preview(context.Background(), site, FormatUmami, "wrapped.json", bytes.NewReader(wrapped))
	if err != nil || p.Events != 2 {
		t.Fatalf("wrapper: %+v %v", p, err)
	}
	lines := []byte(fmt.Sprintf("%s\n%s\n",
		`{"created_at":1756874400000,"event_type":1,"url":"/one","hostname":"example.com"}`,
		`{"created_at":1756874401000,"event_type":1,"url":"/two","hostname":"example.com"}`))
	p, err = svc.Preview(context.Background(), site, FormatUmami, "lines.ndjson", bytes.NewReader(lines))
	if err != nil || p.Events != 2 {
		t.Fatalf("json lines: %+v %v", p, err)
	}
}

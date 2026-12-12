// Package imports maps exports from other analytics tools into Umago's raw
// events and rollups. Uploads are spooled to disk and parsed in bounded
// batches; one job runs per upload and reports its progress in the database.
package imports

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/events"
	"github.com/philippdormann/umago/server/internal/ids"
	"github.com/philippdormann/umago/server/internal/rollup"
	"github.com/philippdormann/umago/server/internal/settings"
	"github.com/philippdormann/umago/server/internal/sites"
)

// ErrInvalid is returned for an unsupported format or a bad upload.
var ErrInvalid = errors.New("invalid import")

// ErrTooLarge means the upload exceeded MaxUploadBytes.
var ErrTooLarge = fmt.Errorf("upload exceeds %d MB", MaxUploadBytes>>20)

// batchSize is one transaction and one progress write.
const batchSize = 200

// PreviewRow is a sample of what an import would write.
type PreviewRow struct {
	At      string `json:"at"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Path    string `json:"path"`
	Host    string `json:"host"`
	Title   string `json:"title"`
	Country string `json:"country"`
	Visitor string `json:"visitor"`
}

// Preview is the dry-run result: counts and a small sample, no writes.
type Preview struct {
	SiteID      string       `json:"site_id"`
	Format      string       `json:"format"`
	FormatLabel string       `json:"format_label"`
	Filename    string       `json:"filename"`
	Fingerprint string       `json:"fingerprint"`
	Rows        int          `json:"rows"`
	Events      int          `json:"events"`
	Skipped     int          `json:"skipped"`
	Truncated   bool         `json:"truncated"`
	Duplicate   bool         `json:"duplicate"`
	Sample      []PreviewRow `json:"sample"`
	From        string       `json:"from"`
	To          string       `json:"to"`
}

// Service prepares previews and runs background jobs.
type Service struct {
	DB       *database.DB
	Settings *settings.Store
	Log      *slog.Logger
	// PropsOptions bounds custom properties just like the collect endpoint.
	PropsOptions events.PropsOptions
	// RollupDays caps how many past days a job rebuilds; older days are
	// outside the default rollup retention anyway.
	RollupDays int

	store *jobStore
	once  sync.Once
	// sem bounds concurrently running jobs: each spools and parses its
	// own file and commits batches, so unbounded parallelism multiplies
	// disk, CPU and SQLite write-lock pressure per concurrent writer.
	sem chan struct{}
}

// New returns a service with the default rollup horizon.
func New(db *database.DB, st *settings.Store, log *slog.Logger) *Service {
	return &Service{DB: db, Settings: st, Log: log, RollupDays: 365, store: &jobStore{db: db}, sem: make(chan struct{}, 2)}
}

// recover marks jobs from a previous process as failed. Their spooled files
// no longer exist, so leaving them "running" would mislead the UI forever.
func (s *Service) recover(ctx context.Context) {
	s.once.Do(func() {
		if err := s.store.failStale(ctx); err != nil && s.Log != nil {
			s.Log.Warn("imports.recovery_failed", "error", err.Error())
		}
	})
}

// Jobs lists the most recent jobs.
func (s *Service) Jobs(ctx context.Context, limit int) ([]Job, error) {
	s.recover(ctx)
	return s.store.list(ctx, limit)
}

// Job returns one job's current state.
func (s *Service) Job(ctx context.Context, id string) (Job, error) {
	s.recover(ctx)
	return s.store.get(ctx, id)
}

// fingerprint identifies the same file imported into the same site with the
// same format, independent of its original filename.
func fingerprint(siteID string, format Format, sum []byte) string {
	h := sha256.New()
	_, _ = h.Write([]byte(siteID + "|" + string(format) + "|"))
	_, _ = h.Write(sum)
	return hex.EncodeToString(h.Sum(nil))
}

// spool copies an upload to a temporary file in bounded chunks and hashes
// it while doing so. The caller owns the returned path.
func spool(src io.Reader) (path string, sum []byte, err error) {
	f, err := os.CreateTemp("", "umago-import-*")
	if err != nil {
		return "", nil, err
	}
	path = f.Name()
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(src, MaxUploadBytes+1))
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil || n > MaxUploadBytes {
		_ = os.Remove(path)
		if n > MaxUploadBytes {
			return "", nil, ErrTooLarge
		}
		if copyErr != nil {
			return "", nil, copyErr
		}
		return "", nil, closeErr
	}
	if n == 0 {
		_ = os.Remove(path)
		return "", nil, fmt.Errorf("%w: empty file", ErrInvalid)
	}
	return path, h.Sum(nil), nil
}

// Preview streams the upload without writing any event. It uses the same
// mapping as a real import, so the sample and counts reflect what would land.
func (s *Service) Preview(ctx context.Context, site sites.Site, format Format, filename string, src io.Reader) (Preview, error) {
	s.recover(ctx)
	if _, err := ParseFormat(string(format)); err != nil {
		return Preview{}, err
	}
	path, sum, err := spool(src)
	if err != nil {
		return Preview{}, err
	}
	defer os.Remove(path)

	fp := fingerprint(site.ID, format, sum)
	p := Preview{SiteID: site.ID, Format: string(format), FormatLabel: format.Label(), Filename: filename, Fingerprint: fp, Sample: []PreviewRow{}}
	if old, ok, err := s.store.completed(ctx, site.ID, string(format), fp); err == nil && ok {
		p.Duplicate = true
		p.Fingerprint = old.Fingerprint
	}
	salt, err := s.Settings.Salt(ctx, time.Now())
	if err != nil {
		return Preview{}, err
	}
	rowIndex := 0
	stats, err := walkFile(ctx, path, filename, format, func(r rawRow) error {
		m, ok := mapRow(site, r, salt, s.PropsOptions)
		rowIndex++
		if !ok {
			p.Skipped++
			return nil
		}
		p.Events += r.Count
		if p.Events > MaxRows {
			p.Events = MaxRows
			p.Truncated = true
		}
		if p.From == "" || r.At.Format("2006-01-02") < p.From {
			p.From = r.At.Format("2006-01-02")
		}
		if p.To == "" || r.At.Format("2006-01-02") > p.To {
			p.To = r.At.Format("2006-01-02")
		}
		if len(p.Sample) < MaxPreviewRows {
			e := buildEvent(m, site.ID, format, rowIndex-1, 0, salt)
			p.Sample = append(p.Sample, PreviewRow{
				At: e.At.Format(time.RFC3339), Kind: e.Kind, Name: e.Name, Path: e.Path,
				Host: e.Hostname, Title: e.Title, Country: e.Country, Visitor: e.Visitor,
			})
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStop) {
		return Preview{}, err
	}
	p.Rows = stats.Rows
	if stats.Truncated || errors.Is(err, errStop) {
		p.Truncated = true
	}
	if stats.Rows == 0 {
		return Preview{}, fmt.Errorf("%w: no data rows found", ErrInvalid)
	}
	return p, nil
}

// Start spools the upload, records a job and returns immediately. The work
// continues in a goroutine that is independent of the HTTP request.
func (s *Service) Start(ctx context.Context, site sites.Site, format Format, filename string, src io.Reader) (Job, error) {
	s.recover(ctx)
	if _, err := ParseFormat(string(format)); err != nil {
		return Job{}, err
	}
	path, sum, err := spool(src)
	if err != nil {
		return Job{}, err
	}
	fp := fingerprint(site.ID, format, sum)
	if old, ok, err := s.store.completed(ctx, site.ID, string(format), fp); err == nil && ok {
		_ = os.Remove(path)
		return old, nil
	}
	// Progress counts expanded events, so total them here rather than
	// counting source rows (one aggregated row can mean many events).
	total := 0
	stats, err := walkFile(ctx, path, filename, format, func(r rawRow) error {
		total += r.Count
		return nil
	})
	if err != nil && !errors.Is(err, errStop) {
		_ = os.Remove(path)
		return Job{}, err
	}
	if stats.Rows == 0 {
		_ = os.Remove(path)
		return Job{}, fmt.Errorf("%w: no data rows found", ErrInvalid)
	}
	if total > MaxRows {
		total = MaxRows
	}
	job := Job{ID: ids.New("imp"), SiteID: site.ID, Format: string(format), Filename: filename,
		Fingerprint: fp, RowsTotal: total}
	if err := s.store.create(ctx, &job); err != nil {
		_ = os.Remove(path)
		return Job{}, err
	}
	go s.run(job.ID, path, site, format, filename)
	return job, nil
}

// run parses the spooled file and commits events in bounded transactions.
func (s *Service) run(id, path string, site sites.Site, format Format, filename string) {
	if s.sem != nil {
		s.sem <- struct{}{}
		defer func() { <-s.sem }()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	defer os.Remove(path)

	job, err := s.store.get(ctx, id)
	if err != nil {
		s.logError("imports.job_lost", err)
		return
	}
	job.Status = StatusRunning
	if err := s.store.save(ctx, job); err != nil {
		s.logError("imports.start_failed", err)
		return
	}
	salt, err := s.Settings.Salt(ctx, time.Now())
	if err != nil {
		s.finishFailed(ctx, job, err)
		return
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		s.finishFailed(ctx, job, err)
		return
	}
	days := map[string]bool{}
	inBatch := 0
	rowIndex := 0
	truncated := false
	commit := func() error {
		if inBatch == 0 {
			return nil
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		inBatch = 0
		return s.store.save(ctx, job)
	}
	rebegin := func() error {
		tx, err = s.DB.BeginTx(ctx, nil)
		return err
	}

	_, walkErr := walkFile(ctx, path, filename, format, func(r rawRow) error {
		m, ok := mapRow(site, r, salt, s.PropsOptions)
		rowIndex++
		if !ok {
			job.RowsSkipped++
			return nil
		}
		for i := 0; i < r.Count; i++ {
			if job.RowsProcessed >= MaxRows {
				truncated = true
				return errStop
			}
			e := buildEvent(m, site.ID, format, rowIndex-1, i, salt)
			inserted, err := insertEvent(ctx, tx, e)
			if err != nil {
				_ = tx.Rollback()
				return err
			}
			job.RowsProcessed++
			if inserted {
				job.EventsInserted++
				days[e.At.Format("2006-01-02")] = true
			} else {
				job.EventsDuplicate++
			}
			inBatch++
			if inBatch >= batchSize {
				if err := commit(); err != nil {
					return err
				}
				if err := rebegin(); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if walkErr != nil && !errors.Is(walkErr, errStop) {
		_ = tx.Rollback()
		s.finishFailed(ctx, job, walkErr)
		return
	}
	if err := commit(); err != nil {
		_ = tx.Rollback()
		s.finishFailed(ctx, job, err)
		return
	}
	if truncated {
		job.RowsTotal = MaxRows
	}
	job.Status = StatusComplete
	job.FinishedAt = ids.Now()
	if err := s.store.save(ctx, job); err != nil {
		s.logError("imports.finish_failed", err)
	}
	s.rollup(ctx, site.ID, days)
}

// insertEvent writes one mapped event. The unique (site_id, import_key)
// index makes a replay a no-op; a conflict is reported as a duplicate.
func insertEvent(ctx context.Context, tx *database.Tx, e events.Event) (bool, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `INSERT INTO events
		(site_id, ts, kind, name, path, ref_host, country, device, browser, os, region,
		 utm_source, utm_medium, utm_campaign, utm_content, utm_term,
		 gclid, fbclid, msclkid, ttclid, li_fat_id, twclid, channel, language, title, hostname, tag,
		 visitor, visit_id, distinct_id, import_key)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT DO NOTHING RETURNING id`,
		e.SiteID, ids.Format(e.At), e.Kind, e.Name, e.Path, e.RefHost, e.Country, e.Device, e.Browser, e.OS, e.Region,
		e.UTMSrc, e.UTMMed, e.UTMCamp, e.UTMCont, e.UTMTerm, e.Gclid, e.Fbclid, e.Msclkid, e.Ttclid, e.LiFatID, e.Twclid,
		e.Channel, e.Language, e.Title, e.Hostname, e.Tag, e.Visitor, e.VisitID, e.DistinctID, e.ImportKey).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, p := range events.FlattenProps(e.Props) {
		if _, err := tx.ExecContext(ctx, `INSERT INTO event_data (id, site_id, event_id, key, sval, nval) VALUES (?,?,?,?,?,?)`,
			ids.New("ed"), e.SiteID, id, p.Key, p.SVal, p.NVal); err != nil {
			return false, err
		}
	}
	return true, nil
}

// rollup rebuilds the days touched by the job. Only the most recent
// RollupDays days are kept; that matches rollup retention and bounds the
// work a single import can trigger.
func (s *Service) rollup(ctx context.Context, siteID string, days map[string]bool) {
	if len(days) == 0 {
		return
	}
	list := make([]string, 0, len(days))
	for d := range days {
		list = append(list, d)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(list)))
	limit := s.RollupDays
	if limit <= 0 {
		limit = 365
	}
	if len(list) > limit {
		list = list[:limit]
	}
	for _, d := range list {
		day, err := time.Parse("2006-01-02", d)
		if err != nil {
			continue
		}
		if err := rollup.Day(ctx, s.DB, siteID, day); err != nil && s.Log != nil {
			s.Log.Warn("imports.rollup_failed", "site", siteID, "day", d, "error", err.Error())
		}
	}
}

func (s *Service) finishFailed(ctx context.Context, job Job, err error) {
	job.Status = StatusFailed
	job.Error = err.Error()
	job.FinishedAt = ids.Now()
	if saveErr := s.store.save(ctx, job); saveErr != nil {
		s.logError("imports.save_failure_failed", saveErr)
	}
	if s.Log != nil {
		s.Log.Error("imports.failed", "job", job.ID, "error", err.Error())
	}
}

func (s *Service) logError(event string, err error) {
	if s.Log != nil {
		s.Log.Error(event, "error", err.Error())
	}
}

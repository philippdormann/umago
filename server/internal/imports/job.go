package imports

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/ids"
)

// Job states. A queued job becomes running when its goroutine starts, then
// complete or failed. Jobs interrupted by a restart are failed on recovery.
const (
	StatusQueued   = "queued"
	StatusRunning  = "running"
	StatusComplete = "complete"
	StatusFailed   = "failed"
)

// ErrNotFound means no job has that id.
var ErrNotFound = errors.New("import job not found")

// Job is the externally visible state of one import.
type Job struct {
	ID              string `json:"id"`
	SiteID          string `json:"site_id"`
	Format          string `json:"format"`
	Filename        string `json:"filename"`
	Fingerprint     string `json:"fingerprint"`
	Status          string `json:"status"`
	RowsTotal       int    `json:"rows_total"`
	RowsProcessed   int    `json:"rows_processed"`
	EventsInserted  int    `json:"events_inserted"`
	EventsDuplicate int    `json:"events_duplicate"`
	RowsSkipped     int    `json:"rows_skipped"`
	Error           string `json:"error"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
	FinishedAt      string `json:"finished_at"`
}

type jobStore struct{ db *database.DB }

const jobCols = `id, site_id, format, filename, fingerprint, status, rows_total, rows_processed, events_inserted, events_duplicate, rows_skipped, error, created_at, updated_at, finished_at`

type scanner interface{ Scan(...any) error }

func scanJob(row scanner) (Job, error) {
	var j Job
	err := row.Scan(&j.ID, &j.SiteID, &j.Format, &j.Filename, &j.Fingerprint, &j.Status,
		&j.RowsTotal, &j.RowsProcessed, &j.EventsInserted, &j.EventsDuplicate, &j.RowsSkipped,
		&j.Error, &j.CreatedAt, &j.UpdatedAt, &j.FinishedAt)
	return j, err
}

func (s *jobStore) create(ctx context.Context, j *Job) error {
	now := ids.Now()
	j.Status, j.CreatedAt, j.UpdatedAt = StatusQueued, now, now
	_, err := s.db.ExecContext(ctx, `INSERT INTO import_jobs (`+jobCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		j.ID, j.SiteID, j.Format, j.Filename, j.Fingerprint, j.Status, j.RowsTotal, j.RowsProcessed,
		j.EventsInserted, j.EventsDuplicate, j.RowsSkipped, j.Error, j.CreatedAt, j.UpdatedAt, j.FinishedAt)
	return err
}

func (s *jobStore) get(ctx context.Context, id string) (Job, error) {
	j, err := scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobCols+` FROM import_jobs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	return j, err
}

func (s *jobStore) list(ctx context.Context, limit int) ([]Job, error) {
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobCols+` FROM import_jobs ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jobs := []Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

// completed looks up a previously finished job for the same site, format and
// file hash. Returning it makes a replay a no-op instead of a new job.
func (s *jobStore) completed(ctx context.Context, siteID, format, fingerprint string) (Job, bool, error) {
	j, err := scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobCols+
		` FROM import_jobs WHERE site_id = ? AND format = ? AND fingerprint = ? AND status = ? ORDER BY created_at DESC LIMIT 1`,
		siteID, format, fingerprint, StatusComplete))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, err
	}
	return j, true, nil
}

// save writes the mutable fields of j.
func (s *jobStore) save(ctx context.Context, j Job) error {
	_, err := s.db.ExecContext(ctx, `UPDATE import_jobs SET status = ?, rows_total = ?, rows_processed = ?,
		events_inserted = ?, events_duplicate = ?, rows_skipped = ?, error = ?, updated_at = ?, finished_at = ? WHERE id = ?`,
		j.Status, j.RowsTotal, j.RowsProcessed, j.EventsInserted, j.EventsDuplicate, j.RowsSkipped,
		j.Error, ids.Now(), j.FinishedAt, j.ID)
	return err
}

// failStale marks work left behind by a dead process as failed: the
// spooled upload is gone, so those jobs can never finish. Jobs are saved
// per commit batch, so a live job keeps updated_at fresh; the 30-minute
// cutoff keeps a peer replica's running job safe in multi-instance runs
// while still clearing jobs a crashed process abandoned.
func (s *jobStore) failStale(ctx context.Context) error {
	cutoff := ids.Format(time.Now().Add(-30 * time.Minute))
	_, err := s.db.ExecContext(ctx, `UPDATE import_jobs SET status = ?, error = ?, updated_at = ?, finished_at = ?
		WHERE status IN (?, ?) AND updated_at < ?`, StatusFailed, "interrupted by a server restart", ids.Now(), ids.Now(), StatusQueued, StatusRunning, cutoff)
	return err
}

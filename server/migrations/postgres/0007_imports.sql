-- Imports carry a per-event dedupe key so replaying an export cannot create
-- a second copy of the same hit. Empty keys are ordinary collected events.
ALTER TABLE events ADD COLUMN import_key TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX events_site_import_key ON events(site_id, import_key) WHERE import_key != '';

-- Background import jobs and their progress. The uploaded file is spooled to
-- a temporary file; only its hash and counters live here.
CREATE TABLE import_jobs (
    id              TEXT PRIMARY KEY,
    site_id         TEXT NOT NULL,
    format          TEXT NOT NULL,
    filename        TEXT NOT NULL DEFAULT '',
    fingerprint     TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'queued',
    rows_total      INTEGER NOT NULL DEFAULT 0,
    rows_processed  INTEGER NOT NULL DEFAULT 0,
    events_inserted INTEGER NOT NULL DEFAULT 0,
    events_duplicate INTEGER NOT NULL DEFAULT 0,
    rows_skipped    INTEGER NOT NULL DEFAULT 0,
    error           TEXT NOT NULL DEFAULT '',
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL,
    finished_at     TEXT NOT NULL DEFAULT ''
);
CREATE INDEX import_jobs_site ON import_jobs(site_id, created_at DESC);
CREATE INDEX import_jobs_fingerprint ON import_jobs(site_id, format, fingerprint);

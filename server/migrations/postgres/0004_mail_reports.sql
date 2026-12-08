-- Per-site scheduled email report settings and the last-sent markers that
-- make delivery idempotent for each site and period.
CREATE TABLE mail_reports (
    site_id    TEXT PRIMARY KEY,
    schedule   TEXT NOT NULL DEFAULT '',  -- off | weekly | monthly | both
    recipients TEXT NOT NULL DEFAULT '',  -- comma-separated addresses
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE mail_report_sent (
    site_id    TEXT NOT NULL,
    period_key TEXT NOT NULL,             -- e.g. weekly:2026-12-07
    sent_at    TEXT NOT NULL,
    PRIMARY KEY (site_id, period_key)
);

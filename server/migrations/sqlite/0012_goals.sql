-- Goals, anomaly dimensions on notification rules, per-site badge switch.

CREATE TABLE goals (
    id         TEXT PRIMARY KEY,
    site_id    TEXT NOT NULL,
    name       TEXT NOT NULL,
    type       TEXT NOT NULL,
    event_name TEXT NOT NULL DEFAULT '',
    path       TEXT NOT NULL DEFAULT '',
    enabled    INTEGER NOT NULL DEFAULT 1,
    position   INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX goals_site ON goals(site_id, position);

ALTER TABLE notification_rules ADD COLUMN dim TEXT NOT NULL DEFAULT '';
ALTER TABLE notification_rules ADD COLUMN dim_key TEXT NOT NULL DEFAULT '';
ALTER TABLE notification_rules ADD COLUMN direction TEXT NOT NULL DEFAULT 'both';

ALTER TABLE sites ADD COLUMN badge_enabled INTEGER NOT NULL DEFAULT 1;

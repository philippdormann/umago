-- Notes pinned to a point in time on a site's traffic chart.
CREATE TABLE annotations (
    id         TEXT PRIMARY KEY,
    site_id    TEXT NOT NULL,
    ts         TEXT NOT NULL,             -- RFC 3339 UTC instant the note points at
    text       TEXT NOT NULL DEFAULT '',
    color      TEXT NOT NULL DEFAULT '',  -- #RRGGBB, '' uses the theme accent
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX annotations_site_ts ON annotations(site_id, ts);

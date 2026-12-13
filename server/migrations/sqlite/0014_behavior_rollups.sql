-- Forever behavior rollups: aggregates built from raw events while they are
-- retained, kept with the other rollups after raw events prune. Unlike
-- daily_stats these keep two dimensions the marginal rollups cannot:
-- event-property values (event x key x value) and per-identified-user daily
-- activity. Both are bounded (top rows per day) and pruned with the rollup
-- retention setting, never with raw-event retention.

CREATE TABLE daily_event_props (
    site_id     TEXT NOT NULL,
    day         TEXT NOT NULL,              -- YYYY-MM-DD (UTC)
    event_name  TEXT NOT NULL,
    prop_key    TEXT NOT NULL,
    prop_value  TEXT NOT NULL,
    events      INTEGER NOT NULL DEFAULT 0, -- events carrying key=value that day
    visitors    INTEGER NOT NULL DEFAULT 0, -- distinct visitor-days carrying it
    users       INTEGER NOT NULL DEFAULT 0, -- distinct identified users carrying it
    PRIMARY KEY (site_id, day, event_name, prop_key, prop_value)
);
CREATE INDEX daily_event_props_lookup ON daily_event_props (site_id, event_name, prop_key, day);

CREATE TABLE daily_users (
    site_id     TEXT NOT NULL,
    day         TEXT NOT NULL,              -- YYYY-MM-DD (UTC)
    distinct_id TEXT NOT NULL,              -- only from explicit identify()
    pageviews   INTEGER NOT NULL DEFAULT 0,
    events      INTEGER NOT NULL DEFAULT 0, -- custom events fired that day
    visits      INTEGER NOT NULL DEFAULT 0, -- distinct visit ids that day
    PRIMARY KEY (site_id, day, distinct_id)
);
CREATE INDEX daily_users_lookup ON daily_users (site_id, distinct_id, day);

-- Per-site opt-out for the behavior rollups above. Default on: the rows are
-- built from data the site already sends, minimised by the same property
-- rules as raw storage.
ALTER TABLE sites ADD COLUMN behavior_rollups_enabled INTEGER NOT NULL DEFAULT 1;

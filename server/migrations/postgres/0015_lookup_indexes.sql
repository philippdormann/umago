-- Lookup indexes for raw-event queries that filter by identified user or
-- by kind+name/path (person profile, goals, event-data). Without these
-- they scan the site's whole retained window via (site_id, ts) alone.
CREATE INDEX events_site_distinct_ts ON events (site_id, distinct_id, ts);
CREATE INDEX events_site_kind_name_ts ON events (site_id, kind, name, ts);
CREATE INDEX events_site_kind_path_ts ON events (site_id, kind, path, ts);

-- event_data rows reference events.id (BIGSERIAL); the INTEGER column
-- would overflow at 2^31 events on Postgres (SQLite integers are 64-bit,
-- which hid this).
ALTER TABLE event_data ALTER COLUMN event_id TYPE BIGINT;

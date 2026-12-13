-- Lookup indexes for raw-event queries that filter by identified user or
-- by kind+name/path (person profile, goals, event-data). Without these
-- they scan the site's whole retained window via (site_id, ts) alone.
CREATE INDEX events_site_distinct_ts ON events (site_id, distinct_id, ts);
CREATE INDEX events_site_kind_name_ts ON events (site_id, kind, name, ts);
CREATE INDEX events_site_kind_path_ts ON events (site_id, kind, path, ts);

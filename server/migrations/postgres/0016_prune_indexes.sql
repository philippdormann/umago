-- Retention prunes delete by ts/day/hour alone, but every rollup PK leads
-- with site_id and events only had (site_id, ts): each hourly prune was a
-- full-table scan holding the single SQLite writer. Leading-column
-- indexes turn the prunes into range deletes.
CREATE INDEX events_ts ON events (ts);
CREATE INDEX visits_last_at ON visits (last_at);
CREATE INDEX hourly_stats_hour ON hourly_stats (hour);
CREATE INDEX daily_stats_day ON daily_stats (day);
CREATE INDEX visit_stats_day ON visit_stats (day);
CREATE INDEX daily_event_props_day ON daily_event_props (day);
CREATE INDEX daily_users_day ON daily_users (day);

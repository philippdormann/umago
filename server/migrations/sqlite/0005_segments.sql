-- Named reusable filters for one site. A personal segment belongs to its
-- owner (user_id); a site-wide one has scope 'site' and is shared.
-- conditions is a JSON array of {dim, op, values} clauses; values are
-- alternatives within a clause, clauses are combined with AND.
CREATE TABLE segments (
    id         TEXT PRIMARY KEY,
    site_id    TEXT NOT NULL,
    name       TEXT NOT NULL,
    scope      TEXT NOT NULL DEFAULT 'user',   -- user | site
    user_id    TEXT NOT NULL DEFAULT '',       -- owner of a personal segment
    conditions TEXT NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX segments_site ON segments(site_id);
CREATE INDEX segments_owner ON segments(site_id, user_id, scope);

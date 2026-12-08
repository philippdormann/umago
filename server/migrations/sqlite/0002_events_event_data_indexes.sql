-- Visit lookups (sessions, entry/exit, journeys, rollup subqueries) filter
-- events by visit id; the composite (site_id, visit_id) index cannot serve
-- lookups that do not constrain site_id.
CREATE INDEX events_visit ON events(visit_id);

-- Event properties are joined to events by event id and purged as orphans;
-- neither path is served by the (site_id, key) index.
CREATE INDEX event_data_event ON event_data(event_id);

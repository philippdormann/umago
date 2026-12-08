-- Per-site outbound notification rules. Webhook URLs and bot tokens are
-- sealed with UMAGO_ENCRYPTION_KEY when encryption is configured. Secrets
-- are never exposed by the API: only presence flags, a masked URL and a
-- hash of the effective target are returned.
CREATE TABLE notification_rules (
    id            TEXT PRIMARY KEY,
    site_id       TEXT NOT NULL,
    name          TEXT NOT NULL DEFAULT '',
    channel       TEXT NOT NULL DEFAULT 'webhook', -- slack | mattermost | telegram | webhook
    enabled       INTEGER NOT NULL DEFAULT 1,
    url           TEXT NOT NULL DEFAULT '',  -- webhook endpoint or Telegram API base, sealed
    token         TEXT NOT NULL DEFAULT '',  -- Telegram bot token, sealed
    chat_id       TEXT NOT NULL DEFAULT '',  -- Telegram chat id
    trigger_kind  TEXT NOT NULL DEFAULT 'event', -- event | traffic
    event_name    TEXT NOT NULL DEFAULT '',
    prop_filters  TEXT NOT NULL DEFAULT '',  -- JSON object of key -> string/number/bool
    rollup_window TEXT NOT NULL DEFAULT 'hourly', -- hourly | daily
    metric        TEXT NOT NULL DEFAULT 'pageviews', -- pageviews | visitors
    compare_mode  TEXT NOT NULL DEFAULT 'threshold', -- threshold | spike
    threshold     INTEGER NOT NULL DEFAULT 0,
    spike_percent INTEGER NOT NULL DEFAULT 0,
    template      TEXT NOT NULL DEFAULT '',
    last_fired    TEXT NOT NULL DEFAULT '',  -- last rollup period key, for de-duplication
    created_at    TEXT NOT NULL,
    updated_at    TEXT NOT NULL
);
CREATE INDEX notification_rules_site ON notification_rules(site_id);

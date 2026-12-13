<p align="center">
  <picture>
    <source srcset="umago-transparent-white-font.png" media="(prefers-color-scheme: dark)" />
    <img src="umago-transparent-black-font.png" width="160" alt="Umago logo" />
  </picture>

  <h1 align="center">Umago</h1>

<p align="center">
  <img src="https://img.shields.io/github/go-mod/go-version/philippdormann/umago?filename=server%2Fgo.mod" alt="Go version" />
  <img src="https://img.shields.io/github/license/philippdormann/umago" alt="License" />
  <img src="https://github.com/philippdormann/umago/actions/workflows/ci.yml/badge.svg" alt="CI" />
</p>

A tiny, self-hosted web analytics service: visitors, page views, top pages, referrers, countries, devices and simple custom events. Not a product analytics platform.

One Go binary, one database (SQLite by default, Postgres if you prefer), one Docker container. Sites add a cookieless snippet of about 4 KB. Sessions, funnels, journeys and web vitals are built in; there are no cohorts, click heatmaps (the activity heatmap shows when visits happen, not where visitors click) or session replay. No third-party services at runtime: favicons are fetched by Umago itself, the world map ships its own outlines, and brand icons are bundled.

</p>

```html
<script defer src="https://umago.example.com/umago.js" data-site="site_…"></script>
```

## Why Umago?

Existing options were either heavy to self-host (large images, Next.js, ClickHouse/Postgres required, lots of dependencies) or cloud-only with per-event pricing. Umago is the small alternative:

- **Small to run.** One Go binary with the Svelte UI embedded, one ~30 MB Docker image idling at under 10 MB. No Next.js, no heavy stack.
- **SQLite by default, Postgres if you prefer.** No ClickHouse, no mandatory external database. Raw events prune after retention; rollups are kept for a year by default (30-3650 days in Settings).
- **Location on your terms.** Off by default (proxy country header plus browser time zone, regions from the time-zone city; no IPs stored, ever). Opt in to IP-based `country` or `city` detail from DB-IP Lite or MaxMind GeoLite2 when you want it.
- **Fewer runtime dependencies.** No third-party services at runtime: favicons are fetched by Umago itself, the world map ships its own outlines, brand icons are bundled.
- **Agent-native and indie-complete.** Read-only [MCP endpoint](#mcp-for-ai-agents) so the agent you already use can answer "how are my sites doing?", plus [Google Search Console](#google-search-terms) terms and [Polar revenue](#revenue-from-polar) next to traffic.

## Architecture

The snippet posts one small JSON body per page view (site id, URL, referrer, screen width, time zone) with `sendBeacon`, and again on `pushState` and `popstate` for single-page apps. The Go server validates the host against the site's domain, drops bots, derives browser, OS, device, country, region and campaign tags, and pushes the event onto an in-memory queue. The request never touches the database. A writer goroutine commits the queue every second or every 200 events in one transaction. Every minute (and on demand when the dashboard is opened) today's and yesterday's rollups are rebuilt from raw events; the dashboard reads only rollups, so it stays fast however much traffic you keep. The embedded Svelte UI lists your sites and, per site, shows a chart, tabbed breakdown cards, a live 3D globe and a range map.

## What is in the box

| Part | Where |
| --- | --- |
| Go server (collect endpoint, batched writer, rollups, data import, favicons, MCP, embedded web UI) | `server/` |
| Web UI (Svelte 5, Tailwind, shadcn-svelte, MapLibre, built into the binary) | `server/web/` |
| Tracking snippet (served at `/umago.js`) | `server/internal/api/umago.js` |

## Quick start (Docker, SQLite)

```bash
git clone https://github.com/philippdormann/umago && cd umago
cp .env.example .env          # set UMAGO_ADMIN_USER and UMAGO_ADMIN_PASSWORD
mkdir -p data && chown 1000:1000 data   # Linux hosts only; the container runs as uid 1000
docker compose -f docker-compose.sqlite.yml up -d --build   # or drop --build to pull ghcr.io/philippdormann/umago
open http://localhost:8082
```

Prebuilt images are published to `ghcr.io/philippdormann/umago` on every `x.y.z` tag (no `v` prefix): `latest`, `1`, `1.2`, `1.2.3` and so on for linux/amd64 and linux/arm64.

Add a website, click **Tracking code**, and paste the snippet before `</head>`. Data appears as soon as you open the dashboard.

Data lives in `./data/umago.db`. Back up by copying that file (use `sqlite3 data/umago.db ".backup backup.db"` for a consistent copy while running).

## Quick start (Docker, Postgres)

```bash
docker compose -f docker-compose.postgres.yml up -d --build
open http://localhost:8082
```

This starts Umago plus a Postgres 19 container; data lives in the `pgdata` volume. Set `POSTGRES_PASSWORD` in the environment (or `.env`) to change the database password from the sample default. The same `UMAGO_DATABASE_URL` shape works against any Postgres you manage yourself.

## Quick start (binary)

```bash
cd server/web && bun install && bun run build   # builds the Svelte UI into the Go embed directory
cd ../.. && cd server && CGO_ENABLED=0 go build -o ../bin/umago ./cmd/umago
UMAGO_DATABASE_PATH=./umago.db ./bin/umago     # listens on :8080
```

Configuration is the same set of environment variables as Docker (see [Configuration](#configuration)). `UMAGO_DATABASE_PATH` defaults to `/data/umago.db`, so set it to somewhere writable.

## Track a site

Paste the snippet, then visit the site. That is the whole integration.

**Custom events** from your page, with properties that are stored and breakable down per event:

```js
umago('signup')
umago('download', { plan: 'pro', seats: 3 })
```

**Declarative clicks** without JavaScript: any element with `data-umago-event` fires on click, with `data-umago-event-<key>` attributes as properties:

```html
<button data-umago-event="signup" data-umago-event-plan="pro">Sign up</button>
```

`data-umami-event` / `data-umami-event-<key>` are still accepted as aliases, so markup copied from Umami keeps working. Where both are present on the same element, `data-umago-event*` wins.

**Logged-in users**: `umago.identify('user-123')` tags this and later hits with your own user id (a `distinct_id` dimension, never a cookie).

**Web vitals**: add `data-performance` and the snippet reports LCP/INP/CLS/FCP/TTFB for a Vitals card on the dashboard.

**Snippet options**: `data-domains="example.com,app.example.com"` limits the snippet to hosts, `data-exclude-search` and `data-exclude-hash` strip query/hash from URLs, `data-do-not-track` honours browser DNT (the server also drops `DNT: 1` hits), `data-auto-track="false"` disables automatic tracking while keeping `umago()` calls, and `data-auto-pageview="false"` disables just the automatic pageviews. `data-before-send="fn"` names a `window` function that can edit or cancel each payload.

**Single-page apps** are handled: the snippet re-sends on `pushState` and `popstate`.

**Testing locally.** Pages served from `localhost`, `127.0.0.1`, `*.localhost`, `*.local`, `*.test` or a private LAN address are accepted for every site, so you can try the snippet on a dev server before deploying. Anything else must match the site's domain or a subdomain of it. Run with `UMAGO_LOG_LEVEL=debug` to see why an event was dropped.

**What is dropped.** Known bot user agents (anything with `bot`, `crawl`, `spider`, `headless`, `curl`, `wget` and friends), browsers with `navigator.webdriver` set, `DNT: 1` requests, events whose page host does not match the site, and bodies over 64 KB (4 KB per event in batch mode). The endpoint always answers 202 so it cannot be used to probe which site ids exist.

## Dashboard

The index opens with an **All sites** rollup of visitors and page views over the last 7 days against the previous 7, then lists every site with its favicon, a 14-day sparkline and this week's visitors against last week's. Drag the grip to reorder.

Per site:

- **Visitors, visits, page views, views per visitor, bounce rate and average visit duration** with the change versus the previous equal window, over 90m, 24h, 48h, 7d, 30d, 90d, 180d or a custom range. **Compare** cycles through the previous equal window (the default), the same weekdays a whole number of weeks back, the same window last year and an explicit custom window; the chosen one is drawn as a dashed overlay on the chart. Comparisons are unavailable while a click filter is active. Percent changes are only headlined when the previous window has at least 30 visitors/pageviews — below that the dashboard shows the absolute move instead of a noisy percent, and every stats payload carries `visitors_change`/`pageviews_change` (absolutes plus a 95% interval) and a `fidelity` block (source, visitor metric, truncation, share folded into “Other”). Goal and funnel rates carry Wilson confidence intervals the same way.
- **Chart**: minute buckets for 90m (read from retained raw events), hourly for 24h/48h/7d, daily for long ranges, with the dark tooltip on hover. Drag across the chart to zoom into a stretch of buckets; double-click or **Reset zoom** to go back. Hover a bucket and use **+ Note here** to pin a note to that moment, or open **Notes** to list, edit and delete them. Notes carry optional text and a marker colour, appear as pins with tooltips on the chart, and are read-only through the MCP endpoint.
- **Activity heatmap**: an expandable weekday × hour card under the chart, built from the hourly rollups (UTC). Hover or focus a cell for its visitor and page-view counts; the busiest slot is called out. Rows start at the effective first day of the week — your own preference from **My profile**, else the system-wide default from **Settings → General** (Sunday unless changed) — while the API and MCP keep canonical Sunday-first cell indexing. Also available read-only as `GET /api/v1/sites/:id/activity` and the `activity` MCP tool.
- **People in the last 30 minutes** with a per-minute strip. The Pages card shows who is online right now: `Pages · N online` in its title and per-page live visitors and views, refreshed every five seconds.
- **Tabbed cards**: Pages with Entry and Exit; Sources as Referrer, Channel (Direct, Organic Search, Paid Ads, Social, Email, LLM, Referral), Source (`utm_source`, falling back to `?ref=` and `?source=`), Medium, Campaign, Content or Term; Paid ads as `gclid`, `fbclid`, `msclkid`, `ttclid`, `li_fat_id` or `twclid` click ids; Locations as Countries or Regions; Devices as Browsers, OS, Devices or Languages; titles and hosts; logged-in users; Events with per-event property breakdowns. The expand icon beside a title opens the full list with a filter box. Bars grow in when a tab changes.
- **Sessions**: recent visits with length, pages, events and entry → exit.
- **People** (linked from the site header): visitors who explicitly called `identify()`, with behavior-rollup totals, kept for the rollup retention period (first/last seen, active days, page views, events, visits), recent raw activity with event properties, per-goal conversions, and weekly first-seen cohort retention (12 week offsets, small-cohort flags, identified share of pageviews). Anonymous visitors are day-salted and never reconstructed across days, so cohorts cover identified users only.
- **Web vitals**: LCP/INP/CLS/FCP/TTFB percentiles and slowest paths, once the snippet runs with `data-performance`.
- **Funnels**: saved page/event step sequences with per-step conversion, evaluated from raw events.
- **Goals**: saved conversions (a custom event or a page) evaluated over the current range with conversions, converting visitors and conversion rate with a Wilson interval — in the dashboard, email reports, MCP and as notification triggers. Event-goal stats accept `?prop_key=` for a behavior-rollup property breakdown (kept past raw retention) (values with event, visitor and identified-user counts).
- **Anomalies**: yesterday (or the last complete hour) compared with the median of the same slot over previous weeks, per total and top breakdown keys. Breaches beyond your thresholds fire notification rules and pin an explanation annotation on the chart. Set one up with an `anomaly` notification trigger (direction up/down/both, minimum deviation and materiality floor).
- **Journeys**: the paths visits actually take: top page sequences with share of visits, top pages per step, and top step-to-step flows. Pick 2-7 steps per visit and optionally keep only visits starting at one entry page. Reads raw events, so it reaches back exactly as far as retention.
- **Live**: a 3D globe of visitors from the last five minutes, dots sized by count, arcs flowing from each country to your home country, refreshed every five seconds. Switch to the range map for the whole window.
- **Settings** per site: name, domain, default date range, accent colour, home country, owning team, refetch favicon, short links and pixels, public share links, outbound notification rules, export download and data reset. The default range is the one the dashboard opens on, and the accent replaces the account-wide colour while you are looking at that site.

## How it works

**Visitors and visits.** There are no cookies and no stored IPs. A visitor is `sha256(daily salt + site + IP + user agent)`, truncated to 16 hex characters. The salt rotates every UTC day and is persisted, so a restart does not split a day and nobody can be followed from one day to the next. A day's visitor count is exact; multi-day totals are the sum of daily uniques, the same convention Plausible uses. A visit is a burst of hits with gaps under 30 minutes; bounces are visits with exactly one page view and no custom events, and duration sums each visit's first-to-last hit.

**Country and region.** A proxy country header (`CF-IPCountry`, `X-Vercel-IP-Country`, `X-Country-Code`, `X-Geo-Country`, `CloudFront-Viewer-Country`) is used when present. Otherwise the visitor's browser time zone is mapped to a country with a table generated from the IANA zone file. "Regions" are the city part of that time zone (`Europe/London` → London), the only sub-country signal available without a GeoIP database, so there are no cities.

**GeoIP (optional, off by default).** Settings → Location offers `off`, `country` and `city` detail from an IP database: DB-IP Lite (free download, no key) or MaxMind GeoLite2 (free license key). The lookup order per hit is proxy header, then the database, then the time zone; `city` additionally resolves the city into the region. The file is stored in the database itself (memory-mapped at load, so RAM barely moves) and refreshes from the dashboard. Or point `UMAGO_GEOIP_PATH` at an `.mmdb` on disk to use a file instead. IPs are still never stored, only the resolved country and city. Note the vendors' attribution: DB-IP data is CC BY 4.0, and MaxMind asks for a GeoLite2 credit note.

**Browser, OS, device.** A small ordered user-agent matcher (Edge before Chrome, Chrome before Safari, `CriOS` and `FxiOS` on iOS) plus the screen width the snippet sends. No external database.

**Referrers and campaigns.** Host only, same-site traffic counts as direct, and common hosts are aliased (`t.co` → `x.com`, `www.google.com` → `google.com`, and so on). The full `utm_source/medium/campaign/content/term` set is stored, plus paid ad click ids (`gclid`, `fbclid`, `msclkid`, `ttclid`, `li_fat_id`, `twclid`), and every hit is bucketed into a channel: Direct, Organic Search, Paid Ads, Social, Email, LLM or Referral. Any click id, or a paid-looking medium (`cpc`, `ppc`, `paid`, `retargeting` and friends), forces Paid Ads.

**Rollups.** `hourly_stats` holds page views and distinct visitors per hour. `daily_stats` holds, per day, a total plus every dimension (page, entry, exit, channel, referrer, country, region, language, device, browser, OS, title, host, event, all five UTM tags, all six ad click ids, logged-in user), capped at 500 keys per dimension per day with the rest folded into "Other". `visit_stats` holds per-day visits, bounces and visit seconds. Raw events are pruned after the retention period; two days is the floor because today and yesterday are rebuilt from them. Sessions, funnels, journeys, vitals and the 90m chart's minute buckets read raw events directly, so they reach back exactly as far as retention. Two behavior rollups are built from raw events while they live and then kept with the rollups (pruned by rollup retention, not raw retention): `daily_event_props` (event × property key × value, with event, visitor-day and identified-user counts, top 5,000 rows/day) and `daily_users` (per identified user per day: pageviews, events, visits). Event-property reads past retention answer from these rollups (`source: "rollup"`) instead of being cut short, and the People explorer and cohorts are built on them. A site can opt out via `PATCH /api/v1/sites/:id` with `behavior_rollups_enabled: false`; deleting or resetting a site clears both tables. Chart annotations are small per-site rows (time, text, colour), independent of the rollups; deleting a site removes them with its other data.

**Event properties.** Custom properties are minimised before storage: the raw `x` payload is capped at 8 KiB by default (`UMAGO_PROPS_MAX_BYTES`), flattened to at most 20 keys of 100 characters with 500-character values, and can be narrowed to a dotted-key allowlist (`UMAGO_PROPS_ALLOWED_KEYS`). Send only the properties you actually query; oversized payloads and keys outside the allowlist are discarded rather than stored.

**Favicons.** Umago fetches your site's icon from the site itself (declared `<link rel="icon">`, then `/favicon.ico`) and caches referrer icons the same way, so the dashboard never asks Google or a CDN. Every fetch goes through a guard that refuses loopback, private, link-local and carrier-grade NAT addresses, including after redirects, and dials the checked IP rather than the name.

**Map.** Country outlines come from Natural Earth (public domain) bundled into the UI, rendered by MapLibre with no tiles and no attribution requirement. Antarctica is left out and rings that cross the antimeridian are unwrapped so nothing fills the canvas. MapLibre loads in its own chunk after the dashboard's first paint.

**Icons.** Browser and OS marks come from [SVGL](https://svgl.app), downloaded once and bundled. Devices are small stroke glyphs. Flags are emoji; on systems that do not render them the country name still shows.

## Outbound notifications

Rules belong to a site and can be created, deleted and test-sent from that site's Settings panel; editing uses `PUT /api/v1/sites/:id/notifications/:rid` because a saved target is never echoed back. Four channels are supported:

| Channel | Target | Request body |
| --- | --- | --- |
| `slack` | incoming webhook `url` | `{"text": message}` |
| `mattermost` | incoming webhook `url` | `{"text": message, "username": "Umago"}` |
| `telegram` | bot `token` plus `chat_id`; the API base defaults to `https://api.telegram.org` and can be overridden with `url` | `{"chat_id": "...", "text": message}` posted to `/bot<token>/sendMessage` |
| `webhook` | any HTTPS endpoint | `{"site": ..., "event": ..., "metric": ..., "value": ..., "time": ..., "text": ...}` |

Each rule has one trigger:

- **Custom event**: an `event_name` (1-50 characters) with optional `props` filters, e.g. `{"plan": "pro", "seats": 3}`. Dotted keys and scalar values match the properties stored with the event. Only a matching event fires, at most once per rule per minute.
- **Traffic**: `window` (`hourly` or `daily`), `metric` (`pageviews` or `visitors`) and either `mode: "threshold"` with a `threshold` value, or `mode: "spike"` with a `spike_percent` increase over the previous period (`threshold` is an optional floor). Traffic checks run after each rollup on the last complete hour or yesterday, and send at most one alert per rule and period.

The `template` fills `{{site}}`, `{{event}}`, `{{metric}}`, `{{value}}` and `{{time}}`; it defaults to `{{site}}: {{metric}} {{value}} at {{time}}`. For an event the metric is `event` and the value is the event name; for traffic the value is the rollup count and the time is the period key. A rule can be disabled with `enabled: false` without deleting it, and `POST .../test` queues one sample delivery through the same code path.

```bash
curl -X POST 'http://localhost:8082/api/v1/sites/site_…/notifications' \
  -H 'Content-Type: application/json' \
  -d '{"name":"Signups","channel":"slack","url":"https://hooks.example.com/services/…",
       "trigger":"event","event_name":"signup","props":{"plan":"pro"},
       "template":"{{site}}: {{event}} from {{value}} at {{time}}"}'
```

Ingest never waits on a target: it only drops the event onto a buffered channel. Matching, rendering and delivery run in background workers with a five-second timeout per attempt and two bounded retries; non-2xx responses and transport failures are retried, then dropped with a warning. No third-party runtime client is used.

Webhook targets must be public HTTP(S) addresses. The same guard used for favicon fetches rejects loopback, private, link-local and carrier-grade NAT addresses when a rule is saved and on every connection, including after redirects. For a webhook on your own network, set `UMAGO_NOTIFICATIONS_ALLOW_PRIVATE_TARGETS=true` and restart; that opt-in applies only to outbound notifications.

Webhook URLs and bot tokens are sealed at rest with `UMAGO_ENCRYPTION_KEY` when it is set (the same key as other stored credentials), and GET responses never contain them: only `url_set`/`token_set`, a host-only `url_hint`, and a `sha256:` hash of the effective target. Logs mark targets by that hash, never by URL or token, and response bodies from targets are discarded rather than logged. The bot token does appear in the request path to the Telegram API, as required by its bot API.

## Settings

Settings are split by who they belong to. The gear in the header opens the **system settings** at `/settings` (admins only; the API enforces it too), and the profile icon opens **My profile** at `/profile` (every signed-in user):

- **My profile** (`/profile`): who you are signed in as, your own first day of the week (or follow the system-wide default), two-factor authentication for your own account (authenticator app plus one-time backup codes), passkeys, active sessions, and **your** MCP tokens — tokens belong to the user who minted them (`umago_tok_…`, read-only for AI agents at the MCP endpoint; minting shows the secret once with a ready-to-paste config block). Viewers see their tokens but cannot create new ones.
- **System settings** (`/settings`, admins):

- **Overview**: sites, raw events, rollup rows, database size, uptime.
- **Appearance**: accent colour (four design swatches or any hex; it recolours the wordmark, links, chart, bars, arcs and map in both themes), the title, and the system-wide first day of the week (Sunday by default; it orders the Activity heatmap for everyone who has not picked their own in My profile, and for shared dashboards). Accent and title are public so the login screen matches. Light/dark follows the OS automatically; there is no manual switch.
- **API access**: the MCP endpoint switch, an admin overview revoking any user's MCP tokens (including legacy ownerless ones minted before per-user ownership), and **API keys** (`umago_key_…`) for scripts and CI via the REST API, with read-only scope option, rotate-in-place and revoke (admins only). MCP tokens and API keys are not interchangeable: MCP tokens can never write, and API keys cannot connect to the MCP endpoint.
- **Users** (admins): accounts with admin/member/viewer roles. The environment login is bootstrapped as the first admin.
- **Teams** (admins): groups whose members share pinned sites; unpinned sites stay visible to everyone signed in. Assign a site to a team from its settings.
- **Retention**: 2 to 90 days for raw events, unless `UMAGO_RETENTION_DAYS` pins it.
- **Email reports** (per site): schedule (off, weekly, monthly or both) and recipients; see [Email reports](#email-reports).
- **Location** (admins): optional GeoIP detail (`off`/`country`/`city`), database source (DB-IP Lite or MaxMind GeoLite2 with key), refresh-now, `.mmdb` upload, and stored-database status, plus a status line spelling out whether lookups are actually active. The Overview metrics show the effective mode and the stored size.
- **Data**: export download, import from analytics exports, events written since start, and the dropped count if the queue ever overflowed.

### Importing existing data

**Settings → Data** imports exports from Umami, Plausible, SimpleAnalytics and GoatCounter. Pick a site, the source format and a `.json`, `.csv`, `.tsv`, `.ndjson`, `.jsonl` or `.zip` file (up to 100 MB), then **Preview**: the server streams the file, maps its rows without writing anything and shows the row/event counts, date range and a small sample. **Import** spools the upload to a temporary file and starts a background job; the UI polls `/api/v1/imports/{id}` and shows queued/running/complete/failed status with rows processed, events inserted, duplicates and skips.

Every imported event carries a deterministic `import_key`, so replaying a file — or a copy with cosmetic changes — inserts nothing new: those rows count as duplicates instead. An already-completed file fingerprint reuses its original job. Uploads are copied to disk in bounded chunks, parsed a row at a time and committed in batches of 200; one upload is capped at 100 MB and 100,000 rows, and a single aggregated row at 2,000 events. Hostnames must match the target site (or a local development address); other rows are skipped. Dates, referrers, UTM tags, ad click ids, countries, devices and custom properties are mapped into raw events, and the affected UTC days' rollups are rebuilt when the job finishes. Imported events are pruned by the same retention setting as live ones, so very old history will not stay in the raw-event table forever.

## Email reports

A site can receive a **weekly** summary on Monday (covering the previous Monday to Sunday) or a **monthly** summary on the 1st (covering the previous calendar month), or both. Pick the schedule and a comma-separated list of recipients in that site's **Settings → Email reports**; the period and due day follow `UMAGO_REPORT_TIMEZONE` (UTC by default).

Delivery goes straight to the SMTP relay configured with `UMAGO_SMTP_*`; there is no external mail service. Each message has an HTML body and a plain-text alternative, both carrying the site's visitors, page views, visits, bounce rate, average visit duration and its top pages and sources for the period. A site with no traffic in the period is skipped, and each site/period is sent at most once even if the minute tick runs repeatedly — the last-sent marker is written only after a successful send, so a failed attempt is retried on the next tick. Rollups are stored per UTC day, so in a non-UTC report zone the window's edge days can differ by a few hours.

Reports run on the same minute tick as rollup rebuilds. `UMAGO_SMTP_TLS=none` only works with a local relay (credentials are not sent over an unencrypted connection); use `starttls` or `tls` for a remote server.

## Access

Set `UMAGO_ADMIN_USER` and `UMAGO_ADMIN_PASSWORD` and the UI shows a sign-in screen; that login becomes the first admin account. Without them the server refuses to start unless `UMAGO_ALLOW_OPEN=true` is set explicitly, and well-known default passwords are refused. Admins invite members (site managers) and viewers (read-only) in **Settings → Users**, group them in **Teams**, and pin sites to a team from the site's settings. Sessions last 30 days, survive restarts, and are invalidated when the password changes. TOTP two-factor lives in **My profile**, alongside passkeys and session management (list and revoke your sessions, sign out other devices).

**Passkeys.** Any signed-in user can register a passkey (Touch ID/Face ID/security key, or a browser extension such as Bitwarden) under My profile and then sign in passwordlessly — a passkey sign-in satisfies the TOTP step. Registration creates a discoverable passkey and the RP id defaults to the request host; pin it with `UMAGO_WEBAUTHN_RP_ID`/`UMAGO_WEBAUTHN_ORIGINS` (or `UMAGO_BASE_URL`) when replicas sit behind a load balancer. WebAuthn needs a secure origin: HTTPS works everywhere, `http://localhost` is the local-development exception in spec-compliant clients — but browser extensions historically prompt inconsistently on localhost, so add a Bitwarden (or similar extension) passkey over an HTTPS domain or tunnel if no Bitwarden prompt appears.

**SSO (OIDC).** Set `UMAGO_OIDC_ISSUER_URL`, `UMAGO_OIDC_CLIENT_ID` and `UMAGO_OIDC_CLIENT_SECRET` (redirect URI `<your-base>/api/v1/auth/oidc/callback`, PKCE S256, RS256 ID tokens verified against the IdP JWKS). First SSO sign-in links by subject, then by verified email, else creates an account (`UMAGO_OIDC_AUTO_CREATE_USER`, default role `UMAGO_OIDC_DEFAULT_ROLE=viewer`). IdP groups (`UMAGO_OIDC_GROUP_CLAIM`, default `groups`) map via `UMAGO_OIDC_ADMIN_GROUPS`/`UMAGO_OIDC_MEMBER_GROUPS`; `UMAGO_OIDC_SYNC_TEAMS=true` also joins same-named teams. The login page shows SSO/passkey buttons only when configured (`GET /api/v1/auth/providers`).

**Permissions.** Global roles (admin/member/viewer), team roles (owner/manager/member/viewer) and per-site direct grants (read/write/admin, Site settings → Site access) compose: global admin > site grant > team role. API keys carry scopes `read`, `write`, `admin` (admin endpoints) and `metrics` (`/metrics`); MCP tokens stay read-only analytics. `GET /api/v1/permissions` returns your effective capabilities. Admins can disable accounts (immediately revoking their sessions) from Settings → Users.

Both admin env vars left unset refuses to start: set `UMAGO_ALLOW_OPEN=true` to explicitly run open (only do that behind your own proxy, Tailscale or VPN). Well-known default passwords are refused at boot.

**Sharing.** Each site's settings can mint read-only dashboard URLs (`/share/…`) showing traffic with no login and no settings. A link can be password protected (the password is checked once per device and kept in an HttpOnly cookie) or locked to a saved segment, so viewers see only matching visitors and cannot change the filter. Revoking the link kills it.

**Visitor badge.** Every site gets public shields-style badges at `/badge/<domain-or-id>.svg` (SVG or `.json`; `?range=7d|30d|90d`, `?metric=visitors|pageviews|live|powered`, `?style=flat|flat-square|plastic|for-the-badge|social`, `?label=…`, `?color=#hex`, `?labelColor=#hex`, `?logo=umago`; legacy `?theme=for-the-badge` still works). They show aggregate counts only, are cached from rollups, and can be turned off per site (Site settings → Badges, which also offers copy-ready markdown for every badge and style): `[![visitors](https://umago.example.com/badge/example.com.svg?range=30d)](https://umago.example.com)`. `?metric=powered` renders a static “powered by umago” badge with the Umago mark — link it at your instance: `[![powered by umago](https://umago.example.com/badge/example.com.svg?metric=powered)](https://umago.example.com)`.

Add `?header=0` to a share URL for a wallboard iframe with no site header or range picker, or `?widget=1` for a small live-visitor widget that refreshes once a minute. Both honour the password and segment lock; the site settings can copy ready-made iframe snippets for each.

## MCP (for AI agents)

Umago speaks the [Model Context Protocol](https://modelcontextprotocol.io) at `/mcp` (Streamable HTTP), read-only. Point the agent you already use at it and ask things like *"how are my sites doing this week?"*, *"did anything spike on example.com in the last month?"* or *"where is example.com's traffic coming from?"*. There is no LLM inside Umago; it serves structured numbers plus small computed signals so the agent does not have to do arithmetic on long series.

| Tool | Returns |
| --- | --- |
| `list_sites` | Every site with visitors this week and last, and visitors online now |
| `overview` | Every site over a range with the change versus the previous window, a rising/falling/flat trend, spike buckets, the peak, and the top page, referrer, country and events. The right first call |
| `site_stats` | Full detail for one site: totals, series, top 10 of every breakdown, and the same signals. Takes `filters` to narrow to matching visitors |
| `breakdown` | The complete list for any dimension, up to 500 rows. Takes the same `filters` |
| `funnel` | A saved funnel evaluated over a range: per-step visitors, rates and conversion |
| `journey` | Top page sequences with visits and share, top pages per step, top step-to-step flows |
| `sessions` | Recent visits with duration, pages, events and entry/exit |
| `vitals` | Web Vitals percentiles and slowest paths, when the site reports them |
| `annotations` | Notes pinned to moments on a site's chart: timestamp, optional text and marker colour |
| `search_terms` | Google search queries from Search Console with clicks, impressions and position, for connected sites |
| `goals` | Saved goal conversions over a range: conversions, converting visitors, conversion rate |
| `anomalies` | Abnormal traffic vs the same slot in previous weeks (daily/hourly, totals + top keys) |
| `people` | Identified users (`identify()`): list with behavior-rollup totals, or one user's profile (totals, recent activity with props, goal hits) |
| `cohorts` | Weekly first-seen cohort retention for identified users (12 offsets, reliability flags, identified pageview share) |
| `revenue` | Polar revenue: totals, series, revenue per visitor, attributed versus unattributed orders, and revenue by first-touch referrer, source, campaign, landing page, country and product |

Ranges are `90m` (minute buckets), `24h`, `48h`, `7d`, `30d`, `90d`, `180d`; words like `week` and `month` are accepted. Custom date windows work through the dashboard and API (`range=custom&from=…&to=…`, dates or RFC 3339 timestamps), as do custom comparison windows (`compare=custom&compare_from=…&compare_to=…`). The `annotations` tool accepts the same ranges, or explicit `from`/`to` dates. Sites resolve by id, name, domain or a fuzzy match. `filters` is a map of dimension to key, such as `{"ref": "google.com", "country": "GB"}`; `site_stats` and `breakdown` also take `conditions`, a list of `{dim, op, values}` clauses with `is`, `is_not`, `contains` and `not_contains` and several values per dimension (combined with AND, mixed with `filters`). Filtered answers come from raw events and say so when the range was cut to the retention window. The server instructions explain how revenue attribution is collected and why the unattributed bucket exists, so the agent does not mistake pre-attribution orders for direct sales.

The endpoint is **off by default**. Turn it on in **Settings → API access → MCP endpoint**, then mint an MCP token in **My profile → MCP tokens** (or set `UMAGO_MCP_TOKEN`, at least 16 characters) and use it as a bearer token. API keys (`umago_key_…`, same tab) do not work at this endpoint — they are for the REST API. The admin login works there too. While the endpoint is off it returns `404 mcp_disabled` to everyone — including `UMAGO_MCP_TOKEN` and the admin login — so setting the env token alone does not open it. Access is rate limited per client IP (300 requests a minute, and 10 failed logins a minute) and every request is logged with the credential kind that was used (`env_token`, `mcp_token` or `admin`), so the MCP endpoint shows up in your server logs like any other audited access.

```bash
claude mcp add --transport http umago https://umago.example.com/mcp --header "Authorization: Bearer umago_tok_…"
```

Any client that supports Streamable HTTP with a custom header can connect the same way.

Things to ask once it is connected:

- *"Give me an overview of all my sites for the last 30 days."*
- *"Which referrer sent the most visitors to example.com this week, and is it growing?"*
- *"Show me example.com's traffic from Germany over the last month."* (uses `filters`)
- *"What did people search on Google to find example.com?"* (needs [Search Console](#google-search-terms))
- *"How much revenue came from Product Hunt visitors?"* (needs [Polar](#revenue-from-polar))

## API

All endpoints are under `/api/v1`. Errors are JSON: `{"error": "code", "message": "..."}`.

| Method | Path | Auth | Purpose |
| --- | --- | --- | --- |
| GET | `/health` | none | `{"status":"ok"}` |
| GET | `/umago.js` (+ every `UMAGO_SCRIPT_NAMES` alias) | none | The tracking snippet, cached for a day |
| POST | `/api/v1/collect` | none | Ingest one event; always 202 |
| POST | `/api/v1/batch` | none | Ingest up to 50 events; always 202 |
| GET | `/l/:slug` | none | Short link: records a click, 302s to the target |
| GET | `/p/:slug` | none | Tracking pixel: records a hit, serves a 1px gif |
| GET | `/api/v1/share/:slug` | none | Public dashboard data for a share link (`401 password_required` until unlocked) |
| GET | `/api/v1/share/:slug/widget` | none | Live visitor count for a widget or iframe |
| POST | `/api/v1/share/:slug/unlock` | none | Check `{password}` and set a scoped HttpOnly cookie (10 attempts/minute per IP) |
| GET | `/api/v1/theme` | none | `{accent, title, first_weekday}` for the UI (system default, 0 = Sunday) |
| GET/POST | `/api/v1/sites` | admin | List (with 7-day card and live count) / create `{name?, domain}` |
| GET/PATCH/DELETE | `/api/v1/sites/:id` | admin | Manage `{name?, domain?, home_country?, owner_team_id?}` |
| POST | `/api/v1/sites/reorder` | admin | `{ids}` in display order |
| POST | `/api/v1/sites/:id/reset` | admin | Delete the site's events and rollups, keep the site |
| GET | `/api/v1/sites/:id/export` | admin | One site and its daily rollups as JSON (`umago-export-<domain>-<date>.json`); requires access to that site, share links are refused |
| GET | `/api/v1/sites/:id/stats?range=` | admin | Totals, previous window, series and top-10 breakdowns. `range=custom&from=&to=` for windows (dates or RFC 3339 timestamps, `90m` for minute buckets). `compare=prev` (default), `week`, `year` or `custom&compare_from=&compare_to=` overlays another window |
| GET/POST | `/api/v1/sites/:id/annotations?range=` | admin | List chart notes in a window (no range = all) / create `{ts, text?, color?}` |
| PUT/DELETE | `/api/v1/sites/:id/annotations/:aid` | admin | Edit a note (only supplied fields change) / delete it |
| GET | `/api/v1/sites/:id/breakdown?dim=&range=&limit=` | admin | Full list for one dimension, up to 500 rows |
| GET | `/api/v1/sites/:id/event-data?event=&key=` | admin | Custom event property keys, then top values |
| GET | `/api/v1/sites/:id/vitals?range=` | admin | Web Vitals percentiles and slowest paths |
| GET | `/api/v1/sites/:id/sessions?range=` | admin | Recent visits |
| GET/POST | `/api/v1/sites/:id/funnels` | admin | List / create `{name, steps}` funnel definitions |
| PUT/DELETE | `/api/v1/sites/:id/funnels/:fid` | admin | Edit / delete a funnel |
| GET | `/api/v1/sites/:id/funnels/:fid?range=` | admin | Evaluate a funnel: per-step visitors and conversion |
| GET | `/api/v1/sites/:id/journeys?range=&steps=&limit=&start=` | admin | Journey: top page sequences, pages per step, step-to-step flows (`steps` 2-7, `limit` 1-100) |
| GET/POST | `/api/v1/sites/:id/notifications` | admin | List / create outbound notification rules; secrets come back only as `url_set`, `token_set`, `url_hint` and `target_hash` |
| GET/PUT/DELETE | `/api/v1/sites/:id/notifications/:rid` | admin | Read / edit / delete a rule; a blank `url` or `token` keeps the stored secret |
| POST | `/api/v1/sites/:id/notifications/:rid/test` | admin | Queue a sample message; optional `{event?, metric?, value?, time?}` overrides |
| GET/POST | `/api/v1/segments?site=` | admin | List (personal + site-wide) / create `{site_id, name, scope, conditions}` named filters |
| PUT/DELETE | `/api/v1/segments/:sid` | admin | Edit `{name, conditions}` / delete a segment (personal segments stay private to their owner) |
| GET/POST | `/api/v1/sites/:id/links` | admin | List / create `{slug, url, name?, kind?}` short links and pixels |
| DELETE | `/api/v1/sites/:id/links/:linkID` | admin | Delete a link |
| GET/POST | `/api/v1/sites/:id/shares` | admin | List / mint share links; POST accepts optional `{password?, segment_id?}` |
| PUT | `/api/v1/sites/:id/shares/:sid` | admin | Set/clear a link's password or segment lock (`clear_password`, `clear_segment`); the slug stays the same |
| GET/PATCH | `/api/v1/sites/:id/mail-report` | admin | Read / set `{schedule, recipients}` for the site's email reports (`off`, `weekly`, `monthly`, `both`) |
| DELETE | `/api/v1/sites/:id/shares/:sid` | admin | Revoke a share link |
| GET | `/api/v1/sites/:id/live` | admin | Last 5 minutes by country and top live pages, per-minute visitors for the last 30 minutes |
| GET | `/api/v1/sites/:id/favicon` | admin | The stored site icon |
| POST | `/api/v1/sites/:id/refresh-favicon` | admin | Refetch it now |
| GET | `/api/v1/favicon?host=` | admin | A cached referrer icon |
| POST | `/api/v1/rollup` | admin | Flush the queue and rebuild today's rollups now |
| GET | `/api/v1/status` | admin | Counts, database size, uptime, ingest stats |
| GET/PATCH | `/api/v1/settings` | admin | `accent`, `title`, `mcp_enabled`, `retention_days`, `first_weekday` (0 = Sunday) |
| PATCH | `/api/v1/auth/me` | signed-in user | Set your own `first_weekday` (0 = Sunday … 6 = Saturday), or `null` to follow the system default; returns the auth state with the effective, system and own values |
| GET/POST | `/api/v1/tokens` | signed-in user | List your own / mint `{name}` for your account (returns `secret` once); `?all=1` lists every user's tokens (admins only) |
| DELETE | `/api/v1/tokens/:id` | owner or admin | Revoke (someone else's token reads as not found) |
| GET/POST | `/api/v1/keys` | admin | List / mint `{name, scopes?}` full-access keys (returns `secret` once) |
| POST | `/api/v1/keys/:id/rotate` | admin | Replace a key's secret in place (returns `secret` once) |
| DELETE | `/api/v1/keys/:id` | admin | Revoke |
| GET/POST | `/api/v1/users` | admin | List / create `{username, password, role}` accounts |
| PATCH/DELETE | `/api/v1/users/:uid` | admin | Change role/password, delete |
| GET/POST | `/api/v1/teams` | admin | List / create teams |
| PATCH/DELETE | `/api/v1/teams/:tid` | admin | Rename / delete a team |
| GET/POST | `/api/v1/teams/:tid/members` | admin | List / add `{user_id, role}` members |
| DELETE | `/api/v1/teams/:tid/members/:uid` | admin | Remove a member |
| POST | `/api/v1/auth/2fa/verify` | none | Redeem a login challenge `{token, code}` |
| GET/POST | `/api/v1/auth/2fa/status` etc. | admin | TOTP setup, confirm, disable for your own account |
| GET | `/api/v1/export` | admin | Every site and daily rollup as one JSON file |
| POST | `/api/v1/imports/preview` | admin | Dry-run multipart `file`, `site_id`, `format`: counts, date range and sample |
| POST | `/api/v1/imports` | admin | Start a background import with the same multipart fields; returns job (202) |
| GET | `/api/v1/imports` | admin | Recent import jobs with progress counters |
| GET | `/api/v1/imports/:id` | admin | One import job's status and progress |
| GET | `/api/v1/geoip` | admin | GeoIP status: effective mode/source, edition, build date, size, sync state |
| PUT | `/api/v1/geoip` | admin | Set `{mode?, source?, maxmind_key?}` (`off`/`country`/`city`, `dbip`/`maxmind`) |
| POST | `/api/v1/geoip/refresh` | admin | Download the database now; keeps the old one on failure |
| POST | `/api/v1/geoip/upload` | admin | Upload an `.mmdb` file (multipart `file`, up to 300 MB) |
| DELETE | `/api/v1/geoip/data` | admin | Delete the stored database, keep the settings |
| GET | `/api/v1/openapi.json` | none | This API as an OpenAPI 3.0 document |
| GET | `/api/v1/sites/:id/google` | admin | Search Console connection status |
| GET | `/api/v1/sites/:id/google/connect` | admin | Start the Google OAuth flow (302s to Google) |
| PATCH/DELETE | `/api/v1/sites/:id/google` | admin | Pick the property / disconnect (revokes grant, deletes terms) |
| POST | `/api/v1/sites/:id/google/sync` | admin | Pull Search Console data now |
| GET | `/api/v1/sites/:id/search-terms?range=` | admin | Google search terms with clicks, impressions, position |
| GET/PUT/DELETE | `/api/v1/sites/:id/polar` | admin | Polar status / connect `{access_token?, server?, product_ids?, webhook_secret?}` / disconnect |
| POST | `/api/v1/sites/:id/polar/sync` | admin | Reconcile Polar orders now |
| GET | `/api/v1/sites/:id/revenue?range=` | admin | Polar revenue: totals, series, breakdowns |
| GET | `/sites/:id/goals` (?range= evaluates) | admin | List/create goals; `GET /goals/{gid}/stats`, `PUT/DELETE /goals/{gid}` |
| GET | `/sites/:id/anomalies?window=daily\|hourly` | admin | Anomaly detections vs previous weeks |
| GET | `/api/v1/sites/:id/people?q=&sort=` | admin | Identified users from the behavior rollups (`sort=recent\|active\|newest\|longest`) |
| GET | `/api/v1/sites/:id/person?distinct_id=` | admin | One identified user's profile: rollup totals, recent raw activity with props, goal hits |
| GET | `/api/v1/sites/:id/cohorts` | admin | Weekly cohort retention for identified users |
| POST | `/sites/:id/anomalies/check` | admin (leader) | Run anomaly alert rules now (409 when not leader) |
| GET/POST | `/sites/:id/grants` · DELETE `/sites/:id/grants/:uid` | site admin | Per-site user permissions (read/write/admin) |
| GET | `/api/v1/auth/providers` | none | Enabled login providers (OIDC/passkeys) for the login page |
| POST | `/api/v1/auth/webauthn/login/begin\|finish` | none | Passkey sign-in ceremony |
| POST/GET/DELETE | `/api/v1/auth/webauthn/register/*`, `/credentials` | admin | Manage my passkeys |
| GET/POST | `/api/v1/auth/oidc/login\|callback` | none | OIDC SSO (redirect flow) |
| GET/DELETE | `/api/v1/auth/sessions` · POST `.../revoke-all` | admin | My sessions: list, revoke |
| GET | `/api/v1/permissions` | admin | My effective permissions + site grants |
| GET | `/api/v1/audit` | admin | Audit log (mutating admin calls) |
| GET | `/badge/{slug}.svg\|json` | none | Public visitor badge (aggregate counts; per-site opt-out) |
| GET | `/healthz` · `/readyz` · `/health` | none | Liveness / readiness / legacy health |
| GET | `/metrics` | metrics token/admin/metrics key | Prometheus text metrics |
| POST | `/mcp` | token or admin | Read-only [MCP](#mcp-for-ai-agents) endpoint |

**Admin auth.** Set `UMAGO_ADMIN_USER` and `UMAGO_ADMIN_PASSWORD` and the UI shows a sign-in screen; that login becomes the first admin account, with TOTP two-factor available in Settings. Admin endpoints then need the session cookie it sets (`POST /api/v1/auth/login`, plus `POST /api/v1/auth/2fa/verify` for 2FA accounts) or HTTP Basic credentials (`curl -u user:pass …`, unavailable to 2FA accounts). Sessions last 30 days, survive restarts, and are invalidated when the password changes. Leave both unset and the server refuses to start; set `UMAGO_ALLOW_OPEN=true` to explicitly run open, only behind your own proxy, Tailscale or VPN.

**MCP tokens** (`umago_tok_…`) are minted per user in My profile, stored as hashes, and accepted for `/mcp` and every `GET` admin endpoint. They get `403 read_only` on anything that writes. **API keys** (`umago_key_…`) are full-access REST credentials: they may write, honour a `read` scope that limits them to `GET`, and rotate in place — but they are not accepted at `/mcp`; use an MCP token for AI agents.

## Configuration

| Variable | Default | Notes |
| --- | --- | --- |
| `UMAGO_PORT` | `8080` | |
| `UMAGO_DATABASE_PATH` | `/data/umago.db` | SQLite file (WAL mode, migrations applied on start). Ignored when `UMAGO_DATABASE_URL` is set |
| `UMAGO_DATABASE_URL` | | Postgres DSN, e.g. `postgres://user:pass@host:5432/umago?sslmode=disable`. When set, Postgres is used instead of SQLite |
| `UMAGO_RETENTION_DAYS` | `7` | Days of raw events to keep, minimum 2. When set it pins the value; leave unset to manage it from Settings. Rollups are kept for 365 days by default, configurable in Settings (30-3650 days) |
| `UMAGO_PROPS_MAX_BYTES` | `8192` | Cap on the JSON property payload of one hit; larger payloads are dropped whole. 1 to 65536 |
| `UMAGO_PROPS_ALLOWED_KEYS` | | Comma-separated dotted property paths to keep, e.g. `plan,meta.src`. An entry keeps its subtree (`meta` allows `meta.*`). Unset = all keys |
| `UMAGO_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error`. JSON logs on stdout |
| `UMAGO_TRUST_PROXY` | `true` | Read the client IP from `X-Forwarded-For` / `X-Real-IP`. Keep it on behind a reverse proxy; set `false` when the server is reachable directly, otherwise clients can spoof their IP |
| `UMAGO_ADMIN_USER` | | Dashboard username; set together with the password |
| `UMAGO_ADMIN_PASSWORD` | | 8+ characters, not a well-known default. Without a login, set `UMAGO_ALLOW_OPEN=true` |
| `UMAGO_SECURE_COOKIES` | | Forces the session cookie's `Secure` flag (`true`/`false`). Unset = Secure only over HTTPS (TLS or `X-Forwarded-Proto`) |
| `UMAGO_MCP_TOKEN` | | Optional fixed bearer token for the [MCP endpoint](#mcp-for-ai-agents); 16+ characters. Tokens minted in Settings work without it |
| `UMAGO_GOOGLE_CLIENT_ID` | | OAuth client for [Google Search Console](#google-search-terms); set together with the secret |
| `UMAGO_GOOGLE_CLIENT_SECRET` | | |
| `UMAGO_ENCRYPTION_KEY` | | 32-byte key (base64 or 64 hex characters, e.g. `openssl rand -base64 32`) that encrypts stored secrets at rest. Required before storing Google/Polar/notification/MaxMind secrets — writes are refused without it; losing the key means reconnecting those integrations |
| `UMAGO_SCRIPT_NAMES` | `umago.js` | Comma-separated top-level `.js` aliases the snippet is served from (e.g. `a.min.js,b.js`). First entry is canonical; every alias serves identical bytes and derives `/api/v1/collect` from its own URL |
| `UMAGO_GEOIP_PATH` | | `.mmdb` file on disk, winning over the database stored from Settings. Either way lookups stay off unless the mode enables them |
| `UMAGO_GEOIP_MODE` | `off` | Pins location detail to `off`, `country` or `city`; overrides Settings |
| `UMAGO_GEOIP_SOURCE` | `dbip` | Pins the vendor to `dbip` or `maxmind`; overrides Settings |
| `UMAGO_MAXMIND_LICENSE_KEY` | | GeoLite2 license key; wins over the stored key |
| `UMAGO_SMTP_HOST` | | SMTP relay for [email reports](#email-reports). Host and from must both be set; unset disables delivery |
| `UMAGO_SMTP_PORT` | `587` | SMTP relay port |
| `UMAGO_SMTP_USER` | | SMTP login; leave blank for an open relay |
| `UMAGO_SMTP_PASSWORD` | | SMTP password |
| `UMAGO_SMTP_FROM` | | From address on report emails |
| `UMAGO_SMTP_TLS` | `starttls` | `none` (trusted local relay only), `starttls` or `tls` (implicit TLS) |
| `UMAGO_REPORT_TIMEZONE` | `UTC` | IANA zone that decides when weekly (Monday) and monthly (1st) reports are due and bounds their periods |
| `UMAGO_NOTIFICATIONS_ALLOW_PRIVATE_TARGETS` | `false` | Allow notification webhooks to target loopback, private or link-local addresses (for a local relay or proxy) |
| `UMAGO_ALLOW_OPEN` | `false` | Required to run with no admin login at all. Without it (and without admin credentials) the server refuses to start |
| `UMAGO_METRICS_TOKEN` | | Bearer token gating `GET /metrics` (16+ characters). Empty disables token access; admin sessions and `metrics`-scoped keys still work |
| `UMAGO_INSTANCE_ID` | random | Replica name recorded in the leader lease and `/readyz` |
| `UMAGO_LEADER_ELECTION` | Postgres: `true`, SQLite: `false` | Run the single-leader lease for background work (multi-instance) |
| `UMAGO_BASE_URL` | | Public origin, e.g. `https://umago.example.com`; pins OIDC redirect and passkey origin when proxy headers are untrusted |
| `UMAGO_WEBAUTHN_RP_ID` / `UMAGO_WEBAUTHN_ORIGINS` | request host/origin | Passkey relying-party id and allowed origins (comma-separated) |
| `UMAGO_OIDC_ISSUER_URL` + `UMAGO_OIDC_CLIENT_ID` + `UMAGO_OIDC_CLIENT_SECRET` | | OIDC SSO for dashboard login (all three together); redirect URI is `<base>/api/v1/auth/oidc/callback` |
| `UMAGO_OIDC_DEFAULT_ROLE` / `UMAGO_OIDC_AUTO_CREATE_USER` / `UMAGO_OIDC_GROUP_CLAIM` | `viewer` / `true` / `groups` | Role for new SSO users, whether to auto-create accounts, and the groups claim |
| `UMAGO_OIDC_ADMIN_GROUPS` / `UMAGO_OIDC_MEMBER_GROUPS` / `UMAGO_OIDC_SYNC_TEAMS` | | Comma-separated IdP groups mapped to admin/member roles; sync same-named team memberships |

Umago reads the client IP from `X-Forwarded-For` (or `X-Real-IP`), which Traefik and most proxies set, unless `UMAGO_TRUST_PROXY=false`. The IP is only ever hashed.

## Google search terms

Google strips the query from the referrer, so the only way to see which searches bring people in is the Search Console API. Each site's settings panel has a **Connect Google Search Console** button once an OAuth client is configured. Umago pulls the last 16 months on connect and refreshes once a day; the dashboard gets a **Search terms** card and the MCP server a `search_terms` tool. Google's data trails by two to three days.

1. In [Google Cloud](https://console.cloud.google.com/apis/credentials), create a project, enable the **Google Search Console API**, and create an **OAuth client ID** of type *Web application*.
2. Add the redirect URI shown in the site's settings panel, `https://umago.example.com/api/v1/google/callback`. It must match exactly.
3. Set `UMAGO_GOOGLE_CLIENT_ID` and `UMAGO_GOOGLE_CLIENT_SECRET` and restart.
4. On the OAuth consent screen, add your Google account as a test user, or publish the app. While the app is in *Testing*, Google expires the grant after seven days and Umago shows **Reconnect Google**; publishing removes that limit (no verification needed for your own use, you just click through an "unverified app" warning once).
5. Open a site, **Settings**, **Connect Google Search Console**. Umago picks the property matching the domain, preferring a domain property (`sc-domain:`) over URL-prefix ones, and asks you to choose if none matches.

Only the `webmasters.readonly`, `openid` and `email` scopes are requested. The refresh token is stored in the database, encrypted with AES-256-GCM when `UMAGO_ENCRYPTION_KEY` is set (legacy plaintext rows are encrypted on the next start); disconnecting revokes it with Google and deletes the stored terms.

## Filtering

Click any row in Pages, Sources, Locations, Devices or Events to narrow the whole dashboard to the visitors who matched it: the chart, the totals and every other card. Filters stack, sit in the URL so they can be shared, and clear with one click. Because filtered views are built from raw events rather than rollups, they only reach back as far as raw events are kept: with the default 7 days, a 30d range under a filter shows the last week and says so. Raise retention in Settings if you want to filter longer ranges.

**Saved segments** turn the current filters into a named view you can apply again. Choose **Save current view** in the dashboard's Segments bar, give it a name, and keep it personal (just you) or site-wide (everyone with access to the site). Conditions use `is`, `is not`, `contains` or `does not contain`, and a condition can hold several values as alternatives. Segments are listed, edited, applied and deleted from the same bar. Applying one writes the complete filter definition into the URL, so the link is shareable and survives back/forward. The MCP `site_stats` and `breakdown` tools take the same operators through a `conditions` list while still accepting the original flat `filters` map.

## Revenue from Polar

If you sell through [Polar](https://polar.sh), each site can show revenue next to traffic, the way datafa.st does with Stripe. Open a site, **Settings**, **Polar**, and paste an organization access token (Polar dashboard, Settings, Developers; the `orders:read` scope is enough). Umago pulls two years of orders, then reconciles once a day. Add a webhook in Polar pointing at the URL shown in the panel, subscribed to the `order.*` events, and paste its secret so sales appear within seconds. If the organization sells several products, list the product ids that belong to this site so the others are ignored.

The dashboard gets revenue, orders and revenue per visitor tiles, revenue bars behind the traffic chart, and a **Revenue** card broken down by first-touch referrer, source, campaign, landing page, country and product. Revenue is the net amount after discounts and before tax, less refunds, in the currency you charge in. The MCP server gains a `revenue` tool.

### Attributing sales to a source

Polar only knows what your checkout tells it. Add `data-attribution` to the snippet and it remembers each visitor's first referrer and landing URL in their own browser (`localStorage`, never sent to Umago, no cookie):

```html
<script defer src="https://umago.example.com/umago.js" data-site="site_…" data-attribution></script>
```

When you create a Polar checkout, read `umago.attribution()` (it returns `{ r: referrer, l: landing URL, t: timestamp }` or `null`) and pass `attr_ref` and `attr_landing` in the checkout `metadata`. Umago normalises them with the same rules as page views, so "Revenue by source" agrees with "Sources". Orders placed before you wire this up count towards totals but show as unattributed.

## High availability, metrics and health

Umago runs as a set of replicas against one **Postgres** database (`docker-compose.ha.yml` starts two). Every replica serves the tracking snippet, collect/batch ingest and all reads — no sticky sessions are needed, because admin sessions, 2FA challenges and login throttling live in the database. A leader lease (`instance_leases`, renewed every 10s of a 30s TTL, advisory-locked migrations on boot) elects one replica to run rollups, pruning, email reports, Search Console/Polar syncs and rollup/anomaly alert checks; followers take over within one TTL if the leader dies. Each replica still writes its own ingested events. Set `UMAGO_LEADER_ELECTION=false` to force a single worker, and `UMAGO_INSTANCE_ID` to name a replica in logs. SQLite stays the single-instance option.

- **Health**: `GET /health` (legacy, database ping), `GET /healthz` (liveness — process up, never touches the DB), `GET /readyz` (readiness — database, ingest writer and free disk, plus `leader` and `instance` fields; followers report ready).
- **Metrics**: `GET /metrics` serves Prometheus text (`umago_http_requests_total{method,route,status}`, handler seconds, events written/dropped, ingest queue depth, rollup age, DB pool and size, disk-free, leader gauge, uptime). It is gated by `UMAGO_METRICS_TOKEN` (16+ chars, `Authorization: Bearer …`), an admin session, or an API key with the `metrics` scope; unconfigured it returns 404.
- **Fail-closed by default**: the server refuses to start without `UMAGO_ADMIN_USER`/`UMAGO_ADMIN_PASSWORD` unless you explicitly set `UMAGO_ALLOW_OPEN=true`, and refuses well-known default passwords (`change-me-please`, `password`, …). Storing Google, Polar, notification-webhook or MaxMind secrets requires `UMAGO_ENCRYPTION_KEY`; without it those writes are refused instead of stored in plaintext.
- **Audit log**: successful mutating admin calls are appended to `audit_events` (actor, action, target, site, redacted IP — never secret values). Admins read it at `GET /api/v1/audit`.

## Deploying with Coolify / Dokploy

Both compose samples work as Git-based applications. Pick `docker-compose.sqlite.yml` (bind mount `./data`, or swap it for a named volume since the image runs as uid 1000 and a root-owned bind mount blocks SQLite writes) or `docker-compose.postgres.yml` (named `pgdata` volume, no host files involved).

1. New application from your Git repository, Docker Compose build pack, compose path `docker-compose.sqlite.yml` or `docker-compose.postgres.yml`.
2. Set `UMAGO_ADMIN_USER` and `UMAGO_ADMIN_PASSWORD` (at least 8 characters) in the platform's environment variables. For Postgres also set `POSTGRES_PASSWORD`.
3. Add your domain with HTTPS pointing at port `8080`. For Postgres the `postgres` service needs no domain; it stays on the internal network.
4. Deploy, open the domain, and sign in. Use `https://umago.example.com/umago.js` in your tracking snippet.

`UMAGO_LOG_LEVEL` defaults to `info`. Leave `UMAGO_RETENTION_DAYS` empty to use the dashboard's saved retention setting (7 days initially); setting it explicitly overrides the dashboard. `UMAGO_MCP_TOKEN` is optional and must be at least 16 characters when set. For Google Search Console, set both `UMAGO_GOOGLE_CLIENT_ID` and `UMAGO_GOOGLE_CLIENT_SECRET`, using `https://umago.example.com/api/v1/google/callback` as the OAuth redirect URI. `UMAGO_ENCRYPTION_KEY` is required before Umago will store Google, Polar, notification-webhook or MaxMind secrets at rest.

The existing Dockerfile supplies the `/health` check. Keep the data volume (`./data` or `pgdata`) when redeploying to preserve analytics.

## Footprint

The image is about 30 MB and idles at under 10 MB of memory. Storage is dominated by rollups: one row per site per day per breakdown key, so a site with a hundred pages and a dozen referrers adds a few hundred rows a day. Raw events are the only thing that grows with traffic, and they are pruned.

## Privacy

Umago is designed to avoid personal data rather than to manage it:

- No cookies, no fingerprinting, no cross-day tracking. A visitor is
  `sha256(daily salt + site + IP + user agent)`, truncated to 16 hex
  characters. The salt rotates every UTC day, so nobody can be followed from
  one day to the next. IPs are only ever hashed, never stored.
- `DNT: 1` is honoured by the server, and the snippet supports
  `data-do-not-track`. Known bots, `navigator.webdriver` clients and
  off-domain hosts are dropped.
- No third-party services at runtime: favicons are fetched by Umago itself
  through an SSRF guard, the world map ships its own outlines, and brand
  icons are bundled. The dashboard makes no calls to Google or a CDN.
- Location defaults to proxy country headers plus browser time zone only
  (regions are the city part of the time zone). IP-based GeoIP is off by
  default and opt-in via Settings → Location.
- The only browser storage Umago ever uses is opt-in first-touch attribution
  (`data-attribution`): referrer and landing URL stay in the visitor's own
  `localStorage` and are never sent to Umago. They only reach your server if
  you read `umago.attribution()` and pass it into a Polar checkout.
- Data stays where you put it (SQLite file or your Postgres). Raw events are
  pruned after the retention window (2–90 days, 7 by default); daily and
  hourly rollups are kept for 365 days by default (30-3650 days in Settings). You can export everything
  (Settings → Data) or wipe a site (site Settings → data reset).

Operator note: put Umago behind HTTPS, make sure your proxy overwrites
`X-Forwarded-For` rather than appending to it, and add your own privacy
policy / DPA wording for your sites. Umago cannot do that part for you.

## Development

```bash
cd server && UMAGO_DATABASE_PATH=./data/umago.db go run ./cmd/umago   # API on :8080
cd server/web && bun install && bun run dev                           # UI on :5173, proxies /api
cd server && go test ./...                                            # Go tests
cd server/web && bun run check && bun run test                        # web checks + tests
```

Requires Go 1.27 and Bun 1.4. Both database drivers are pure Go, so `CGO_ENABLED=0` builds work everywhere. The Go tests cover ingest through rollup to stats with a fixed clock, day-scoped hashing, the user-agent table, timezone mapping, the SSRF guard, favicon parsing, annotation CRUD, comparison range math and minute buckets with a fixed clock, the MCP tools over a real client, tokens and settings, and import mapping for all four source formats with synthetic fixtures (including replay, ZIP and row caps).

## Contributing

Security reports go through [SECURITY.md](SECURITY.md).

## Licence

MIT. See [LICENSE](LICENSE).

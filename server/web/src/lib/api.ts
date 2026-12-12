// Thin typed client for the Umago API.

export type Range = '90m' | '24h' | '48h' | '7d' | '30d' | '90d' | '180d' | 'custom'
export const RANGES: Exclude<Range, 'custom'>[] = ['90m', '24h', '48h', '7d', '30d', '90d', '180d']
/** prev keeps the old overlay; week aligns weekdays, year is year-over-year. */
export type CompareMode = 'prev' | 'week' | 'year' | 'custom'
export const DEFAULT_RANGE: Range = '7d'
export const isRange = (v: string): v is Range => (RANGES as string[]).includes(v) || v === 'custom'

export interface Point {
  t: string
  pageviews: number
  visitors: number
}

export interface Row {
  key: string
  pageviews: number
  visitors: number
}

interface Totals {
  pageviews: number
  visitors: number
  visits?: number
  bounces?: number
  duration?: number
}

export type Dim =
  | 'page' | 'ref' | 'entry' | 'exit' | 'channel' | 'country' | 'region' | 'language'
  | 'device' | 'browser' | 'os' | 'title' | 'hostname' | 'tag' | 'event'
  | 'utm_source' | 'utm_medium' | 'utm_campaign' | 'utm_content' | 'utm_term'
  | 'gclid' | 'fbclid' | 'msclkid' | 'ttclid' | 'li_fat_id' | 'twclid'
  | 'distinct_id'

/** Every dimension, in the server's canonical order (rollup.Dims). */
export const DIMS: Dim[] = [
  'page', 'ref', 'entry', 'exit', 'channel', 'country', 'region', 'language',
  'device', 'browser', 'os', 'title', 'hostname', 'tag', 'event',
  'utm_source', 'utm_medium', 'utm_campaign', 'utm_content', 'utm_term',
  'gclid', 'fbclid', 'msclkid', 'ttclid', 'li_fat_id', 'twclid',
  'distinct_id',
]

export interface Marker {
  t: string
  ref: string
  visitors: number
}

/** Dimension to key. An empty value is a real filter (direct, unknown). */
export type Filters = Partial<Record<Dim, string>>

export function filterQuery(filters: Filters): string {
  const q = new URLSearchParams()
  for (const [dim, key] of Object.entries(filters)) if (key !== undefined) q.set(dim, key)
  const s = q.toString()
  return s ? '&' + s : ''
}

/** Operators a saved segment can apply to a dimension. */
export type Operator = 'is' | 'is_not' | 'contains' | 'not_contains'
export const OPERATORS: { value: Operator; label: string }[] = [
  { value: 'is', label: 'is' },
  { value: 'is_not', label: 'is not' },
  { value: 'contains', label: 'contains' },
  { value: 'not_contains', label: 'does not contain' },
]

/** One filter clause: values are alternatives, clauses combine with AND. */
export interface Condition {
  dim: Dim
  op: Operator
  values: string[]
}

export interface Segment {
  id: string
  site_id: string
  name: string
  scope: 'user' | 'site'
  user_id?: string
  conditions: Condition[]
  created_at: string
  updated_at: string
}

/** Advanced filters travel in one JSON parameter so shareable URLs keep operators and multiple values. */
export function conditionQuery(conditions: Condition[]): string {
  if (!conditions.length) return ''
  return '&f=' + encodeURIComponent(JSON.stringify(conditions))
}

export function conditionsFromURL(search: string, dims: Dim[]): Condition[] {
  const q = new URLSearchParams(search)
  const raw = q.get('f')
  if (raw) {
    try {
      const parsed = JSON.parse(raw) as Condition[]
      // Validate the whole clause shape, not just dim/values: a crafted
      // link with a bogus op or non-string values must degrade to the
      // flat parameters, not render a broken filter state.
      const ops: Operator[] = ['is', 'is_not', 'contains', 'not_contains']
      if (Array.isArray(parsed))
        return parsed.filter(
          (c) =>
            dims.includes(c?.dim) &&
            ops.includes(c?.op) &&
            Array.isArray(c.values) &&
            c.values.length > 0 &&
            c.values.every((v) => typeof v === 'string'),
        )
    } catch {
      // A broken parameter falls back to the flat links below.
    }
  }
  return dims.filter((d) => q.has(d)).map((dim) => ({ dim, op: 'is' as Operator, values: [q.get(dim) ?? ''] }))
}

/** Flat projection for highlighting a single selected row in a breakdown. */
export function flatFilters(conditions: Condition[]): Filters {
  const out: Filters = {}
  for (const c of conditions) if (c.op === 'is' && c.values.length === 1) out[c.dim] = c.values[0]
  return out
}

export interface Summary {
  range: Range
  from: string
  to: string
  bucket: 'minute' | 'hour' | 'day'
  totals: Totals
  previous: Totals
  series: Point[]
  markers: Marker[]
  breakdowns: Record<Dim, Row[]>
  filters?: Filters
  truncated?: boolean
  previous_unavailable?: boolean
  retention_days?: number
  compare_kind?: CompareMode
  compare_from?: string
  compare_to?: string
  prev_series?: Point[]
  prev_breakdowns?: Record<Dim, Row[]>
  visitors_change?: Change
  pageviews_change?: Change
  fidelity?: Fidelity
}

/** Honesty-aware comparison vs the previous window (stats.Change). */
export interface Change {
  pct: number | null
  low_pct?: number | null
  high_pct?: number | null
  current: number
  base: number
  reliable: boolean
  significant: boolean
}

/** Where a Summary's numbers came from (stats.Fidelity). */
export interface Fidelity {
  source: 'rollup' | 'raw' | string
  visitor_metric: string
  truncated?: boolean
  folded_other_pct?: number
}

/** One identified user (people.PersonRow). */
export interface PersonRow {
  distinct_id: string
  first_seen: string
  last_seen: string
  active_days: number
  pageviews: number
  events: number
  visits: number
}

/** Full identified-user profile (people.Profile). */
export interface PersonProfile extends PersonRow {
  recent_events: {
    ts: string
    kind: string
    name?: string
    path?: string
    country?: string
    browser?: string
    props?: { key: string; value: string }[]
  }[]
  goal_hits: { goal_id: string; goal_name: string; conversions: number }[]
}

/** Weekly cohort retention report (people.CohortReport). */
export interface CohortReport {
  cohorts: {
    week: string
    users: number
    reliable: boolean
    active_days_avg: number
    pageviews_per_user: number
    events_per_user: number
    retention: { week_offset: number; active_users: number; rate: number; observable: boolean }[]
  }[]
  identified_users: number
  identified_pageviews_share: number
  truncated?: boolean
}

/** A note pinned to a moment on the chart. */
export interface Annotation {
  id: string
  site_id: string
  ts: string
  text: string
  /** #RGB / #RRGGBB, or '' to use the theme accent. */
  color: string
  created_at: string
  updated_at: string
}

export interface Live {
  total: number
  countries: Row[]
  recent: { at: string; country: string; path: string }[]
  /** Top pages right now (last 5 minutes), most pageviews first. */
  pages: Row[]
  minutes: number[] // distinct visitors per minute, last 30, oldest first
  total_30m: number
}

interface SiteCard {
  visitors: number
  previous: number
  pageviews: number
  visits?: number
  spark: Point[]
}

/** Index rollup: every visible site over the last 7 days and the 7 before. */
export interface AllSites {
  from: string
  to: string
  totals: Totals
  previous: Totals
}

/** One weekday/hour bucket of the activity heatmap. */
export interface ActivityCell {
  weekday: number // 0 = Sunday
  hour: number // UTC, 0-23
  visitors: number
  pageviews: number
}

export interface Activity {
  range: string
  from: string
  to: string
  days: string[]
  /** 7*24 cells, weekday-major: index = weekday * 24 + hour. */
  cells: ActivityCell[]
  total_visitors: number
  total_pageviews: number
  peak_visitors: number
  peak_weekday?: string
  peak_hour: number
}

export interface Site {
  id: string
  name: string
  domain: string
  home_country: string
  /** Overrides the account-wide accent on this site's dashboard; '' follows it. */
  accent: string
  /** Range this site's dashboard opens on; '' uses DEFAULT_RANGE. */
  default_range: string
  /** Team owning the site; '' is visible to everyone signed in. */
  owner_team_id: string
  badge_enabled: boolean
  has_favicon: boolean
  position: number
  created_at: string
  updated_at: string
  card: SiteCard
  live: number
}

export interface MailReport {
  /** off ('') | weekly | monthly | both. */
  schedule: string
  /** Comma-separated recipients. */
  recipients: string
  smtp_configured: boolean
  timezone: string
  last_sent: Record<string, string>
}

export interface AuthState {
  auth_required: boolean
  authenticated: boolean
  username?: string
  user_id?: string
  role?: string
  requires_2fa?: boolean
  challenge?: string
  /** Effective first day of the week (0 = Sunday): the user's own pref when set, else the system default. */
  first_weekday?: number
  /** System-wide default first day of the week (0 = Sunday). */
  first_weekday_system?: number
  /** The signed-in user's own override, or null when following the system default. */
  first_weekday_user?: number | null
}

export interface Status {
  version: string
  sites: number
  raw_events: number
  daily_rows: number
  db_bytes: number
  geoip_bytes: number
  uptime_seconds: number
  written: number
  dropped: number
  admin_auth: boolean
  env_token_set: boolean
}

export interface GeneralSettings {
  accent: string
  title: string
  mcp_enabled: boolean
  retention_days: number
  retention_from_env: boolean
  rollup_retention_days: number
  /** System-wide first day of the week (0 = Sunday); users may override it in My profile. */
  first_weekday: number
}

export interface Token {
  id: string
  name: string
  prefix: string
  // Owner account; absent on legacy tokens minted before per-user
  // ownership. username is the owner's display name when known.
  user_id?: string
  username?: string
  created_at: string
  last_used_at?: string
}

interface GoogleConnection {
  site_id: string
  property: string
  email: string
  connected_at: string
  synced_at: string
  sync_error: string
}

export interface GoogleStatus {
  configured: boolean
  connected: boolean
  connection?: GoogleConnection
  available_properties?: string[]
  needs_reconnect: boolean
  latest_day?: string
}

export interface SearchTerm {
  query: string
  clicks: number
  impressions: number
  position: number
}

interface PolarConnection {
  site_id: string
  server: string
  product_ids: string
  has_webhook_secret: boolean
  connected_at: string
  synced_at: string
  sync_error: string
}

export interface PolarStatus {
  connected: boolean
  connection?: PolarConnection
  webhook_url: string
  orders: number
}

interface RevenuePoint {
  t: string
  revenue: number // minor units
  orders: number
}

interface RevenueTotals {
  revenue: number
  orders: number
}

interface RevenueRow {
  key: string
  revenue: number
  orders: number
}

export type RevenueDim = 'ref' | 'source' | 'campaign' | 'landing' | 'country' | 'product'

export interface Revenue {
  range: Range
  currency: string
  totals: RevenueTotals
  previous: RevenueTotals
  series: RevenuePoint[]
  breakdowns: Record<RevenueDim, RevenueRow[]>
}

export interface FunnelStep {
  type: 'page' | 'event'
  value: string
}

export interface Funnel {
  id: string
  site_id: string
  name: string
  steps: FunnelStep[]
  created_at: string
  updated_at: string
}

interface FunnelStepResult {
  step: FunnelStep
  visitors: number
  rate: number
  drop: number
}

export interface FunnelResult {
  steps: FunnelStepResult[]
  truncated?: boolean
  conversion: number
  conversion_low?: number
  conversion_high?: number
}

interface JourneyPath {
  pages: string[]
  visits: number
  rate: number
}

interface JourneyStepPage {
  page: string
  visits: number
}

interface JourneyTransition {
  step: number
  from: string
  to: string
  visits: number
}

export interface JourneyReport {
  steps: number
  visits: number
  paths: JourneyPath[]
  step_pages: JourneyStepPage[][]
  transitions: JourneyTransition[]
  truncated?: boolean
}

export interface VisitRow {
  visit_id: string
  started: string
  duration_secs: number
  pageviews: number
  events: number
  entry: string
  exit: string
  country: string
  browser: string
  device: string
}

export interface VitalStats {
  count: number
  p50: number
  p75: number
  p95: number
}

export interface VitalsReport {
  lcp: VitalStats
  inp: VitalStats
  cls: VitalStats
  fcp: VitalStats
  ttfb: VitalStats
  paths: { path: string; count: number; p75: number }[]
}

export interface EventKey {
  key: string
  events: number
}

export interface EventValue {
  value: string
  count: number
}

export interface Link {
  id: string
  site_id: string
  slug: string
  name: string
  url: string
  kind: string
  created_at: string
  created_by: string
  clicks: number
}

export type NotificationChannel = 'slack' | 'mattermost' | 'telegram' | 'webhook'

/** Secrets are never returned: only presence flags, a host-only hint and a hash marker. */
export interface NotificationRule {
  id: string
  site_id: string
  site_name: string
  name: string
  channel: NotificationChannel
  enabled: boolean
  url_set: boolean
  token_set: boolean
  url_hint: string
  target_hash: string
  chat_id: string
  trigger: 'event' | 'traffic' | 'anomaly'
  event_name: string
  props: Record<string, string>
  window: 'hourly' | 'daily'
  metric: 'pageviews' | 'visitors'
  mode: 'threshold' | 'spike' | 'anomaly_up' | 'anomaly_down' | 'anomaly_both'
  threshold: number
  spike_percent: number
  template: string
  dim?: string
  dim_key?: string
  direction?: 'up' | 'down' | 'both'
  last_fired: string
  created_at: string
}

export interface NotificationInput {
  name?: string
  channel: NotificationChannel
  enabled?: boolean
  url?: string
  token?: string
  chat_id?: string
  trigger: 'event' | 'traffic' | 'anomaly'
  event_name?: string
  props?: Record<string, string>
  window?: 'hourly' | 'daily'
  metric?: 'pageviews' | 'visitors'
  mode?: 'threshold' | 'spike' | 'anomaly_up' | 'anomaly_down' | 'anomaly_both'
  threshold?: number
  spike_percent?: number
  template?: string
  dim?: string
  dim_key?: string
  direction?: 'up' | 'down' | 'both'
}

export interface User {
  id: string
  username: string
  email?: string
  role: string
  totp_enabled: boolean
  disabled?: boolean
  last_login_at?: string
  created_at: string
  /** Own first day of the week (0 = Sunday); absent = follow the system default. */
  first_weekday?: number
}

export interface Goal {
  id: string
  site_id: string
  name: string
  type: 'event' | 'page'
  event_name: string
  path: string
  enabled: boolean
  position: number
  created_at: string
  updated_at: string
}

export interface GoalResult {
  goal: Goal
  conversions: number
  visitors: number
  conversion_rate: number
  rate_low?: number
  rate_high?: number
  reliable?: boolean
  truncated?: boolean
  prop_key?: string
  prop_breakdown?: { value: string; count: number; visitors: number; users: number }[]
}

export interface Detection {
  site_id: string
  metric: string
  dim: string
  dim_key: string
  period: string
  actual: number
  expected: number
  median: number
  deviation_percent: number
  direction: string
  samples: number
  at: string
}

export interface Grant {
  site_id: string
  user_id: string
  username?: string
  role: 'read' | 'write' | 'admin'
  created_at: string
  created_by?: string
}

export interface PasskeyCredential {
  id: string
  credential_id: string
  name: string
  transports?: string[]
  sign_count: number
  created_at: string
  last_used_at?: string
}

export interface SessionInfo {
  id: string
  user_id: string
  kind: string
  ip?: string
  user_agent?: string
  browser?: string
  os?: string
  device?: string
  created_at: string
  expires_at: string
  current?: boolean
}

export interface AuthProviders {
  auth_required: boolean
  oidc: { enabled: boolean }
  webauthn: { enabled: boolean }
}

export interface Team {
  id: string
  name: string
  created_at: string
}

export interface Member {
  team_id: string
  user_id: string
  username: string
  role: string
}

export interface APIKey {
  id: string
  name: string
  prefix: string
  scopes: string
  expires_at?: string
  created_at: string
  last_used_at?: string
  rotated_at?: string
}

export interface Share {
  id: string
  site_id: string
  slug: string
  created_at: string
  created_by: string
  password_protected: boolean
  segment_id?: string
  segment_name?: string
}

export interface ShareInput {
  password?: string
  clear_password?: boolean
  segment_id?: string
  clear_segment?: boolean
}

export interface GeoIPStatus {
  mode: 'off' | 'country' | 'city'
  mode_from_env: boolean
  source: 'dbip' | 'maxmind'
  source_from_env: boolean
  has_maxmind_key: boolean
  key_from_env: boolean
  edition: string
  build_date: string
  size_bytes: number
  has_data: boolean
  sync_error: string
  synced_at: string
  file_path: string
}

// Data import: export files are previewed, then imported by a background job.
export type ImportFormat = 'umami' | 'plausible' | 'simpleanalytics' | 'goatcounter'
export const IMPORT_FORMATS: { id: ImportFormat; label: string }[] = [
  { id: 'umami', label: 'Umami' },
  { id: 'plausible', label: 'Plausible' },
  { id: 'simpleanalytics', label: 'SimpleAnalytics' },
  { id: 'goatcounter', label: 'GoatCounter' },
]

interface ImportPreviewRow {
  at: string
  kind: string
  name: string
  path: string
  host: string
  title: string
  country: string
  visitor: string
}

export interface ImportPreview {
  site_id: string
  format: string
  format_label: string
  filename: string
  fingerprint: string
  rows: number
  events: number
  skipped: number
  truncated: boolean
  duplicate: boolean
  sample: ImportPreviewRow[]
  from: string
  to: string
}

export interface ImportJob {
  id: string
  site_id: string
  format: string
  filename: string
  fingerprint: string
  status: 'queued' | 'running' | 'complete' | 'failed'
  rows_total: number
  rows_processed: number
  events_inserted: number
  events_duplicate: number
  rows_skipped: number
  error: string
  created_at: string
  updated_at: string
  finished_at: string
}

class ApiError extends Error {
  constructor(
    public status: number,
    public code: string,
    message: string,
  ) {
    super(message)
  }
}

let onLoginRequired: (() => void) | null = null
export function setLoginHandler(fn: (() => void) | null) {
  onLoginRequired = fn
}

/** Shared response handling: JSON body, 204, and the login-required hook. */
async function parseResponse<T>(res: Response): Promise<T> {
  if (res.status === 204) return undefined as T
  const text = await res.text()
  let parsed: any = null
  try {
    parsed = text ? JSON.parse(text) : null
  } catch {
    parsed = null
  }
  if (!res.ok) {
    if (res.status === 401 && parsed?.error === 'login_required') onLoginRequired?.()
    throw new ApiError(res.status, parsed?.error ?? 'error', parsed?.message ?? `Request failed (${res.status})`)
  }
  return parsed as T
}

async function uploadImport<T>(path: string, file: File, site_id: string, format: ImportFormat): Promise<T> {
  const form = new FormData()
  form.append('file', file)
  form.append('site_id', site_id)
  form.append('format', format)
  return parseResponse<T>(await fetch(path, { method: 'POST', body: form }))
}

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  const res = await fetch(path, {
    method,
    headers: body !== undefined ? { 'Content-Type': 'application/json' } : undefined,
    body: body !== undefined ? JSON.stringify(body) : undefined,
  })
  return parseResponse<T>(res)
}

export const api = {
  me: () => request<AuthState>('GET', '/api/v1/auth/me'),
  /** Set the signed-in user's own first day of the week (0-6), or null to follow the system default. */
  updateMe: (patch: { first_weekday: number | null }) => request<AuthState>('PATCH', '/api/v1/auth/me', patch),
  login: (username: string, password: string) => request<AuthState>('POST', '/api/v1/auth/login', { username, password }),
  logout: () => request<void>('POST', '/api/v1/auth/logout'),
  verify2FA: (token: string, code: string) => request<AuthState>('POST', '/api/v1/auth/2fa/verify', { token, code }),
  totpStatus: () => request<{ enabled: boolean }>('GET', '/api/v1/auth/2fa/status'),
  totpSetup: () => request<{ secret: string; otpauth_url: string; qr: string }>('POST', '/api/v1/auth/2fa/setup'),
  totpConfirm: (code: string) => request<{ enabled: boolean; backup_codes: string[] }>('POST', '/api/v1/auth/2fa/confirm', { code }),
  totpDisable: (password: string) => request<{ enabled: boolean }>('POST', '/api/v1/auth/2fa/disable', { password }),
  users: () => request<{ users: User[] }>('GET', '/api/v1/users'),
  createUser: (input: { username: string; password: string; role?: string }) => request<User>('POST', '/api/v1/users', input),
  updateUser: (id: string, patch: { role?: string; password?: string; disabled?: boolean; email?: string }) => request<User>('PATCH', `/api/v1/users/${id}`, patch),
  providers: () => request<AuthProviders>('GET', '/api/v1/auth/providers'),
  webauthnLoginBegin: (username?: string) => request<{ session_id: string; options: any }>('POST', '/api/v1/auth/webauthn/login/begin', { username }),
  webauthnLoginFinish: (session_id: string, credential: any) => request<AuthState>('POST', '/api/v1/auth/webauthn/login/finish', { session_id, credential }),
  webauthnRegisterBegin: () => request<{ session_id: string; options: any }>('POST', '/api/v1/auth/webauthn/register/begin'),
  webauthnRegisterFinish: (session_id: string, name: string, credential: any) => request<PasskeyCredential>('POST', '/api/v1/auth/webauthn/register/finish', { session_id, name, credential }),
  webauthnCredentials: () => request<{ credentials: PasskeyCredential[] }>('GET', '/api/v1/auth/webauthn/credentials'),
  deleteWebauthnCredential: (id: string) => request<void>('DELETE', `/api/v1/auth/webauthn/credentials/${id}`),
  mySessions: () => request<{ sessions: SessionInfo[] }>('GET', '/api/v1/auth/sessions'),
  revokeSession: (id: string) => request<void>('DELETE', `/api/v1/auth/sessions/${id}`),
  revokeAllSessions: () => request<void>('POST', '/api/v1/auth/sessions/revoke-all'),
  permissions: () => request<{ username: string; role: string; permissions: string[]; site_grants?: { site_id: string; role: string }[] }>('GET', '/api/v1/permissions'),
  deleteUser: (id: string) => request<void>('DELETE', `/api/v1/users/${id}`),
  teams: () => request<{ teams: Team[] }>('GET', '/api/v1/teams'),
  createTeam: (name: string) => request<Team>('POST', '/api/v1/teams', { name }),
  deleteTeam: (id: string) => request<void>('DELETE', `/api/v1/teams/${id}`),
  members: (tid: string) => request<{ members: Member[] }>('GET', `/api/v1/teams/${tid}/members`),
  addMember: (tid: string, user_id: string, role: string) => request<{ members: Member[] }>('POST', `/api/v1/teams/${tid}/members`, { user_id, role }),
  removeMember: (tid: string, uid: string) => request<void>('DELETE', `/api/v1/teams/${tid}/members/${uid}`),
  keys: () => request<{ keys: APIKey[] }>('GET', '/api/v1/keys'),
  createKey: (name: string, scopes = 'read,write') => request<{ key: APIKey; secret: string }>('POST', '/api/v1/keys', { name, scopes }),
  rotateKey: (id: string) => request<{ key: APIKey; secret: string }>('POST', `/api/v1/keys/${id}/rotate`),
  deleteKey: (id: string) => request<void>('DELETE', `/api/v1/keys/${id}`),
  shares: (id: string) => request<{ shares: Share[] }>('GET', `/api/v1/sites/${id}/shares`),
  createShare: (id: string, input?: ShareInput) => request<Share>('POST', `/api/v1/sites/${id}/shares`, input),
  deleteShare: (id: string, sid: string) => request<void>('DELETE', `/api/v1/sites/${id}/shares/${sid}`),
  unlockShare: (slug: string, password: string) => request<void>('POST', `/api/v1/share/${slug}/unlock`, { password }),
  shareWidget: (slug: string) => request<{ name: string; live: number }>('GET', `/api/v1/share/${slug}/widget`),
  publicShare: (slug: string, range?: string) => request<{ site: { name: string; domain: string }; live: number; stats: Summary; annotations?: Annotation[] }>('GET', `/api/v1/share/${slug}${range ? `?range=${range}` : ''}`),

  sites: () => request<{ sites: Site[]; all: AllSites }>('GET', '/api/v1/sites'),
  site: (id: string) => request<Site>('GET', `/api/v1/sites/${id}`),
  createSite: (input: { name?: string; domain: string }) => request<Site>('POST', '/api/v1/sites', input),
  updateSite: (id: string, patch: Partial<Pick<Site, 'name' | 'domain' | 'home_country' | 'accent' | 'default_range' | 'owner_team_id' | 'badge_enabled'>>) => request<Site>('PATCH', `/api/v1/sites/${id}`, patch),
  deleteSite: (id: string) => request<void>('DELETE', `/api/v1/sites/${id}`),
  reorderSites: (ids: string[]) => request<{ sites: Site[] }>('POST', '/api/v1/sites/reorder', { ids }),
  refreshFavicon: (id: string) => request<Site>('POST', `/api/v1/sites/${id}/refresh-favicon`),
  live: (id: string) => request<Live>('GET', `/api/v1/sites/${id}/live`),
  breakdown: (id: string, dim: Dim, range: Range, filters: Filters = {}, opts: { from?: string; to?: string; conditions?: Condition[] } = {}) => {
    const extra = range === 'custom' && opts.from && opts.to ? `&from=${opts.from}&to=${opts.to}` : ''
    return request<{ dim: Dim; range: Range; rows: Row[] }>('GET', `/api/v1/sites/${id}/breakdown?dim=${dim}&range=${range}&limit=500${extra}${filterQuery(filters)}${conditionQuery(opts.conditions ?? [])}`)
  },
  // An empty range asks the server for the site's own default; the answer says which it used.
  /** Weekday x hour activity heatmap from hourly rollups; defaults to 7d. */
  activity: (id: string, range?: Exclude<Range, 'custom'>) => request<Activity>('GET', `/api/v1/sites/${id}/activity${range ? `?range=${range}` : ''}`),
  stats: (id: string, range: Range | '', filters: Filters = {}, opts: { compare?: CompareMode | boolean; compareFrom?: string; compareTo?: string; from?: string; to?: string; conditions?: Condition[] } = {}) => {
    const cmp = opts.compare === true ? 'prev' : opts.compare
    const extra = (range === 'custom' && opts.from && opts.to ? `&from=${opts.from}&to=${opts.to}` : '')
      + (cmp ? `&compare=${cmp}` : '')
      + (cmp === 'custom' && opts.compareFrom && opts.compareTo ? `&compare_from=${encodeURIComponent(opts.compareFrom)}&compare_to=${encodeURIComponent(opts.compareTo)}` : '')
    return request<{ site: Site; live: number; stats: Summary }>('GET', `/api/v1/sites/${id}/stats?range=${range}${extra}${filterQuery(filters)}${conditionQuery(opts.conditions ?? [])}`)
  },
  annotations: (id: string, range: Range, opts: { from?: string; to?: string } = {}) => {
    const extra = range === 'custom' && opts.from && opts.to ? `&from=${opts.from}&to=${opts.to}` : ''
    return request<{ annotations: Annotation[] }>('GET', `/api/v1/sites/${id}/annotations?range=${range}${extra}`)
  },
  createAnnotation: (id: string, input: { ts: string; text?: string; color?: string }) => request<Annotation>('POST', `/api/v1/sites/${id}/annotations`, input),
  updateAnnotation: (id: string, aid: string, patch: { ts?: string; text?: string; color?: string }) => request<Annotation>('PUT', `/api/v1/sites/${id}/annotations/${aid}`, patch),
  deleteAnnotation: (id: string, aid: string) => request<void>('DELETE', `/api/v1/sites/${id}/annotations/${aid}`),
  segments: (siteID: string) => request<{ segments: Segment[] }>('GET', `/api/v1/segments?site=${encodeURIComponent(siteID)}`),
  createSegment: (input: { site_id: string; name: string; scope: 'user' | 'site'; conditions: Condition[] }) => request<Segment>('POST', '/api/v1/segments', input),
  updateSegment: (sid: string, input: { name: string; conditions: Condition[] }) => request<Segment>('PUT', `/api/v1/segments/${sid}`, input),
  deleteSegment: (sid: string) => request<void>('DELETE', `/api/v1/segments/${sid}`),
  eventData: (id: string, event: string, range: Range, key = '', opts: { from?: string; to?: string } = {}) => {
    const extra = range === 'custom' && opts.from && opts.to ? `&from=${opts.from}&to=${opts.to}` : ''
    return request<{ event: string; key?: string; range: Range; keys?: EventKey[]; values?: EventValue[]; grand_total?: number; truncated?: boolean }>(
      'GET', `/api/v1/sites/${id}/event-data?event=${encodeURIComponent(event)}${key ? `&key=${encodeURIComponent(key)}` : ''}&range=${range}${extra}`,
    )
  },
  vitals: (id: string, range: Range, opts: { from?: string; to?: string } = {}) => {
    const extra = range === 'custom' && opts.from && opts.to ? `&from=${opts.from}&to=${opts.to}` : ''
    return request<{ range: Range; vitals: VitalsReport }>('GET', `/api/v1/sites/${id}/vitals?range=${range}${extra}`)
  },
  sessions: (id: string, range: Range, opts: { from?: string; to?: string } = {}) => {
    const extra = range === 'custom' && opts.from && opts.to ? `&from=${opts.from}&to=${opts.to}` : ''
    return request<{ range: Range; sessions: VisitRow[]; truncated?: boolean }>('GET', `/api/v1/sites/${id}/sessions?range=${range}${extra}`)
  },
  resetSite: (id: string) => request<void>('POST', `/api/v1/sites/${id}/reset`),
  funnels: (id: string) => request<{ funnels: Funnel[] }>('GET', `/api/v1/sites/${id}/funnels`),
  createFunnel: (id: string, input: { name: string; steps: FunnelStep[] }) => request<Funnel>('POST', `/api/v1/sites/${id}/funnels`, input),
  updateFunnel: (id: string, fid: string, input: { name: string; steps: FunnelStep[] }) => request<Funnel>('PUT', `/api/v1/sites/${id}/funnels/${fid}`, input),
  deleteFunnel: (id: string, fid: string) => request<void>('DELETE', `/api/v1/sites/${id}/funnels/${fid}`),
  funnel: (id: string, fid: string, range: Range, opts: { from?: string; to?: string } = {}) => {
    const extra = range === 'custom' && opts.from && opts.to ? `&from=${opts.from}&to=${opts.to}` : ''
    return request<{ funnel: Funnel; range: Range; result: FunnelResult }>('GET', `/api/v1/sites/${id}/funnels/${fid}?range=${range}${extra}`)
  },
  journeys: (id: string, range: Range, opts: { steps?: number; limit?: number; start?: string; from?: string; to?: string } = {}) => {
    const extra = range === 'custom' && opts.from && opts.to ? `&from=${opts.from}&to=${opts.to}` : ''
    const qp = (opts.steps ? `&steps=${opts.steps}` : '') + (opts.limit ? `&limit=${opts.limit}` : '') + (opts.start ? `&start=${encodeURIComponent(opts.start)}` : '')
    return request<{ range: Range; journeys: JourneyReport; truncated?: boolean }>('GET', `/api/v1/sites/${id}/journeys?range=${range}${extra}${qp}`)
  },
  links: (id: string) => request<{ links: Link[] }>('GET', `/api/v1/sites/${id}/links`),
  createLink: (id: string, input: { slug: string; name?: string; url: string; kind?: string }) => request<Link>('POST', `/api/v1/sites/${id}/links`, input),
  deleteLink: (id: string, linkID: string) => request<void>('DELETE', `/api/v1/sites/${id}/links/${linkID}`),
  notifications: (id: string) => request<{ notifications: NotificationRule[] }>('GET', `/api/v1/sites/${id}/notifications`),
  createNotification: (id: string, input: NotificationInput) => request<NotificationRule>('POST', `/api/v1/sites/${id}/notifications`, input),
  deleteNotification: (id: string, rid: string) => request<void>('DELETE', `/api/v1/sites/${id}/notifications/${rid}`),
  testNotification: (id: string, rid: string) => request<{ queued: boolean }>('POST', `/api/v1/sites/${id}/notifications/${rid}/test`),
  status: () => request<Status>('GET', '/api/v1/status'),
  theme: () => request<{ accent: string; title: string; script_name: string; first_weekday: number }>('GET', '/api/v1/theme'),
  settings: () => request<GeneralSettings>('GET', '/api/v1/settings'),
  updateSettings: (patch: Partial<Omit<GeneralSettings, 'retention_from_env'>>) => request<GeneralSettings>('PATCH', '/api/v1/settings', patch),
  // Default: the signed-in user's own MCP tokens (My profile). all=true is
  // the admin system overview and requires an admin credential.
  tokens: (all = false) => request<{ tokens: Token[]; env_token_set: boolean }>('GET', all ? '/api/v1/tokens?all=1' : '/api/v1/tokens'),
  createToken: (name: string) => request<{ token: Token; secret: string }>('POST', '/api/v1/tokens', { name }),
  deleteToken: (id: string) => request<void>('DELETE', `/api/v1/tokens/${id}`),

  previewImport: (file: File, site_id: string, format: ImportFormat) => uploadImport<ImportPreview>('/api/v1/imports/preview', file, site_id, format),
  startImport: (file: File, site_id: string, format: ImportFormat) => uploadImport<ImportJob>('/api/v1/imports', file, site_id, format),
  imports: () => request<{ jobs: ImportJob[] }>('GET', '/api/v1/imports'),
  importJob: (id: string) => request<ImportJob>('GET', `/api/v1/imports/${encodeURIComponent(id)}`),

  geoip: () => request<GeoIPStatus>('GET', '/api/v1/geoip'),
  updateGeoip: (patch: { mode?: string; source?: string; maxmind_key?: string }) => request<GeoIPStatus>('PUT', '/api/v1/geoip', patch),
  refreshGeoip: () => request<GeoIPStatus>('POST', '/api/v1/geoip/refresh'),
  deleteGeoipData: () => request<GeoIPStatus>('DELETE', '/api/v1/geoip/data'),
  uploadGeoip: async (file: File): Promise<GeoIPStatus> => {
    const form = new FormData()
    form.append('file', file)
    return parseResponse<GeoIPStatus>(await fetch('/api/v1/geoip/upload', { method: 'POST', body: form }))
  },

  google: (id: string) => request<{ status: GoogleStatus; redirect_uri: string }>('GET', `/api/v1/sites/${id}/google`),
  googleSetProperty: (id: string, property: string) => request<{ status: GoogleStatus; redirect_uri: string }>('PATCH', `/api/v1/sites/${id}/google`, { property }),
  googleDisconnect: (id: string) => request<void>('DELETE', `/api/v1/sites/${id}/google`),
  googleSync: (id: string) => request<{ status: GoogleStatus; redirect_uri: string }>('POST', `/api/v1/sites/${id}/google/sync`),
  searchTerms: (id: string, range: Range) => request<{ range: Range; rows: SearchTerm[] }>('GET', `/api/v1/sites/${id}/search-terms?range=${range}&limit=500`),
  goals: (id: string) => request<{ goals: Goal[] }>('GET', `/api/v1/sites/${id}/goals`),
  goalsEval: (id: string, range: Range) => request<{ results: GoalResult[]; range: string }>('GET', `/api/v1/sites/${id}/goals?range=${range}`),
  goalStats: (id: string, gid: string, range: Range, propKey = '') =>
    request<GoalResult>('GET', `/api/v1/sites/${id}/goals/${gid}/stats?range=${range}${propKey ? '&prop_key=' + encodeURIComponent(propKey) : ''}`),
  createGoal: (id: string, input: { name: string; type: 'event' | 'page'; event_name?: string; path?: string; enabled?: boolean }) => request<Goal>('POST', `/api/v1/sites/${id}/goals`, input),
  updateGoal: (id: string, gid: string, patch: Partial<{ name: string; type: 'event' | 'page'; event_name: string; path: string; enabled: boolean; position: number }>) => request<Goal>('PUT', `/api/v1/sites/${id}/goals/${gid}`, patch),
  deleteGoal: (id: string, gid: string) => request<void>('DELETE', `/api/v1/sites/${id}/goals/${gid}`),
  anomalies: (id: string, window: 'daily' | 'hourly' = 'daily') => request<{ window: string; anomalies: Detection[] }>('GET', `/api/v1/sites/${id}/anomalies?window=${window}`),
  people: (id: string, opts: { q?: string; sort?: string; limit?: number; offset?: number } = {}) => {
    const params = new URLSearchParams()
    if (opts.q) params.set('q', opts.q)
    if (opts.sort) params.set('sort', opts.sort)
    if (opts.limit) params.set('limit', String(opts.limit))
    if (opts.offset) params.set('offset', String(opts.offset))
    const qs = params.toString()
    return request<{ people: PersonRow[] }>('GET', `/api/v1/sites/${id}/people${qs ? '?' + qs : ''}`)
  },
  person: (id: string, distinctID: string) =>
    request<PersonProfile>('GET', `/api/v1/sites/${id}/person?distinct_id=${encodeURIComponent(distinctID)}`),
  cohorts: (id: string) => request<CohortReport>('GET', `/api/v1/sites/${id}/cohorts`),
  grants: (id: string) => request<{ grants: Grant[] }>('GET', `/api/v1/sites/${id}/grants`),
  setGrant: (id: string, input: { user_id: string; role: string }) => request<Grant>('POST', `/api/v1/sites/${id}/grants`, input),
  deleteGrant: (id: string, uid: string) => request<void>('DELETE', `/api/v1/sites/${id}/grants/${uid}`),
  audit: (params = '') => request<{ audit: { id: string; actor: string; action: string; target: string; site_id: string; created_at: string }[] }>('GET', `/api/v1/audit${params}`),
  mailReport: (id: string) => request<MailReport>('GET', `/api/v1/sites/${id}/mail-report`),
  updateMailReport: (id: string, patch: { schedule?: string; recipients?: string }) => request<MailReport>('PATCH', `/api/v1/sites/${id}/mail-report`, patch),
}

export const polarApi = {
  status: (id: string) => request<PolarStatus>('GET', `/api/v1/sites/${id}/polar`),
  connect: (id: string, input: { access_token?: string; server?: string; product_ids?: string; webhook_secret?: string }) => request<PolarStatus>('PUT', `/api/v1/sites/${id}/polar`, input),
  disconnect: (id: string) => request<void>('DELETE', `/api/v1/sites/${id}/polar`),
  sync: (id: string) => request<PolarStatus>('POST', `/api/v1/sites/${id}/polar/sync`),
  revenue: (id: string, range: Range, limit = 10) => request<Revenue>('GET', `/api/v1/sites/${id}/revenue?range=${range}&limit=${limit}`),
}

/** Browser destination that starts the Google Search Console connect flow. */
export const googleConnectURL = (id: string) => `/api/v1/sites/${id}/google/connect`

/** URL of a site's stored icon (404 when none). */
export const siteIconURL = (id: string) => `/api/v1/sites/${id}/favicon`
/** URL of a cached referrer icon (404 when none). */
export const refIconURL = (host: string) => `/api/v1/favicon?host=${encodeURIComponent(host)}`

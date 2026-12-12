import countries from './countries.json'

/** 12400 -> "12.4k", 980 -> "980", 1500000 -> "1.5m". */
export function fmtNum(n: number): string {
  if (n >= 1_000_000) return (n / 1_000_000).toFixed(1).replace(/\.0$/, '') + 'm'
  if (n >= 10_000) return (n / 1000).toFixed(1).replace(/\.0$/, '') + 'k'
  return n.toLocaleString('en')
}

/** Minor units (cents, pence) in a currency, compact for large sums. */
export function fmtMoney(minor: number, currency: string): string {
  const code = (currency || 'usd').toUpperCase()
  const amount = minor / 100
  try {
    return new Intl.NumberFormat(undefined, {
      style: 'currency',
      currency: code,
      maximumFractionDigits: Math.abs(amount) >= 1000 ? 0 : 2,
      minimumFractionDigits: Math.abs(amount) >= 1000 ? 0 : 2,
    }).format(amount)
  } catch {
    return `${amount.toFixed(2)} ${code}`
  }
}

/** Percentage change as "+8%" / "-3%"; "" when there is no baseline. */
export function fmtDelta(now: number, prev: number): string {
  if (prev === 0) return now > 0 ? 'new' : ''
  const d = Math.round(((now - prev) / prev) * 100)
  if (d === 0) return '0%'
  return (d > 0 ? '+' : '') + d + '%'
}

/** Server-side change object (stats.Change): pct is null on small bases. */
export interface ChangeLike {
  pct: number | null
  low_pct?: number | null
  high_pct?: number | null
  current: number
  base: number
  reliable?: boolean
  significant?: boolean
}

/**
 * Headline delta honoring the server's honesty layer: a reliable percent
 * when the base supports one, otherwise the absolute change ("+12")
 * instead of a noisy percent. Falls back to fmtDelta for old payloads.
 */
export function fmtChange(c: ChangeLike | undefined, now: number, prev: number): string {
  if (!c) return fmtDelta(now, prev)
  if (c.pct != null) {
    const p = Math.round(c.pct)
    return p === 0 ? '0%' : (p > 0 ? '+' : '') + p + '%'
  }
  if (prev === 0) return now > 0 ? 'new' : ''
  const d = now - prev
  if (d === 0) return '0'
  return (d > 0 ? '+' : '-') + fmtNum(Math.abs(d))
}

/** "1.62" views per visitor. */
export function fmtRatio(views: number, visitors: number): string {
  if (visitors === 0) return '0'
  return (views / visitors).toFixed(2).replace(/\.?0+$/, '')
}

/** Bounce share as "42%"; "" with no visits. */
export function fmtBounce(bounces: number, visits: number): string {
  if (!visits) return '-'
  return Math.round((bounces / visits) * 100) + '%'
}

/** Seconds as "45s", "3m 20s", "2h 5m". */
export function fmtDur(secs: number): string {
  secs = Math.round(secs)
  if (secs < 60) return secs + 's'
  if (secs < 3600) return Math.floor(secs / 60) + 'm ' + (secs % 60) + 's'
  return Math.floor(secs / 3600) + 'h ' + Math.floor((secs % 3600) / 60) + 'm'
}

/** Average visit duration; "-" with no visits. */
export function fmtAvgDur(totalSecs: number, visits: number): string {
  if (!visits) return '-'
  return fmtDur(totalSecs / visits)
}

const short = new Intl.DateTimeFormat('en', { month: 'short', day: 'numeric' })
const hour = new Intl.DateTimeFormat('en', { hour: 'numeric', minute: '2-digit' })
const longDay = new Intl.DateTimeFormat('en', { weekday: 'short', month: 'short', day: 'numeric' })

/** Label for a series point given the bucket size and range. */
export function fmtPoint(iso: string, bucket: 'minute' | 'hour' | 'day', range: string): string {
  const d = new Date(iso)
  if (bucket === 'day') return longDay.format(d)
  if (bucket === 'minute' || range === '24h' || range === '90m') return hour.format(d)
  return `${short.format(d)} ${hour.format(d)}`
}

type CountryRow = [string, number, number]
const table = countries as unknown as Record<string, CountryRow>

export function countryName(cc: string): string {
  if (!cc) return 'Unknown'
  return table[cc]?.[0] ?? cc
}

export function countryCentroid(cc: string): [number, number] | null {
  const row = table[cc]
  if (!row || cc === 'XX' || !cc) return null
  return [row[2], row[1]] // [lng, lat]
}

/** Regional-indicator flag emoji; falls back to the code where emoji flags do not render. */
export function flag(cc: string): string {
  if (!cc || cc.length !== 2 || cc === 'XX') return ''
  return String.fromCodePoint(...[...cc.toUpperCase()].map((c) => 0x1f1e6 + c.charCodeAt(0) - 65))
}

/** Exact timestamp as locale date+time; raw input when unparseable. */
export function fmtExact(v: string): string {
  const d = new Date(v)
  return isNaN(d.getTime()) ? v : d.toLocaleString()
}

/** Relative age as "just now", "5m ago", "3h ago", "4d ago"; "-" when unparseable. */
export function fmtAgo(v: string, now: number = Date.now()): string {
  const t = new Date(v).getTime()
  if (isNaN(t)) return '-'
  const secs = Math.max(0, Math.floor((now - t) / 1000))
  if (secs < 60) return 'just now'
  const mins = Math.floor(secs / 60)
  if (mins < 60) return `${mins}m ago`
  const hours = Math.floor(mins / 60)
  if (hours < 24) return `${hours}h ago`
  return `${Math.floor(hours / 24)}d ago`
}

/** Relative future as "in <1m", "in 5m", "in 3h", "in 4d" (e.g. expiry); "-" when unparseable. */
export function fmtUntil(v: string, now: number = Date.now()): string {
  const t = new Date(v).getTime()
  if (isNaN(t)) return '-'
  const secs = Math.floor((t - now) / 1000)
  if (secs < 60) return 'in <1m'
  const mins = Math.floor(secs / 60)
  if (mins < 60) return `in ${mins}m`
  const hours = Math.floor(mins / 60)
  if (hours < 24) return `in ${hours}h`
  return `in ${Math.floor(hours / 24)}d`
}

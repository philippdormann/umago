// Accent colour: derive the accent token family from one hex and apply it to
// the document, so the whole UI (including the map and chart) follows.

function hexToRgb(hex: string): [number, number, number] {
  const h = hex.replace('#', '')
  return [parseInt(h.slice(0, 2), 16), parseInt(h.slice(2, 4), 16), parseInt(h.slice(4, 6), 16)]
}
function rgbToHex([r, g, b]: [number, number, number]): string {
  return '#' + [r, g, b].map((v) => Math.round(Math.max(0, Math.min(255, v))).toString(16).padStart(2, '0')).join('')
}
/** Mix a colour toward another by t (0..1). */
function mix(a: [number, number, number], b: [number, number, number], t: number): [number, number, number] {
  return [a[0] + (b[0] - a[0]) * t, a[1] + (b[1] - a[1]) * t, a[2] + (b[2] - a[2]) * t]
}

function luminance([r, g, b]: [number, number, number]): number {
  const f = (v: number) => {
    const c = v / 255
    return c <= 0.03928 ? c / 12.92 : Math.pow((c + 0.055) / 1.055, 2.4)
  }
  return 0.2126 * f(r) + 0.7152 * f(g) + 0.0722 * f(b)
}
function contrast(a: [number, number, number], b: [number, number, number]): number {
  const la = luminance(a)
  const lb = luminance(b)
  return (Math.max(la, lb) + 0.05) / (Math.min(la, lb) + 0.05)
}
/** Darken (light theme) or lighten (dark theme) until the pair clears the
 *  WCAG threshold. Text needs 4.5:1; lines and shapes need 3:1 (1.4.11). */
function readable(
  c: [number, number, number],
  bg: [number, number, number],
  towards: [number, number, number],
  target = 4.5,
): [number, number, number] {
  let out = c
  for (let i = 0; i < 24 && contrast(out, bg) < target; i++) out = mix(out, towards, 0.12)
  return out
}

const DEFAULT_ACCENT = '#7C83E8'
export const SWATCHES = [
  { name: 'Periwinkle', hex: '#7C83E8' },
  { name: 'Mint', hex: '#5FBF9F' },
  { name: 'Blush', hex: '#E88CB0' },
  { name: 'Amber', hex: '#E8B34C' },
  { name: 'Sky', hex: '#5AA9E6' },
  { name: 'Violet', hex: '#A87CE8' },
  { name: 'Coral', hex: '#E8775C' },
  { name: 'Teal', hex: '#45B5B0' },
]

export function isHex(v: string): boolean {
  return /^#[0-9a-fA-F]{6}$/.test(v)
}

/** Apply an accent hex to :root. Invalid input restores the default.
 *  Both theme variants are derived and stored (--*-light / --*-dark); app.css
 *  binds --up-accent & friends to the variant matching the .dark class.
 *  Setting the theme-bound names inline instead would shadow the .dark
 *  rules and freeze them in whichever theme was active when JS last ran —
 *  and a media-query listener cannot win that race reliably, because
 *  ModeWatcher flips .dark a frame after the OS change is reported. */
function applyAccent(hex: string) {
  if (!isHex(hex)) hex = DEFAULT_ACCENT
  const root = document.documentElement.style
  const c = hexToRgb(hex)
  const white: [number, number, number] = [253, 253, 254]
  const ink: [number, number, number] = [26, 27, 37]
  const darkBg: [number, number, number] = [19, 20, 25]
  const family = (dark: boolean) => {
    const bg = dark ? darkBg : white
    // Text and focus rings get a 4.5:1 shade; lines, dots and arcs only need 3:1.
    const text = readable(c, bg, dark ? white : ink)
    return {
      accent: rgbToHex(text),
      hover: rgbToHex(mix(text, dark ? white : ink, 0.2)),
      line: rgbToHex(readable(c, bg, dark ? white : ink, 3)),
      tint: rgbToHex(dark ? mix(c, darkBg, 0.72) : mix(c, white, 0.78)),
      operational: rgbToHex(dark ? mix(c, darkBg, 0.55) : mix(c, white, 0.6)),
      operationalStrong: rgbToHex(dark ? mix(c, white, 0.15) : readable(mix(c, white, 0.2), bg, ink)),
    }
  }
  const light = family(false)
  const dark = family(true)
  root.setProperty('--up-accent-light', light.accent)
  root.setProperty('--up-accent-dark', dark.accent)
  root.setProperty('--up-accent-hover-light', light.hover)
  root.setProperty('--up-accent-hover-dark', dark.hover)
  root.setProperty('--up-accent-line-light', light.line)
  root.setProperty('--up-accent-line-dark', dark.line)
  root.setProperty('--up-accent-tint-light', light.tint)
  root.setProperty('--up-accent-tint-dark', dark.tint)
  root.setProperty('--up-operational-light', light.operational)
  root.setProperty('--up-operational-dark', dark.operational)
  root.setProperty('--up-operational-strong-light', light.operationalStrong)
  root.setProperty('--up-operational-strong-dark', dark.operationalStrong)
  // An inline theme-bound name from an older build in this same page
  // session (e.g. after HMR) would outrank the .dark binding; clear them.
  for (const name of ['--up-accent', '--up-accent-hover', '--up-accent-line', '--up-accent-tint', '--up-operational', '--up-operational-strong']) {
    root.removeProperty(name)
  }
}

// Two layers: the account-wide accent, and the per-site colour that replaces
// it while that site's dashboard is open. The page always shows the override
// when there is one, so leaving a site restores the global colour.
let base = DEFAULT_ACCENT
let override = ''

function render() {
  applyAccent(override || base)
}

/** Set the account-wide accent (the one saved in Settings). */
export function setBaseAccent(hex: string) {
  base = isHex(hex) ? hex : DEFAULT_ACCENT
  render()
}

/** Set the per-site accent, or '' to fall back to the account-wide one. */
export function setAccentOverride(hex: string) {
  override = isHex(hex) ? hex : ''
  render()
}

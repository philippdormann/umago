import { afterAll, describe, expect, it } from 'vitest'
import { setAccentOverride, setBaseAccent } from './accent'

// Minimal document stand-in: accent.ts only touches
// document.documentElement.style (and, in older code, classList).
const props = new Map<string, string>()
let dark = false
const fakeDocument = {
  documentElement: {
    style: {
      setProperty: (name: string, value: string) => void props.set(name, value),
      removeProperty: (name: string) => void props.delete(name),
      getPropertyValue: (name: string) => props.get(name) ?? '',
    },
    classList: { contains: (name: string) => name === 'dark' && dark },
  },
}
Object.defineProperty(globalThis, 'document', { configurable: true, value: fakeDocument })
afterAll(() => {
  Reflect.deleteProperty(globalThis, 'document')
})

function luminance(hex: string): number {
  const f = (v: number) => {
    const c = v / 255
    return c <= 0.03928 ? c / 12.92 : Math.pow((c + 0.055) / 1.055, 2.4)
  }
  const n = parseInt(hex.slice(1), 16)
  return 0.2126 * f((n >> 16) & 255) + 0.7152 * f((n >> 8) & 255) + 0.0722 * f(n & 255)
}
function contrast(a: string, b: string): number {
  const [hi, lo] = [Math.max(luminance(a), luminance(b)), Math.min(luminance(a), luminance(b))]
  return (hi + 0.05) / (lo + 0.05)
}

describe('accent', () => {
  it('derives both theme variants regardless of the active theme', () => {
    // A stale inline value from an older build must not shadow app.css.
    props.set('--up-accent-tint', '#ffffff')
    dark = false
    setBaseAccent('#5FBF9F')

    // Theme-bound names are never set inline; app.css binds them to the
    // variant matching .dark, so an OS flip needs no JS recomputation.
    expect(props.get('--up-accent-tint')).toBeUndefined()
    for (const name of ['--up-accent', '--up-accent-hover', '--up-accent-line', '--up-accent-tint', '--up-operational', '--up-operational-strong']) {
      expect(props.get(name)).toBeUndefined()
    }

    const lightTint = props.get('--up-accent-tint-light') ?? ''
    const darkTint = props.get('--up-accent-tint-dark') ?? ''
    expect(lightTint).toMatch(/^#[0-9a-f]{6}$/)
    expect(darkTint).toMatch(/^#[0-9a-f]{6}$/)
    expect(luminance(darkTint)).toBeLessThan(luminance(lightTint))

    // Each variant clears 4.5:1 on the background it is paired with.
    expect(contrast(props.get('--up-accent-light') ?? '#000000', '#FDFDFE')).toBeGreaterThanOrEqual(4.5)
    expect(contrast(props.get('--up-accent-dark') ?? '#000000', '#131419')).toBeGreaterThanOrEqual(4.5)
    expect(props.get('--up-operational-strong-light')).toBeTruthy()
    expect(props.get('--up-operational-strong-dark')).toBeTruthy()
  })

  it('produces the same variants after the theme flips', () => {
    const before = new Map(props)
    dark = true
    setBaseAccent('#5FBF9F')
    expect(props).toEqual(before)
  })

  it('restores the base accent when the per-site override clears', () => {
    setBaseAccent('#5FBF9F')
    const base = new Map(props)
    setAccentOverride('#E8775C')
    expect(props.get('--up-accent-tint-light')).not.toBe(base.get('--up-accent-tint-light'))
    setAccentOverride('')
    expect(props).toEqual(base)
  })
})

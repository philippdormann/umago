import { describe, expect, it } from 'vitest'
import script from '../../../internal/api/umago.js?raw'

// Run the served snippet with just enough of the browser around it to see
// what would be posted. The hook is the only interesting part here.
function collect(hook: (payload: Record<string, unknown>) => unknown) {
  const bodies: string[] = []
  const tag = {
    src: 'https://stats.example/umago.js',
    getAttribute(name: string) {
      return name === 'data-site' ? 'site_1' : name === 'data-before-send' ? 'slowHook' : null
    },
    hasAttribute: () => false,
  }
  const doc = {
    currentScript: tag,
    referrer: '',
    title: '',
    visibilityState: 'visible',
    addEventListener: () => {},
  }
  const win: Record<string, unknown> = { slowHook: hook }
  const loc = { href: 'https://site.example/', hostname: 'site.example' }
  const nav = { webdriver: false, doNotTrack: '', language: 'en', sendBeacon: undefined }
  const hist = { pushState: () => {} }
  const run = new Function(
    'document', 'navigator', 'window', 'location', 'screen', 'history', 'addEventListener', 'setTimeout', 'fetch',
    script,
  )
  run(doc, nav, win, loc, { width: 1280 }, hist, () => {}, () => 0, (_url: string, init: { body: string }) => {
    bodies.push(init.body)
    return Promise.resolve()
  })
  return bodies
}

const settle = () => new Promise<void>((resolve) => setTimeout(resolve, 0))

describe('before-send hook', () => {
  it('posts the payload an async hook resolves with', async () => {
    const bodies = collect(async (p) => ({ ...p, u: 'https://site.example/edited' }))
    await settle()
    expect(bodies).toHaveLength(1)
    expect(JSON.parse(bodies[0]).u).toBe('https://site.example/edited')
  })

  it('drops the hit when an async hook resolves with null', async () => {
    const bodies = collect(async () => null)
    await settle()
    expect(bodies).toHaveLength(0)
  })

  it('falls back to the original payload when an async hook rejects', async () => {
    const bodies = collect(async () => { throw new Error('hook failed') })
    await settle()
    expect(bodies).toHaveLength(1)
    expect(JSON.parse(bodies[0]).u).toBe('https://site.example/')
  })

  it('still accepts a synchronous hook', () => {
    const bodies = collect((p) => ({ ...p, u: 'https://site.example/sync' }))
    expect(bodies).toHaveLength(1)
    expect(JSON.parse(bodies[0]).u).toBe('https://site.example/sync')
  })
})

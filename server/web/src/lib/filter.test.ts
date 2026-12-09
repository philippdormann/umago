import { describe, expect, it } from 'vitest'
import { conditionQuery, conditionsFromURL, DIMS, filterQuery, flatFilters, type Condition } from './api'

describe('dashboard filter URLs', () => {
  it('keeps flat click-to-filter links readable', () => {
    expect(filterQuery({ ref: 'google.com', country: '' })).toBe('&ref=google.com&country=')
    const conditions = conditionsFromURL('?ref=google.com&country=', DIMS)
    expect(conditions).toEqual([
      { dim: 'ref', op: 'is', values: ['google.com'] },
      { dim: 'country', op: 'is', values: [''] },
    ])
    expect(flatFilters(conditions)).toEqual({ ref: 'google.com', country: '' })
  })

  it('round-trips operators and multiple values through the URL', () => {
    const conditions: Condition[] = [
      { dim: 'ref', op: 'contains', values: ['google', 'bing'] },
      { dim: 'country', op: 'is_not', values: ['US'] },
    ]
    const search = '?' + conditionQuery(conditions).slice(1)
    expect(search).toContain('f=')
    expect(conditionsFromURL(search, DIMS)).toEqual(conditions)
    expect(flatFilters(conditions)).toEqual({})
  })

  it('falls back to flat links when f is missing or broken', () => {
    expect(conditionsFromURL('?f=%7Bbroken&page=%2Fpricing', DIMS)).toEqual([
      { dim: 'page', op: 'is', values: ['/pricing'] },
    ])
  })
})

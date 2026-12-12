import { describe, expect, it } from 'vitest'
import { clampFirstWeekday, weekdayLabel, weekdayOrder } from './weekday'

describe('weekday', () => {
  it('defaults invalid values to Sunday (0)', () => {
    expect(clampFirstWeekday(undefined)).toBe(0)
    expect(clampFirstWeekday(null)).toBe(0)
    expect(clampFirstWeekday(-1)).toBe(0)
    expect(clampFirstWeekday(7)).toBe(0)
    expect(clampFirstWeekday(1.5)).toBe(0)
    expect(clampFirstWeekday('1')).toBe(0)
  })
  it('keeps valid values', () => {
    expect(clampFirstWeekday(0)).toBe(0)
    expect(clampFirstWeekday(1)).toBe(1)
    expect(clampFirstWeekday(6)).toBe(6)
  })
  it('orders weekdays starting at the first day, wrapping around', () => {
    expect(weekdayOrder(0)).toEqual([0, 1, 2, 3, 4, 5, 6])
    expect(weekdayOrder(1)).toEqual([1, 2, 3, 4, 5, 6, 0])
    expect(weekdayOrder(6)).toEqual([6, 0, 1, 2, 3, 4, 5])
    expect(weekdayOrder(undefined)).toEqual([0, 1, 2, 3, 4, 5, 6])
  })
  it('labels weekdays', () => {
    expect(weekdayLabel(0)).toBe('Sunday')
    expect(weekdayLabel(1)).toBe('Monday')
    expect(weekdayLabel(7)).toBe('')
  })
})

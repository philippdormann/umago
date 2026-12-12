// First day of the week, as a weekday number: 0 = Sunday .. 6 = Saturday
// (the same numbering the API and Go's time.Weekday use). The system-wide
// default is Sunday; a signed-in user may override it in My profile. It
// only changes the order weekdays are displayed in (the Activity heatmap);
// API/MCP cells stay in canonical Sunday-first indexing.

export interface WeekdayOption {
  value: number
  label: string
  short: string
}

export const WEEKDAYS: WeekdayOption[] = [
  { value: 0, label: 'Sunday', short: 'Sun' },
  { value: 1, label: 'Monday', short: 'Mon' },
  { value: 2, label: 'Tuesday', short: 'Tue' },
  { value: 3, label: 'Wednesday', short: 'Wed' },
  { value: 4, label: 'Thursday', short: 'Thu' },
  { value: 5, label: 'Friday', short: 'Fri' },
  { value: 6, label: 'Saturday', short: 'Sat' },
]

/** The historical default when nothing valid is configured. */
export const DEFAULT_FIRST_WEEKDAY = 0

/** Coerce an unknown value to a weekday number, defaulting to Sunday. */
export function clampFirstWeekday(v: unknown): number {
  return typeof v === 'number' && Number.isInteger(v) && v >= 0 && v <= 6 ? v : DEFAULT_FIRST_WEEKDAY
}

/** Weekday numbers in display order starting at `first`, wrapping around. */
export function weekdayOrder(first: unknown): number[] {
  const start = clampFirstWeekday(first)
  return Array.from({ length: 7 }, (_, i) => (start + i) % 7)
}

/** Full name ("Monday") for a weekday number; "" when out of range. */
export function weekdayLabel(v: unknown): string {
  const n = typeof v === 'number' ? v : NaN
  return WEEKDAYS.find((d) => d.value === n)?.label ?? ''
}

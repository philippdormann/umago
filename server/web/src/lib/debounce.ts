/** Keyed timers: a new call for a key cancels the pending one for it. */
export function createKeyedDebouncer() {
  const timers = new Map<string, ReturnType<typeof setTimeout>>()
  return (key: string, delay: number, fn: () => void) => {
    const prev = timers.get(key)
    if (prev !== undefined) clearTimeout(prev)
    timers.set(
      key,
      setTimeout(() => {
        timers.delete(key)
        fn()
      }, delay),
    )
  }
}

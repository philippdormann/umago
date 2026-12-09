// Clipboard copy with transient "copied" feedback, keyed by whatever the
// caller passes as the id (a site id, a token name, ...) and checks in
// its template. Re-copying resets the timer; failures stay silent.
export function createCopyFeedback(delay = 1500) {
  let copied = $state<string | null>(null)
  let timer: ReturnType<typeof setTimeout> | null = null

  async function copy(text: string, id: string): Promise<boolean> {
    try {
      await navigator.clipboard.writeText(text)
    } catch {
      return false
    }
    copied = id
    if (timer) clearTimeout(timer)
    timer = setTimeout(() => {
      if (copied === id) copied = null
    }, delay)
    return true
  }

  return {
    get copied() {
      return copied
    },
    copy,
  }
}

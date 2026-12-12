<script lang="ts" generics="T extends string | number">
  // The signature underline control: 13px/600 text, inactive gray, active ink
  // with a 1.5px periwinkle underline that slides between options.
  let {
    options,
    value,
    onchange,
    gap = 18,
    disabled = false,
    label = '',
  }: { options: { value: T; label: string }[]; value: T; onchange: (v: T) => void; gap?: number; disabled?: boolean; label?: string } = $props()

  let nav = $state<HTMLElement | null>(null)
  let els = $state<Record<string, HTMLElement>>({})
  let bar = $state({ left: 0, top: 0, width: 0, ready: false })

  $effect(() => {
    const el = els[String(value)]
    if (!el || !nav) return
    // Tabs may wrap to a second row, so the underline follows the active
    // tab's own row; observing the container catches the re-wrap on resize.
    const measure = () => (bar = { left: el.offsetLeft, top: el.offsetTop + el.offsetHeight, width: el.offsetWidth, ready: true })
    measure()
    document.fonts?.ready.then(measure)
    const ro = new ResizeObserver(measure)
    ro.observe(el)
    ro.observe(nav)
    return () => ro.disconnect()
  })

  // Roving tabindex: only the active tab is in the tab order, arrows/Home/End
  // move focus and select (automatic activation, as in the tabs pattern).
  function onkeydown(e: KeyboardEvent) {
    if (disabled || options.length === 0) return
    if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(e.key)) return
    e.preventDefault()
    const n = options.length
    const i = options.findIndex((o) => o.value === value)
    const next =
      e.key === 'Home' ? 0
      : e.key === 'End' ? n - 1
      : i < 0 ? (e.key === 'ArrowLeft' ? n - 1 : 0)
      : e.key === 'ArrowLeft' ? (i - 1 + n) % n
      : (i + 1) % n
    const o = options[next]
    els[String(o.value)]?.focus()
    onchange(o.value)
  }
</script>

<div class="seg" class:disabled style="gap: {gap}px" bind:this={nav} role="tablist" tabindex="-1" aria-label={label || undefined} aria-disabled={disabled} onkeydown={onkeydown}>
  {#each options as o (o.value)}
    <button type="button" role="tab" class:active={o.value === value} aria-selected={o.value === value} tabindex={o.value === value ? 0 : -1} disabled={disabled} bind:this={els[String(o.value)]} onclick={() => !disabled && onchange(o.value)}>{o.label}</button>
  {/each}
  <span class="bar" class:ready={bar.ready} aria-hidden="true" style="left: {bar.left}px; top: {bar.top}px; width: {bar.width}px"></span>
</div>

<style>
  /* flex-shrink stays on the buttons off (see below) and the row may wrap:
     a tab bar that does not fit lays out on a second line instead of
     squeezing its labels into each other. */
  .seg { display: flex; align-items: center; flex-wrap: wrap; position: relative; }
  button {
    font: var(--up-type-ui);
    background: none;
    border: none;
    padding: 0 0 3px;
    cursor: pointer;
    color: var(--up-text-inactive);
    white-space: nowrap;
    flex-shrink: 0;
  }
  button:hover { color: var(--up-ink); }
  button.active { color: var(--up-ink); }
  .seg.disabled { opacity: 0.45; }
  .seg.disabled button { cursor: not-allowed; }
  .seg.disabled button:hover { color: var(--up-text-inactive); }
  .seg.disabled button.active { color: var(--up-text-muted); }
  .seg.disabled .bar { background: var(--up-text-inactive); }
  .bar {
    position: absolute;
    height: 1.5px;
    background: var(--up-accent);
    pointer-events: none;
    opacity: 0;
    transition: left 200ms cubic-bezier(0.2, 0, 0, 1), top 200ms cubic-bezier(0.2, 0, 0, 1), width 200ms cubic-bezier(0.2, 0, 0, 1), opacity 120ms ease-out;
  }
  .bar.ready { opacity: 1; }
  @media (prefers-reduced-motion: reduce) {
    .bar { transition: none; }
  }
</style>

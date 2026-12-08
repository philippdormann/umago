<script lang="ts">
  // The hero chart: a full-bleed smoothed spline with a fading fill, referrer
  // favicons and chart notes pinned above their buckets, a dotted axis with a
  // pill on the hovered bucket, drag-to-zoom and a crosshair that dims what
  // came before it.
  import type { Annotation, Marker, Point } from '../api'
  import { refIconURL } from '../api'
  import { fmtExact, fmtMoney, fmtNum, fmtPoint } from '../format'
  import Icon from './Icon.svelte'
  import { Tween } from 'svelte/motion'
  import { cubicOut } from 'svelte/easing'
  import { dur } from '../motion'

  let {
    series,
    markers = [],
    annotations = [],
    bucket,
    range,
    revenue = [],
    currency = '',
    previous = [],
    onannotate,
    onhover,
  }: {
    series: Point[]
    markers?: Marker[]
    annotations?: Annotation[]
    bucket: 'minute' | 'hour' | 'day'
    range: string
    revenue?: number[]
    currency?: string
    previous?: Point[]
    onannotate?: (ts: string) => void
    onhover?: (t: string | null) => void
  } = $props()

  const H = 220
  const PAD_TOP = 44 // room for favicons and notes
  let width = $state(800)
  let el = $state<HTMLDivElement | null>(null)
  let hover = $state<number | null>(null)
  let dragStart = $state<number | null>(null)
  let dragEnd = $state<number | null>(null)
  let view = $state<[number, number] | null>(null)

  $effect(() => {
    if (!el) return
    const ro = new ResizeObserver(() => (width = el!.clientWidth))
    ro.observe(el)
    width = el.clientWidth
    return () => ro.disconnect()
  })

  const n = $derived(series.length)
  const lo = $derived(view ? view[0] : 0)
  const hi = $derived(view ? view[1] : Math.max(0, n - 1))
  const visible = $derived(series.slice(lo, hi + 1))
  const vn = $derived(hi - lo + 1)
  const max = $derived(Math.max(1, ...visible.map((p) => p.visitors)))
  // Revenue bars sit behind the spline on an independent scale, so a
  // single sale never squashes the traffic line.
  const hasRevenue = $derived(revenue.length === n && revenue.some((v) => v > 0))
  const revMax = $derived(Math.max(1, ...revenue))
  const ry = (v: number) => H - 1 - (v / revMax) * (H - PAD_TOP - 1) * 0.85
  const x = (i: number) => (vn <= 1 ? width / 2 : ((i - lo) / (hi - lo)) * width)
  const y = (v: number) => H - 1 - (v / max) * (H - PAD_TOP - 1)

  // Uniform cubic B-spline (the shape of d3's curveBasis): soft bells with
  // gentle shoulders, never overshooting below the baseline. The first and
  // last points are pinned so the ends meet the data.
  function spline(pts: [number, number][]): string {
    if (pts.length === 0) return ''
    if (pts.length === 1) return `M ${pts[0][0].toFixed(1)} ${pts[0][1].toFixed(1)}`
    // Duplicate the ends so the spline starts and finishes on the real values.
    const P = [pts[0], pts[0], ...pts, pts[pts.length - 1], pts[pts.length - 1]]
    let d = `M ${pts[0][0].toFixed(1)} ${pts[0][1].toFixed(1)}`
    for (let i = 1; i < P.length - 2; i++) {
      const [p0, p1, p2, p3] = [P[i - 1], P[i], P[i + 1], P[i + 2]]
      const c1x = (2 * p1[0] + p2[0]) / 3
      const c1y = (2 * p1[1] + p2[1]) / 3
      const c2x = (p1[0] + 2 * p2[0]) / 3
      const c2y = (p1[1] + 2 * p2[1]) / 3
      const ex = (p1[0] + 4 * p2[0] + p3[0]) / 6
      const ey = (p1[1] + 4 * p2[1] + p3[1]) / 6
      void p0
      d += ` C ${c1x.toFixed(1)} ${c1y.toFixed(1)} ${c2x.toFixed(1)} ${c2y.toFixed(1)} ${ex.toFixed(1)} ${ey.toFixed(1)}`
    }
    return d
  }
  const line = $derived(spline(visible.map((p, i) => [x(lo + i), y(p.visitors)])))
  const area = $derived(line ? `${line} L ${width} ${H} L ${x(lo)} ${H} Z` : '')
  // Compare mode: the other window as a dashed grey spline on the same scale.
  const hasPrevious = $derived(previous.length === n && n > 0)
  const prevLine = $derived(hasPrevious ? spline(visible.map((p, i) => [x(lo + i), y(previous[lo + i].visitors)])) : '')
  // Revenue is a second spline on its own scale, so one sale never
  // squashes the traffic line.
  const revLine = $derived(hasRevenue ? spline(visible.map((p, i) => [x(lo + i), ry(revenue[lo + i])])) : '')
  const revArea = $derived(revLine ? `${revLine} L ${width} ${H} L ${x(lo)} ${H} Z` : '')

  // Axis dots: every bucket for ≤ 48 points, otherwise thinned to ~24.
  const step = $derived(Math.max(1, Math.round(vn / 24)))
  const markerIdx = $derived(
    markers
      .map((m) => ({ ...m, i: series.findIndex((p) => p.t === m.t) }))
      .filter((m) => m.i >= lo && m.i <= hi),
  )
  // A note points at its own instant; when that fell between buckets it sits
  // on the first bucket that starts after it.
  const annotationIdx = $derived(
    annotations
      .map((a) => {
        const at = new Date(a.ts).getTime()
        let i = series.findIndex((p) => new Date(p.t).getTime() >= at)
        if (i < 0) i = n - 1
        return { a, i }
      })
      .filter((m) => m.i >= lo && m.i <= hi),
  )

  function indexAt(clientX: number) {
    const r = el!.getBoundingClientRect()
    const rel = Math.max(0, Math.min(1, (clientX - r.left) / r.width))
    return Math.max(lo, Math.min(hi, lo + Math.round(rel * (vn - 1))))
  }
  function move(e: PointerEvent) {
    if (!el || n === 0) return
    const i = indexAt(e.clientX)
    if (dragStart !== null) {
      dragEnd = i
      return
    }
    hover = i
    onhover?.(series[i]?.t ?? null)
  }
  function down(e: PointerEvent) {
    if (e.button !== 0 || n === 0 || vn < 3) return
    dragStart = indexAt(e.clientX)
    dragEnd = dragStart
    el?.setPointerCapture(e.pointerId)
  }
  function up(e: PointerEvent) {
    if (dragStart === null) return
    const end = dragEnd ?? dragStart
    if (Math.abs(end - dragStart) >= 2) view = [Math.min(dragStart, end), Math.max(dragStart, end)]
    dragStart = null
    dragEnd = null
    if (el?.hasPointerCapture(e.pointerId)) el.releasePointerCapture(e.pointerId)
  }
  function cancel() {
    dragStart = null
    dragEnd = null
  }
  function leave(e: PointerEvent) {
    // A touch pointer leaves as soon as the finger lifts; keep the last value visible.
    if (dragStart !== null || e.pointerType === 'touch') return
    hover = null
    onhover?.(null)
  }
  function resetZoom() {
    view = null
    hover = null
    onhover?.(null)
  }
  function addNote() {
    const t = (hover === null ? series[series.length - 1] : series[hover])?.t
    if (t) onannotate?.(t)
  }

  // The crosshair glides between buckets rather than jumping.
  const glide = new Tween(0, { duration: dur(160), easing: cubicOut })
  $effect(() => {
    if (hover !== null) glide.set(x(hover))
  })
  const hx = $derived(glide.current)
  const hp = $derived(hover === null ? null : series[hover])
  const hm = $derived(hover === null ? null : (markerIdx.find((m) => m.i === hover) ?? null))
  const ha = $derived(hover === null ? [] : annotationIdx.filter((m) => m.i === hover))
  // Keep the tooltip inside the chart.
  const tipLeft = $derived(hx + 200 > width ? hx - 200 : hx + 14)
  const uid = Math.random().toString(36).slice(2)
</script>

<div class="wrap">
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <div
    class="chart"
    class:dragging={dragStart !== null}
    bind:this={el}
    onpointermove={move}
    onpointerdown={down}
    onpointerup={up}
    onpointercancel={cancel}
    onpointerleave={leave}
    ondblclick={resetZoom}
  >
    <svg viewBox="0 0 {width} {H}" width={width} height={H} preserveAspectRatio="none" aria-hidden="true">
      <defs>
        <linearGradient id="fill-{uid}" x1="0" y1="0" x2="0" y2="1">
          <stop offset="0%" stop-color="var(--up-accent-line)" stop-opacity="0.22" />
          <stop offset="100%" stop-color="var(--up-accent-line)" stop-opacity="0" />
        </linearGradient>
        <linearGradient id="revfill-{uid}" x1="0" y1="0" x2="0" y2="1">
          <stop offset="0%" stop-color="var(--up-revenue)" stop-opacity="0.14" />
          <stop offset="100%" stop-color="var(--up-revenue)" stop-opacity="0" />
        </linearGradient>
        <clipPath id="future-{uid}"><rect x={hover === null ? 0 : hx} y="0" width={width} height={H} /></clipPath>
      </defs>
      {#if hasRevenue}
        <path d={revArea} fill="url(#revfill-{uid})" />
        <path d={revLine} fill="none" stroke="var(--up-revenue)" stroke-width="1.6" stroke-linejoin="round" stroke-linecap="round" opacity={hover === null ? 0.9 : 0.35} />
        {#if hover !== null}
          <path d={revLine} fill="none" stroke="var(--up-revenue)" stroke-width="1.6" stroke-linejoin="round" stroke-linecap="round" clip-path="url(#future-{uid})" />
        {/if}
      {/if}
      {#each markerIdx as m (m.t)}
        <line x1={x(m.i)} x2={x(m.i)} y1={PAD_TOP - 14} y2={y(series[m.i].visitors)} stroke="var(--up-border-control)" stroke-width="1" stroke-dasharray="2 4" />
      {/each}
      {#each annotationIdx as m (m.a.id)}
        <line x1={x(m.i)} x2={x(m.i)} y1={PAD_TOP - 18} y2={H} stroke={m.a.color || 'var(--up-accent-line)'} stroke-width="1" stroke-dasharray="3 3" opacity="0.65" />
      {/each}
      <path d={area} fill="url(#fill-{uid})" />
      {#if hasPrevious}
        <path d={prevLine} fill="none" stroke="var(--up-text-inactive)" stroke-width="1.6" stroke-dasharray="4 4" stroke-linejoin="round" stroke-linecap="round" opacity="0.8" />
      {/if}
      <!-- past: dimmed; future (from the crosshair onwards): full -->
      <path d={line} fill="none" stroke="var(--up-accent-line)" stroke-width="2" stroke-linejoin="round" stroke-linecap="round" opacity={hover === null ? 1 : 0.35} />
      {#if hover !== null}
        <path d={line} fill="none" stroke="var(--up-accent-line)" stroke-width="2" stroke-linejoin="round" stroke-linecap="round" clip-path="url(#future-{uid})" />
        <line x1={hx} x2={hx} y1={PAD_TOP - 20} y2={H} stroke="var(--up-ink)" stroke-width="1.2" />
      {/if}
    </svg>

    {#each markerIdx as m (m.t)}
      <div class="marker" style="left: {x(m.i)}px" title="{m.ref} · {fmtNum(m.visitors)} visitors">
        <Icon src={refIconURL(m.ref)} size={20} />
      </div>
    {/each}

    {#each annotationIdx as m (m.a.id)}
      <div class="ann-marker" style="left: {x(m.i)}px; --ann: {m.a.color || 'var(--up-accent-line)'}">
        <button type="button" class="ann-pin" aria-label="Note at {fmtExact(m.a.ts)}" title={m.a.text || fmtExact(m.a.ts)}>
          <span class="ann-stem"></span><span class="ann-dot"></span>
        </button>
        <span class="ann-tip">
          <span class="when">{fmtExact(m.a.ts)}</span>
          {#if m.a.text}<span class="ann-text">{m.a.text}</span>{/if}
        </span>
      </div>
    {/each}

    {#if dragStart !== null && dragEnd !== null && dragStart !== dragEnd}
      <div
        class="brush"
        style="left: {x(Math.min(dragStart, dragEnd))}px; width: {Math.abs(x(dragEnd) - x(dragStart))}px"
      ></div>
    {/if}

    <div class="chart-actions">
      {#if onannotate}<button type="button" class="mini" onclick={addNote}>+ Note{hover !== null ? ' here' : ''}</button>{/if}
      {#if view}<button type="button" class="mini" onclick={resetZoom}>Reset zoom</button>{/if}
    </div>

    {#if hp}
      <div class="tip" style="left: {tipLeft}px">
        <div class="when">{fmtPoint(hp.t, bucket, range)}</div>
        <div class="row"><span><i class="dot people"></i>People</span><b>{fmtNum(hp.visitors)}</b></div>
        <div class="row"><span><i class="dot views"></i>Views</span><b>{fmtNum(hp.pageviews)}</b></div>
        {#if hasRevenue}
          <div class="row"><span><i class="dot revenue"></i>Revenue</span><b>{fmtMoney(revenue[hover!] ?? 0, currency)}</b></div>
        {/if}
        {#if hasPrevious}
          <div class="row"><span><i class="dot prev"></i>Compare</span><b>{fmtNum(previous[hover!]?.visitors ?? 0)}</b></div>
        {/if}
        {#if hm}
          <div class="divider"></div>
          <div class="when">Notable referrer</div>
          <div class="row"><span><Icon src={refIconURL(hm.ref)} size={14} />{hm.ref}</span><b>{fmtNum(hm.visitors)}</b></div>
        {/if}
        {#each ha as m (m.a.id)}
          <div class="divider"></div>
          <div class="when"><i class="ann-swatch" style="--ann: {m.a.color || 'var(--up-accent-line)'}"></i>{fmtExact(m.a.ts)}</div>
          {#if m.a.text}<div class="ann-text">{m.a.text}</div>{/if}
        {/each}
      </div>
    {/if}
  </div>

  <div class="axis" style="width: {width}px">
    <span class="edge">{visible[0] ? fmtPoint(visible[0].t, bucket, range) : ''}</span>
    <div class="dots">
      {#each visible as p, j (p.t)}
        {#if j % step === 0 || j === vn - 1}
          <span class="tick" class:on={hover === lo + j} style="left: {x(lo + j)}px"></span>
        {/if}
      {/each}
      {#if hp}
        <span class="pill" style="left: {hx}px">{fmtPoint(hp.t, bucket, range)}</span>
      {/if}
    </div>
    <span class="edge">{range === '90m' || range === '24h' || range === '48h' ? 'Now' : 'Today'}</span>
  </div>
</div>

<style>
  /* Stay inside the content column; a 100vw breakout overflows by the scrollbar width. */
  .wrap { width: 100%; max-width: 100%; min-width: 0; display: flex; flex-direction: column; gap: 10px; }
  .chart { position: relative; width: 100%; height: 220px; touch-action: pan-y; cursor: crosshair; }
  .chart.dragging { cursor: ew-resize; }
  svg { display: block; overflow: visible; }
  .marker { position: absolute; top: 8px; transform: translateX(-50%); pointer-events: none; }
  .ann-marker { position: absolute; top: 0; transform: translateX(-50%); z-index: 2; }
  .ann-pin { display: flex; flex-direction: column; align-items: center; gap: 3px; background: none; border: 0; padding: 6px 8px; cursor: pointer; }
  .ann-stem { width: 1px; height: 20px; background: var(--ann); opacity: 0.75; }
  .ann-dot { width: 9px; height: 9px; border-radius: 50%; background: var(--ann); box-shadow: 0 0 0 2px var(--up-bg); }
  .ann-tip {
    position: absolute; top: 36px; left: 50%; transform: translateX(-50%);
    display: flex; flex-direction: column; gap: 4px; min-width: 130px; max-width: 220px;
    padding: 8px 10px; border-radius: var(--up-radius-tooltip);
    background: var(--up-surface-dark); color: var(--up-text-on-dark);
    border: 1px solid var(--up-divider-on-dark); box-shadow: var(--up-shadow-tooltip);
    font: var(--up-type-small); text-align: left; opacity: 0; visibility: hidden;
    transition: opacity 120ms ease-out; pointer-events: none; z-index: 4;
  }
  .ann-marker:hover .ann-tip, .ann-marker:focus-within .ann-tip { opacity: 1; visibility: visible; }
  .ann-text { line-height: 1.35; }
  .ann-swatch { display: inline-block; width: 7px; height: 7px; border-radius: 50%; background: var(--ann); margin-right: 6px; }
  .brush { position: absolute; top: 0; bottom: 0; background: var(--up-accent); opacity: 0.12; border-left: 1px solid var(--up-accent); border-right: 1px solid var(--up-accent); pointer-events: none; }
  .chart-actions { position: absolute; top: 4px; right: 6px; display: flex; gap: 6px; z-index: 3; }
  .mini { font: var(--up-type-caption); color: var(--up-text-muted); background: var(--up-bg); border: 1px solid var(--up-control-border); border-radius: var(--up-radius-pill); padding: 3px 8px; cursor: pointer; }
  .mini:hover { color: var(--up-ink); }
  .tip {
    position: absolute; top: 10px;
    background: var(--up-surface-dark); color: var(--up-text-on-dark);
    border: 1px solid var(--up-divider-on-dark); border-radius: var(--up-radius-tooltip);
    padding: 10px 12px; width: 176px; box-shadow: var(--up-shadow-tooltip); pointer-events: none;
    display: flex; flex-direction: column; gap: 6px; z-index: 3;
  }
  .when { font: var(--up-type-small); font-weight: 500; color: var(--up-text-on-dark-muted); }
  .row { display: flex; justify-content: space-between; font: var(--up-type-small); }
  .row span { display: inline-flex; align-items: center; gap: 7px; font-weight: 500; }
  .dot { width: 7px; height: 7px; border-radius: 50%; display: inline-block; }
  .dot.people { background: var(--up-accent-line); }
  .dot.views { background: var(--up-text-on-dark-muted); }
  .dot.revenue { background: var(--up-revenue); }
  .dot.prev { background: var(--up-text-inactive); }
  .axis { position: relative; display: flex; align-items: center; justify-content: space-between; height: 20px; box-sizing: border-box; }
  .edge { font: var(--up-type-caption); color: var(--up-text-muted); background: var(--up-bg); position: relative; z-index: 1; padding: 0 4px; }
  .dots { position: absolute; left: 0; right: 0; top: 0; height: 20px; }
  .tick { position: absolute; top: 8px; width: 4px; height: 4px; margin-left: -2px; border-radius: 50%; background: var(--up-border-control); }
  .tick.on { background: var(--up-ink); }
  .pill { position: absolute; top: 0; transform: translateX(-50%); background: var(--up-ink); color: var(--up-bg); font: var(--up-type-caption); font-weight: 600; padding: 3px 8px; border-radius: var(--up-radius-pill); white-space: nowrap; z-index: 2; }
  .divider { height: 1px; background: var(--up-divider-on-dark); margin: 2px 0; }
  @media (max-width: 600px) {
    .chart { height: 180px; }
  }
</style>

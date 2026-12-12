<script lang="ts">
  // Weekday x hour activity from the hourly rollups. Hours are UTC so the
  // buckets line up with the rest of the dashboard's daily rollups. Rows
  // are displayed starting at the effective first day of the week (the
  // user's own preference, else the system default); cells keep their
  // canonical Sunday-first weekday numbers from the API.
  import type { Activity, ActivityCell } from '../api'
  import { fmtNum } from '../format'
  import { weekdayOrder } from '../weekday'

  let { activity, firstWeekday = 0 }: { activity: Activity; firstWeekday?: number } = $props()
  const dayOrder = $derived(weekdayOrder(firstWeekday))

  const max = $derived(Math.max(1, ...activity.cells.map((c) => c.visitors)))
  const hasData = $derived(activity.total_visitors > 0 || activity.total_pageviews > 0)
  const hours = [0, 3, 6, 9, 12, 15, 18, 21]
  const legend = [0, 0.25, 0.5, 0.75, 1]

  let hover = $state<{ cell: ActivityCell; left: number; top: number } | null>(null)
  function show(e: Event, cell: ActivityCell) {
    const target = e.currentTarget as HTMLElement
    const wrap = target.closest('.grid-wrap')!.getBoundingClientRect()
    const r = target.getBoundingClientRect()
    hover = {
      cell,
      left: Math.max(84, Math.min(wrap.width - 84, r.left - wrap.left + r.width / 2)),
      top: r.top - wrap.top,
    }
  }
  function hide() {
    hover = null
  }
  const level = (v: number) => (v === 0 ? 0 : Math.max(0.12, v / max))
  const when = (c: ActivityCell) => `${activity.days[c.weekday]} ${String(c.hour).padStart(2, '0')}:00 UTC`
  const describe = (c: ActivityCell) =>
    `${when(c)}: ${fmtNum(c.visitors)} visitors, ${fmtNum(c.pageviews)} page views`
</script>

<div class="heatmap">
  {#if !hasData}
    <p class="empty">No activity in this window yet. Once visits arrive, their weekday and hour pattern will appear here.</p>
  {:else}
    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div class="grid-wrap" onpointerleave={hide}>
      <div class="grid" role="group" aria-label="Visitors by weekday and hour, UTC">
        <span class="corner"></span>
        {#each hours as h}
          <span class="hour-label" style="grid-column: {h + 2}">{String(h).padStart(2, '0')}</span>
        {/each}
        {#each dayOrder as w (w)}
          <span class="day-label">{activity.days[w]}</span>
          {#each activity.cells.slice(w * 24, w * 24 + 24) as cell (cell.hour)}
            <button
              type="button"
              class="cell"
              style="--level: {level(cell.visitors)}"
              aria-label={describe(cell)}
              onpointerenter={(e) => show(e, cell)}
              onfocus={(e) => show(e, cell)}
              onblur={hide}
            ></button>
          {/each}
        {/each}
      </div>
      {#if hover}
        <div class="tip" style="left: {hover.left}px; top: {hover.top}px">
          <div class="when">{when(hover.cell)}</div>
          <div class="row"><span>Visitors</span><b>{fmtNum(hover.cell.visitors)}</b></div>
          <div class="row"><span>Page views</span><b>{fmtNum(hover.cell.pageviews)}</b></div>
        </div>
      {/if}
    </div>

    <div class="foot">
      <span class="peak">
        Busiest: {activity.peak_weekday ?? '—'} {String(activity.peak_hour).padStart(2, '0')}:00 UTC · {fmtNum(activity.peak_visitors)} visitors
      </span>
      <span class="legend">
        Less
        {#each legend as l}
          <i style="--level: {l}"></i>
        {/each}
        More · visitors per hour
      </span>
    </div>
  {/if}
</div>

<style>
  .heatmap { width: 100%; min-width: 0; }
  .empty { font: var(--up-type-meta); color: var(--up-text-muted); margin: 0; }
  .grid-wrap { position: relative; padding-top: 42px; min-width: 0; }
  .grid {
    display: grid;
    grid-template-columns: 32px repeat(24, minmax(0, 1fr));
    gap: 2px;
    align-items: center;
  }
  .corner, .hour-label, .day-label { font: var(--up-type-caption); color: var(--up-text-muted); }
  .hour-label { text-align: center; }
  .day-label { padding-right: 4px; }
  .cell {
    position: relative;
    height: 18px;
    min-width: 0;
    padding: 0;
    border: 1px solid var(--up-border-hairline);
    border-radius: var(--up-radius-cell);
    background: color-mix(in srgb, var(--up-accent) calc(var(--level) * 100%), var(--up-nodata));
    cursor: default;
    transition: transform 120ms ease-out, box-shadow 120ms ease-out;
  }
  .cell:hover, .cell:focus-visible {
    transform: scale(1.18);
    box-shadow: 0 0 0 2px var(--up-bg), 0 0 0 3px var(--up-accent);
    outline: none;
    z-index: 1;
  }
  .tip {
    position: absolute;
    transform: translate(-50%, calc(-100% - 6px));
    background: var(--up-surface-dark);
    color: var(--up-text-on-dark);
    border: 1px solid var(--up-divider-on-dark);
    border-radius: var(--up-radius-tooltip);
    padding: 8px 10px;
    min-width: 150px;
    box-shadow: var(--up-shadow-tooltip);
    pointer-events: none;
    display: flex;
    flex-direction: column;
    gap: 4px;
    z-index: 2;
  }
  .when { font: var(--up-type-small); color: var(--up-text-on-dark-muted); }
  .row { display: flex; justify-content: space-between; gap: 14px; font: var(--up-type-small); }
  .row span { color: var(--up-text-on-dark-muted); }
  .foot {
    display: flex;
    align-items: center;
    justify-content: space-between;
    flex-wrap: wrap;
    gap: 8px;
    margin-top: 12px;
  }
  .peak { font: var(--up-type-small); color: var(--up-text-secondary); }
  .legend { display: inline-flex; align-items: center; gap: 3px; font: var(--up-type-caption); color: var(--up-text-muted); }
  .legend i {
    width: 10px;
    height: 10px;
    border-radius: 2px;
    background: color-mix(in srgb, var(--up-accent) calc(var(--level) * 100%), var(--up-nodata));
  }
  @media (max-width: 600px) {
    .grid { grid-template-columns: 26px repeat(24, minmax(0, 1fr)); gap: 1px; }
    .cell { height: 15px; }
  }
</style>

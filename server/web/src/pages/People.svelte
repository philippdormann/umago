<script lang="ts">
  // Identified-user explorer: people who explicitly called umago.identify().
  // Totals and cohorts come from the forever rollups; recent activity is
  // raw events within retention. Anonymous visitors never appear here.
  import { api, type CohortReport, type PersonProfile, type PersonRow, type Site } from '../lib/api'
  import { link } from '../lib/router.svelte'
  import { fmtExact, fmtNum } from '../lib/format'
  import Input from '../lib/ui/Input.svelte'

  let { id }: { id: string } = $props()

  let site = $state<Site | null>(null)
  let people = $state<PersonRow[] | null>(null)
  let cohorts = $state<CohortReport | null>(null)
  let profile = $state<PersonProfile | null>(null)
  let error = $state('')
  let query = $state('')
  let sort = $state('recent')
  let loadingProfile = false

  async function loadList() {
    try {
      const r = await api.people(id, { q: query.trim(), sort, limit: 100 })
      people = r.people
      error = ''
    } catch (e: any) {
      error = e.message
      people = []
    }
  }

  let debounceTimer: ReturnType<typeof setTimeout> | undefined
  $effect(() => {
    // Re-run the list when the search text or sort changes (debounced typing).
    void query
    void sort
    clearTimeout(debounceTimer)
    debounceTimer = setTimeout(() => void loadList(), 250)
    return () => clearTimeout(debounceTimer)
  })

  $effect(() => {
    api
      .site(id)
      .then((s) => (site = s))
      .catch(() => {})
    api
      .cohorts(id)
      .then((c) => (cohorts = c))
      .catch(() => {})
  })

  async function openProfile(distinctID: string) {
    if (loadingProfile) return
    loadingProfile = true
    try {
      profile = await api.person(id, distinctID)
    } catch (e: any) {
      error = e.message
    } finally {
      loadingProfile = false
    }
  }
</script>

<div class="people">
  <div class="head">
    <div>
      <h1>People</h1>
      <p class="muted">
        {#if site}
          Identified visitors on <a href={`/s/${id}`} onclick={link}>{site.domain}</a> — only people who explicitly
          called <code>identify()</code>. Anonymous visitors are day-salted and never tracked across days, so they
          cannot appear here or in cohorts.
        {:else}
          Identified visitors — only people who explicitly called <code>identify()</code>.
        {/if}
      </p>
    </div>
    <a class="back" href={`/s/${id}`} onclick={link}>← Analytics</a>
  </div>

  {#if error}<p class="error" role="alert">{error}</p>{/if}

  <section class="card" aria-label="Identified users">
    <div class="card-head">
      <h2>Identified users</h2>
      <div class="controls">
        <Input bind:value={query} placeholder="Search user id…" aria-label="Search user id" />
        <select bind:value={sort} aria-label="Sort users">
          <option value="recent">Recently seen</option>
          <option value="active">Most active</option>
          <option value="newest">Newest first-seen</option>
          <option value="longest">Most active days</option>
        </select>
      </div>
    </div>
    {#if people === null}
      <p class="muted">Loading…</p>
    {:else if people.length === 0}
      <p class="muted">
        Nobody has identified themselves on this site yet. Add <code>umago.identify('user-123')</code> after sign-in
        and people will appear here with forever-rollup history.
      </p>
    {:else}
      <div class="rows">
        {#each people as p (p.distinct_id)}
          <button type="button" class="row" class:selected={profile?.distinct_id === p.distinct_id} onclick={() => openProfile(p.distinct_id)}>
            <span class="uid">{p.distinct_id}</span>
            <span class="meta">{fmtNum(p.pageviews)} views · {fmtNum(p.events)} events · {p.active_days}d</span>
            <span class="meta dim">seen {p.first_seen} → {p.last_seen}</span>
          </button>
        {/each}
      </div>
    {/if}
  </section>

  {#if profile}
    <section class="card" aria-label="User profile">
      <div class="card-head">
        <h2>{profile.distinct_id}</h2>
        <span class="muted">first {profile.first_seen} · last {profile.last_seen}</span>
      </div>
      <div class="stats">
        <div><span class="v">{fmtNum(profile.pageviews)}</span><span class="k">page views</span></div>
        <div><span class="v">{fmtNum(profile.events)}</span><span class="k">events</span></div>
        <div><span class="v">{profile.active_days}</span><span class="k">active days</span></div>
        <div><span class="v">{fmtNum(profile.visits)}</span><span class="k">visits</span></div>
      </div>
      {#if profile.goal_hits.length}
        <p class="goals">
          Goals:
          {#each profile.goal_hits as g (g.goal_id)}
            <span class="chip">{g.goal_name} ×{g.conversions}</span>
          {/each}
        </p>
      {/if}
      <h3>Recent activity <span class="muted">(raw events, within retention)</span></h3>
      {#if profile.recent_events.length === 0}
        <p class="muted">No raw events retained any more — the totals above are from the forever rollups.</p>
      {:else}
        <ul class="activity">
          {#each profile.recent_events as e}
            <li>
              <span class="when">{fmtExact(e.ts)}</span>
              <span class="what">
                {#if e.kind === 'event'}<strong>{e.name}</strong>{:else}{e.path || '/'} {/if}
              </span>
              {#if e.props}
                <span class="props">
                  {#each e.props as kv}<span class="chip">{kv.key}={kv.value}</span>{/each}
                </span>
              {/if}
              {#if e.country}<span class="meta">{e.country}</span>{/if}
            </li>
          {/each}
        </ul>
      {/if}
    </section>
  {/if}

  <section class="card" aria-label="Cohort retention">
    <div class="card-head">
      <h2>Cohort retention</h2>
      {#if cohorts}
        <span class="muted">
          {cohorts.identified_users} identified users · {(cohorts.identified_pageviews_share * 100).toFixed(1)}% of
          pageviews in span
        </span>
      {/if}
    </div>
    <p class="muted small">
      Weekly cohorts by first-seen week. Bars show the share still active 0–11 weeks later; faded weeks have not
      elapsed yet. Cohorts under 30 users are marked — treat their retention as indicative, not exact.
    </p>
    {#if !cohorts}
      <p class="muted">Loading…</p>
    {:else if cohorts.cohorts.length === 0}
      <p class="muted">No identified users yet, so there are no cohorts.</p>
    {:else}
      <div class="cohorts">
        {#each cohorts.cohorts as c (c.week)}
          <div class="cohort">
            <div class="cohort-head">
              <strong>{c.week}</strong>
              <span>{fmtNum(c.users)} users{#if !c.reliable} <span class="warn" title="Fewer than 30 users: retention is indicative only">· small cohort</span>{/if}</span>
              <span class="meta">{c.active_days_avg.toFixed(1)} active days · {c.pageviews_per_user.toFixed(1)} views/user · {c.events_per_user.toFixed(1)} events/user</span>
            </div>
            <div class="retention" aria-hidden="true">
              {#each c.retention as r}
                <span
                  class="cell"
                  class:future={!r.observable}
                  style="opacity:{r.observable ? 0.25 + r.rate * 0.75 : 0.08}"
                  title="Week {r.week_offset}: {Math.round(r.rate * 100)}% active{r.observable ? '' : ' (not elapsed yet)'}"
                ></span>
              {/each}
            </div>
          </div>
        {/each}
      </div>
    {/if}
  </section>
</div>

<style>
  .people { display: flex; flex-direction: column; gap: 24px; max-width: 960px; }
  .head { display: flex; justify-content: space-between; align-items: flex-start; gap: 16px; }
  h1 { font-size: 28px; margin: 0 0 6px; }
  .muted { color: var(--up-text-muted); }
  .small { font-size: 12px; }
  .back { white-space: nowrap; }
  .card { border: 1px solid var(--up-border-control); border-radius: var(--up-radius-control); padding: 18px; display: flex; flex-direction: column; gap: 14px; }
  .card-head { display: flex; justify-content: space-between; align-items: baseline; gap: 12px; flex-wrap: wrap; }
  .card-head h2 { margin: 0; font-size: 17px; }
  .controls { display: flex; gap: 8px; align-items: center; }
  .controls select { font: inherit; font-size: 13px; padding: 6px 8px; }
  .rows { display: flex; flex-direction: column; }
  .row {
    display: flex; gap: 12px; align-items: baseline; text-align: left; width: 100%;
    background: none; border: none; border-bottom: 1px solid var(--up-border-control);
    padding: 10px 6px; cursor: pointer; font: inherit; color: inherit;
  }
  .row:last-child { border-bottom: none; }
  .row:hover, .row.selected { background: var(--up-surface-secondary, transparent); }
  .uid { font-weight: 600; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; max-width: 40%; }
  .meta { color: var(--up-text-muted); font-size: 12px; white-space: nowrap; }
  .meta.dim { margin-left: auto; }
  .stats { display: flex; gap: 28px; flex-wrap: wrap; }
  .stats .v { display: block; font-size: 22px; font-weight: 650; }
  .stats .k { color: var(--up-text-muted); font-size: 12px; }
  .chip { display: inline-block; border: 1px solid var(--up-border-control); border-radius: 999px; padding: 1px 8px; font-size: 12px; margin-right: 4px; }
  .activity { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 6px; }
  .activity li { display: flex; gap: 10px; align-items: baseline; flex-wrap: wrap; font-size: 13px; }
  .when { color: var(--up-text-muted); font-size: 12px; white-space: nowrap; }
  .warn { color: var(--up-degraded-strong, inherit); }
  .cohorts { display: flex; flex-direction: column; gap: 14px; }
  .cohort-head { display: flex; gap: 12px; align-items: baseline; flex-wrap: wrap; font-size: 13px; }
  .retention { display: flex; gap: 3px; margin-top: 6px; }
  .retention .cell { flex: 1; height: 14px; border-radius: 3px; background: var(--up-accent); min-width: 10px; }
  .error { color: var(--up-degraded-strong); }
</style>

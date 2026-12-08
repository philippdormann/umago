<script lang="ts">
  // Saved segments: apply, save the current view, edit and delete. Personal
  // segments belong to the signed-in user; site-wide ones are shared.
  import { api, OPERATORS, type Condition, type Dim, type Operator, type Segment } from '../api'
  import { confirmAction } from '../confirm.svelte'
  import { panel } from '../motion'
  import Button from './Button.svelte'
  import Input from './Input.svelte'
  import Modal from './Modal.svelte'

  let { siteID, conditions, apply, canWrite = true }: { siteID: string; conditions: Condition[]; apply: (next: Condition[]) => void; canWrite?: boolean } = $props()

  const DIMS: Dim[] = ['page', 'ref', 'entry', 'exit', 'channel', 'country', 'region', 'language', 'device', 'browser', 'os', 'title', 'hostname', 'tag', 'event', 'utm_source', 'utm_medium', 'utm_campaign', 'utm_content', 'utm_term', 'gclid', 'fbclid', 'msclkid', 'ttclid', 'li_fat_id', 'twclid', 'distinct_id']
  const label = (dim: Dim) => dim.replace(/_/g, ' ').replace(/^./, (c) => c.toUpperCase())

  let segments = $state<Segment[]>([])
  let error = $state('')
  let open = $state(false)
  let editor = $state(false)
  let editing = $state<Segment | null>(null)
  let name = $state('')
  let scope = $state<'user' | 'site'>('user')
  let rows = $state<Condition[]>([])
  let saving = $state(false)
  const shared = $derived(segments.filter((s) => s.scope === 'site'))
  const personal = $derived(segments.filter((s) => s.scope === 'user'))

  async function load() {
    try {
      segments = (await api.segments(siteID)).segments
      error = ''
    } catch (e: any) {
      segments = []
      error = e.message
    }
  }
  $effect(() => {
    load()
  })

  function use(seg: Segment) {
    apply(seg.conditions.map((c) => ({ ...c, values: [...c.values] })))
    open = false
  }
  function startSave() {
    editing = null
    name = ''
    scope = 'user'
    rows = conditions.map((c) => ({ ...c, values: [...c.values] }))
    error = ''
    editor = true
  }
  function startEdit(seg: Segment) {
    editing = seg
    name = seg.name
    scope = seg.scope
    rows = seg.conditions.map((c) => ({ ...c, values: [...c.values] }))
    error = ''
    editor = true
  }
  async function save() {
    if (!name.trim()) return (error = 'Give the segment a name so you can find it again.')
    if (!rows.length || rows.some((r) => !r.values.length)) return (error = 'Keep at least one condition with a value.')
    saving = true
    try {
      const seg = editing
        ? await api.updateSegment(editing.id, { name: name.trim(), conditions: rows })
        : await api.createSegment({ site_id: siteID, name: name.trim(), scope, conditions: rows })
      await load()
      editor = false
      use(seg)
    } catch (e: any) {
      error = e.message
    } finally {
      saving = false
    }
  }
  async function remove(seg: Segment) {
    const ok = await confirmAction({
      title: `Delete “${seg.name}”?`,
      message: 'The saved filters are removed. Your current dashboard view is not changed.',
      confirmLabel: 'Delete segment',
    })
    if (!ok) return
    try {
      await api.deleteSegment(seg.id)
      segments = segments.filter((s) => s.id !== seg.id)
    } catch (e: any) {
      error = e.message
    }
  }
  function setRow(i: number, patch: Partial<Condition>) {
    rows = rows.map((r, j) => (i === j ? { ...r, ...patch } : r))
  }
</script>

<div class="segments">
  <div class="bar">
    <button type="button" class="trigger" class:on={open} onclick={() => (open = !open)} aria-expanded={open}>
      Segments <span class="count">{segments.length}</span>
    </button>
    {#if conditions.length && canWrite}
      <button type="button" class="plain" onclick={startSave} title="Save the filters currently applied">Save current view</button>
    {/if}
  </div>

  {#if open}
    <div class="list" transition:panel>
      {#if shared.length}
        <div class="group">Site-wide</div>
        {#each shared as seg (seg.id)}
          <div class="item">
            <button type="button" class="name" onclick={() => use(seg)} title="Apply this segment">{seg.name}</button>
            {#if canWrite}
              <button type="button" class="icon" onclick={() => startEdit(seg)} title="Edit {seg.name}">Edit</button>
              <button type="button" class="icon danger" onclick={() => remove(seg)} title="Delete {seg.name}">Delete</button>
            {/if}
          </div>
        {/each}
      {/if}
      {#if personal.length}
        <div class="group">Personal</div>
        {#each personal as seg (seg.id)}
          <div class="item">
            <button type="button" class="name" onclick={() => use(seg)} title="Apply this segment">{seg.name}</button>
            {#if canWrite}
              <button type="button" class="icon" onclick={() => startEdit(seg)} title="Edit {seg.name}">Edit</button>
              <button type="button" class="icon danger" onclick={() => remove(seg)} title="Delete {seg.name}">Delete</button>
            {/if}
          </div>
        {/each}
      {/if}
      {#if !segments.length}
        <div class="empty">No saved segments yet. Apply some filters, then choose <strong>Save current view</strong>.</div>
      {/if}
      {#if error}<div class="err" role="alert">{error}</div>{/if}
    </div>
  {/if}
</div>

{#if editor}
  <Modal title={editing ? 'Edit segment' : 'Save segment'} subtitle="Named filters you can apply again from the dashboard." onclose={() => (editor = false)}>
    <div class="form">
      <label class="field">
        <span>Name</span>
        <Input bind:value={name} placeholder="e.g. Search visitors" aria-label="Segment name" />
      </label>
      {#if !editing}
        <label class="field">
          <span>Who can see it</span>
          <select bind:value={scope}>
            <option value="user">Only me</option>
            <option value="site">Everyone with access to this site</option>
          </select>
          <small>Personal segments stay private to your account.</small>
        </label>
      {/if}

      <div class="conditions">
        <div class="group">Filters (all must match)</div>
        {#each rows as row, i (i)}
          <div class="row">
            <select aria-label="Dimension" value={row.dim} onchange={(e) => setRow(i, { dim: e.currentTarget.value as Dim })}>
              {#each DIMS as dim}<option value={dim}>{label(dim)}</option>{/each}
            </select>
            <select aria-label="Operator" value={row.op} onchange={(e) => setRow(i, { op: e.currentTarget.value as Operator })}>
              {#each OPERATORS as op}<option value={op.value}>{op.label}</option>{/each}
            </select>
            <Input
              value={row.values.join(', ')}
              placeholder="Values, separated by commas"
              aria-label="Values"
              oninput={(e) => setRow(i, { values: e.currentTarget.value.split(',').map((v) => v.trim()).filter((v, j, all) => v === '' || all.indexOf(v) === j) })}
            />
            <button type="button" class="icon danger" onclick={() => (rows = rows.filter((_, j) => j !== i))} title="Remove this filter">×</button>
          </div>
        {/each}
        <button type="button" class="plain" onclick={() => (rows = [...rows, { dim: 'ref', op: 'is', values: [''] }])}>Add another filter</button>
      </div>

      {#if error}<div class="err" role="alert">{error}</div>{/if}
      <div class="actions">
        <Button variant="secondary" onclick={() => (editor = false)}>Cancel</Button>
        <Button onclick={save} disabled={saving}>{saving ? 'Saving…' : editing ? 'Save changes' : 'Save segment'}</Button>
      </div>
    </div>
  </Modal>
{/if}

<style>
  .segments { position: relative; }
  .bar { display: flex; align-items: center; gap: 10px; }
  .trigger, .plain { font: var(--up-type-meta); color: var(--up-text-muted); background: none; border: 0; cursor: pointer; padding: 0; }
  .trigger:hover, .trigger.on, .plain:hover { color: var(--up-accent); }
  .count { display: inline-flex; align-items: center; justify-content: center; min-width: 16px; height: 16px; padding: 0 4px; border-radius: 8px; background: var(--up-accent-tint); font-size: 10px; }
  .list { position: absolute; z-index: 30; top: calc(100% + 8px); left: 0; width: 300px; max-height: 360px; overflow: auto; padding: 8px; border: 1px solid var(--up-border-hairline); border-radius: var(--up-radius-card); background: var(--up-bg); box-shadow: 0 12px 32px rgb(0 0 0 / 18%); }
  .group { margin: 6px 4px 4px; font: var(--up-type-meta); color: var(--up-text-muted); text-transform: uppercase; letter-spacing: .06em; }
  .item { display: flex; align-items: center; gap: 4px; padding: 2px 4px; border-radius: 6px; }
  .item:hover { background: var(--up-bg-hover); }
  .name { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; text-align: left; padding: 6px 4px; font: var(--up-type-meta); color: var(--up-ink); background: none; border: 0; cursor: pointer; }
  .icon { padding: 4px 6px; font: var(--up-type-meta); color: var(--up-text-muted); background: none; border: 0; cursor: pointer; }
  .icon:hover { color: var(--up-accent); }
  .icon.danger:hover { color: var(--up-degraded-strong); }
  .empty, .err { padding: 10px 4px; font: var(--up-type-meta); color: var(--up-text-muted); }
  .err { color: var(--up-degraded-strong); }
  .form { display: flex; flex-direction: column; gap: 18px; }
  .field { display: flex; flex-direction: column; gap: 6px; font: var(--up-type-meta); color: var(--up-text-muted); }
  .field small { font: var(--up-type-meta); opacity: .8; }
  select, .row :global(input) { width: 100%; padding: 8px 10px; border: 1px solid var(--up-control-border); border-radius: var(--up-radius-control); background: var(--up-bg); color: var(--up-ink); font: var(--up-type-meta); }
  .conditions { display: flex; flex-direction: column; gap: 8px; }
  .row { display: grid; grid-template-columns: 1fr 1fr 1.6fr auto; gap: 6px; align-items: center; }
  .actions { display: flex; justify-content: flex-end; gap: 8px; }
</style>

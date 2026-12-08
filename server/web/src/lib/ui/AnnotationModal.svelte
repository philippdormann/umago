<script lang="ts">
  // Add, edit and delete the notes pinned to moments on the chart.
  import { api, type Annotation } from '../api'
  import { fmtExact } from '../format'
  import { confirmAction } from '../confirm.svelte'
  import Modal from './Modal.svelte'

  let {
    siteId,
    annotations,
    initialTs = '',
    onclose,
    onchanged,
  }: {
    siteId: string
    annotations: Annotation[]
    initialTs?: string
    onclose: () => void
    onchanged: () => void
  } = $props()

  const toLocalInput = (iso: string) => {
    const d = new Date(iso)
    if (isNaN(d.getTime())) return ''
    return new Date(d.getTime() - d.getTimezoneOffset() * 60000).toISOString().slice(0, 16)
  }
  const fromLocalInput = (value: string) => new Date(value).toISOString()

  let editing = $state<string | null>(null)
  let when = $state('')
  let initialized = false
  $effect(() => {
    if (initialized) return
    initialized = true
    when = toLocalInput(initialTs || new Date().toISOString())
  })
  let text = $state('')
  let color = $state('')
  let busy = $state(false)
  let error = $state('')
  const palette = ['', '#6366f1', '#22c55e', '#f59e0b', '#ef4444', '#ec4899', '#0ea5e9']

  async function save() {
    if (!when) {
      error = 'Pick a date and time.'
      return
    }
    busy = true
    error = ''
    try {
      const input = { ts: fromLocalInput(when), text, color }
      if (editing) await api.updateAnnotation(siteId, editing, input)
      else await api.createAnnotation(siteId, input)
      onchanged()
      onclose()
    } catch (e: any) {
      error = e.message ?? 'Could not save the note'
    } finally {
      busy = false
    }
  }

  function edit(a: Annotation) {
    editing = a.id
    when = toLocalInput(a.ts)
    text = a.text
    color = a.color
    error = ''
  }

  async function remove(a: Annotation) {
    const ok = await confirmAction({
      title: 'Delete this note?',
      message: a.text || `Note at ${fmtExact(a.ts)}`,
      confirmLabel: 'Delete',
    })
    if (!ok) return
    try {
      await api.deleteAnnotation(siteId, a.id)
      if (editing === a.id) {
        editing = null
        text = ''
        color = ''
      }
      onchanged()
    } catch (e: any) {
      error = e.message ?? 'Could not delete the note'
    }
  }
</script>

<Modal
  title={editing ? 'Edit chart note' : 'New chart note'}
  subtitle="A note sticks to this moment on the traffic chart."
  onclose={onclose}
>
  {#snippet children()}
    <div class="form">
      {#if error}<div class="bad" role="alert">{error}</div>{/if}
      <label class="field">
        <span>At</span>
        <input type="datetime-local" bind:value={when} />
      </label>
      <label class="field">
        <span>Note <small>optional</small></span>
        <textarea bind:value={text} maxlength="500" rows="3" placeholder="What happened here?"></textarea>
      </label>
      <div class="field">
        <span>Marker colour</span>
        <div class="swatches">
          {#each palette as c (c)}
            <button
              type="button"
              class="swatch"
              class:on={color === c}
              class:accent={c === ''}
              style={c ? `background:${c}` : ''}
              aria-label={c ? `Colour ${c}` : 'Accent colour'}
              onclick={() => (color = c)}
            ></button>
          {/each}
          <input type="color" aria-label="Custom marker colour" value={color || '#6366f1'} oninput={(e) => (color = e.currentTarget.value)} />
        </div>
      </div>
      <div class="actions">
        {#if editing}
          <button type="button" class="plain" onclick={() => { editing = null; text = ''; color = '' }}>Cancel edit</button>
        {/if}
        <button type="button" class="primary" disabled={busy} onclick={save}>{busy ? 'Saving…' : editing ? 'Save changes' : 'Add note'}</button>
      </div>

      {#if annotations.length}
        <div class="list">
          <div class="list-title">Notes in this range</div>
          {#each [...annotations].reverse() as a (a.id)}
            <div class="row">
              <span class="pin" style="background: {a.color || 'var(--up-accent)'}"></span>
              <div class="body">
                <div class="when">{fmtExact(a.ts)}</div>
                {#if a.text}<div class="text">{a.text}</div>{/if}
              </div>
              <button type="button" class="plain" onclick={() => edit(a)}>Edit</button>
              <button type="button" class="plain danger" onclick={() => remove(a)}>Delete</button>
            </div>
          {/each}
        </div>
      {/if}
    </div>
  {/snippet}
</Modal>

<style>
  .form { display: flex; flex-direction: column; gap: 14px; }
  .field { display: flex; flex-direction: column; gap: 6px; font: var(--up-type-meta); color: var(--up-text-muted); }
  .field span small { opacity: 0.7; }
  .field input, .field textarea {
    font: var(--up-type-meta); color: var(--up-ink); background: var(--up-bg);
    border: 1px solid var(--up-control-border); border-radius: var(--up-radius-control);
    padding: 7px 9px; width: 100%; box-sizing: border-box; resize: vertical;
  }
  .swatches { display: flex; align-items: center; gap: 8px; }
  .swatch { width: 22px; height: 22px; border-radius: 50%; border: 2px solid transparent; cursor: pointer; }
  .swatch.accent { background: var(--up-accent); }
  .swatch.on { border-color: var(--up-ink); }
  .swatches input[type='color'] { width: 26px; height: 26px; padding: 0; border: 0; background: none; cursor: pointer; }
  .actions { display: flex; justify-content: flex-end; gap: 10px; align-items: center; }
  .primary, .plain {
    font: var(--up-type-ui); cursor: pointer; border-radius: var(--up-radius-control);
    padding: 7px 12px; border: 1px solid var(--up-control-border); background: var(--up-bg); color: var(--up-ink);
  }
  .primary { background: var(--up-accent); border-color: var(--up-accent); color: var(--up-text-on-accent, #fff); font-weight: 600; }
  .primary:disabled { opacity: 0.5; cursor: not-allowed; }
  .plain.danger { color: var(--up-danger, #ef4444); }
  .bad { font: var(--up-type-small); color: var(--up-danger, #ef4444); }
  .list { border-top: 1px solid var(--up-border); padding-top: 10px; display: flex; flex-direction: column; gap: 4px; }
  .list-title { font: var(--up-type-meta); color: var(--up-text-muted); margin-bottom: 4px; }
  .row { display: flex; align-items: center; gap: 10px; }
  .pin { width: 8px; height: 8px; border-radius: 50%; flex: none; }
  .body { flex: 1; min-width: 0; }
  .when { font: var(--up-type-caption); color: var(--up-text-muted); }
  .text { font: var(--up-type-small); color: var(--up-ink); overflow-wrap: anywhere; }
</style>

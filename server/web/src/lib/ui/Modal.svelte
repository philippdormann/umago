<script lang="ts">
  // Centered dialog over a dimmed backdrop. Closes on Escape, on the
  // backdrop, or via the × button.
  import type { Snippet } from 'svelte'
  import * as Dialog from '$lib/components/ui/dialog/index.js'

  let { title, subtitle = '', onclose, children }: { title: string; subtitle?: string; onclose: () => void; children: Snippet } = $props()

  let content = $state<HTMLElement | null>(null)
  let restoreFocusTo: HTMLElement | null = null

  const focusableSelector =
    'a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'

  function focusFirst() {
    const target = content?.querySelector<HTMLElement>(focusableSelector) ?? content
    target?.focus()
  }

  function handleOpenAutoFocus() {
    // Focus the first focusable element in the body. If the content has none
    // (or it is hidden), the dialog primitive's own focus handling takes over.
    const active = document.activeElement
    restoreFocusTo = active instanceof HTMLElement && active !== document.body ? active : null
    focusFirst()
  }

  function handleCloseAutoFocus(event: Event) {
    // Return focus to whatever opened the modal instead of letting the
    // browser fall back to <body>.
    event.preventDefault()
    if (restoreFocusTo?.isConnected) restoreFocusTo.focus()
    restoreFocusTo = null
  }
</script>

<Dialog.Root open onOpenChange={(o) => !o && onclose()}>
  <Dialog.Content
    bind:ref={content}
    onOpenAutoFocus={handleOpenAutoFocus}
    onCloseAutoFocus={handleCloseAutoFocus}
    class="max-w-[560px] gap-0 p-0 sm:max-w-[560px]"
  >
    <Dialog.Header class="flex-row items-start justify-between gap-4 p-5 pb-0 text-left">
      <div>
        <Dialog.Title class="text-sm font-bold">{title}</Dialog.Title>
        {#if subtitle}<Dialog.Description class="mt-0.5 text-[13px]">{subtitle}</Dialog.Description>{/if}
      </div>
    </Dialog.Header>
    <!-- pt-3 (was header pb-3): keeps the first field's focus ring inside this
         scroll box instead of clipping it at the top edge. scroll-p-3 does the
         same when a focused field is scrolled to any edge of a tall modal. -->
    <div class="max-h-[min(80vh,720px)] scroll-p-3 overflow-auto px-5 pt-3 pb-5">{@render children()}</div>
  </Dialog.Content>
</Dialog.Root>

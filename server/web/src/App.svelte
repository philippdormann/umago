<script lang="ts">
  import { api, setLoginHandler } from './lib/api'
  import { router, link } from './lib/router.svelte'
  import Logo from './lib/ui/Logo.svelte'
  import Login from './pages/Login.svelte'
  import Sites from './pages/Sites.svelte'
  import Site from './pages/Site.svelte'
  import People from './pages/People.svelte'
  import Settings from './pages/Settings.svelte'
  import Share from './pages/Share.svelte'
  import { setBaseAccent } from './lib/accent'
  import { setScriptName } from './lib/script.svelte'
  import ConfirmHost from './lib/ui/ConfirmHost.svelte'
  import ToastHost from './lib/ui/ToastHost.svelte'
  import { pageIn } from './lib/motion'
  import { ModeWatcher } from 'mode-watcher'
  import { tick } from 'svelte'

  let authRequired = $state(false)
  let needsLogin = $state<boolean | null>(null)
  let title = $state('Umago')
  // Role from /auth/me: the system-settings gear is admins-only (an empty
  // role in open mode counts as admin, matching the settings page itself).
  let meRole = $state('')
  const showSystemSettings = $derived(!meRole || meRole === 'admin')

  // Accent and title are public so the login screen matches too. The accent
  // needs no re-derivation on an OS theme flip: accent.ts stores both theme
  // variants and app.css binds them to the .dark class (see accent.ts for
  // why recomputing from a media-query listener raced ModeWatcher).
  $effect(() => {
    api
      .theme()
      .then((t) => {
        setBaseAccent(t.accent)
        if (t.script_name) setScriptName(t.script_name)
        title = t.title || 'Umago'
      })
      .catch(() => {})
  })

  async function boot() {
    try {
      const me = await api.me()
      authRequired = me.auth_required
      meRole = me.role ?? ''
      needsLogin = me.auth_required && !me.authenticated
    } catch {
      needsLogin = true
    }
  }
  $effect(() => {
    setLoginHandler(() => (needsLogin = true))
    boot()
    return () => setLoginHandler(null)
  })
  async function signOut() {
    await api.logout().catch(() => {})
    meRole = ''
    needsLogin = true
  }
  const route = $derived(router.route)

  let main = $state<HTMLElement | null>(null)
  function skipToMain(e: MouseEvent) {
    e.preventDefault()
    if (!main) return
    main.focus({ preventScroll: true })
    main.scrollIntoView()
  }
  const ROUTE_TITLES: Record<string, string> = {
    sites: 'Websites', site: 'Analytics', people: 'People', settings: 'Settings', profile: 'My profile',
    share: 'Shared dashboard', notfound: 'Not found',
  }
  // Move focus into the boundary fallback so screen readers announce the error.
  function focusOnMount(node: HTMLElement) {
    node.focus()
  }
  let initialPath = router.path
  $effect(() => {
    const path = router.path
    const name = router.route.name
    // Site and Share replace this with the site name once it is loaded.
    if (name !== 'site' && name !== 'share') {
      document.title = needsLogin ? 'Sign in · Umago' : `${ROUTE_TITLES[name] || 'Umago'} · Umago`
    }
    if (path === initialPath) return
    initialPath = path
    // Client-side navigation swaps the content under a still-focused link.
    void tick().then(() => main?.focus({ preventScroll: true }))
  })
</script>

<ModeWatcher />
<a href="#main" class="skip-link" onclick={skipToMain}>Skip to content</a>
<div class="page" class:wide={route.name === 'site'}>
  <header>
    <a href="/" onclick={link} class="brand"><Logo {title} crumb={route.name === 'site' ? 'Analytics' : route.name === 'settings' ? 'Settings' : route.name === 'profile' ? 'My profile' : ''} /></a>
    <div class="right">
      {#if route.name !== 'sites'}<a href="/" onclick={link}>← Websites</a>{/if}
      {#if needsLogin === false && route.name !== 'profile'}
        <a href="/profile" onclick={link} class="gear" title="My profile" aria-label="My profile">
          <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M19 21v-2a4 4 0 0 0-4-4H9a4 4 0 0 0-4 4v2" /><circle cx="12" cy="7" r="4" /></svg>
        </a>
      {/if}
      {#if needsLogin === false && showSystemSettings && route.name !== 'settings'}
        <a href="/settings" onclick={link} class="gear" title="System settings" aria-label="System settings">
          <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="3" /><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 1 1-4 0v-.09a1.65 1.65 0 0 0-1.08-1.51 1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06A1.65 1.65 0 0 0 4.68 15a1.65 1.65 0 0 0-1.51-1H3a2 2 0 1 1 0-4h.09A1.65 1.65 0 0 0 4.6 8.9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06A1.65 1.65 0 0 0 8.9 4.6a1.65 1.65 0 0 0 1-1.51V3a2 2 0 1 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06A1.65 1.65 0 0 0 19.4 8.9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 1 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z" /></svg>
        </a>
      {/if}
      {#if authRequired && needsLogin === false}<button type="button" class="plain" onclick={signOut}>Sign out</button>{/if}
    </div>
  </header>

  <main id="main" bind:this={main} tabindex="-1" class="body">
    <svelte:boundary>
      {#if route.name === 'share'}
        <Share slug={route.params.slug} />
      {:else if needsLogin}
        <Login onsuccess={boot} />
      {:else if needsLogin === false}
        {#key router.path}
          <div in:pageIn class="route">
            {#if route.name === 'sites'}
              <Sites />
            {:else if route.name === 'site'}
              <Site id={route.params.id} />
            {:else if route.name === 'people'}
              <People id={route.params.id} />
            {:else if route.name === 'settings'}
              <Settings ontitle={(t) => (title = t || 'Umago')} />
            {:else if route.name === 'profile'}
              <Settings section="profile" ontitle={(t) => (title = t || 'Umago')} />
            {:else}
              <p class="muted">Nothing here. <a href="/" onclick={link}>Back to websites</a>.</p>
            {/if}
          </div>
        {/key}
      {/if}
      {#snippet failed()}
        <div class="route-error" role="alert" tabindex="-1" use:focusOnMount>
          <p>This page could not be displayed.</p>
          <button type="button" onclick={() => window.location.reload()}>Reload</button>
        </div>
      {/snippet}
    </svelte:boundary>
  </main>
  <ConfirmHost />
  <ToastHost />
</div>

<style>
  /* Site dashboard: wide enough that two-column breakdown cards fit their
     tab rows (Sources alone has seven tabs) on a desktop display. */
  .page.wide { --up-page-max: 1280px; gap: 36px; }
  header { display: flex; align-items: center; justify-content: space-between; gap: 16px; min-width: 0; }
  .brand { color: inherit; }
  .right { display: flex; align-items: center; gap: 18px; font: var(--up-type-ui); white-space: nowrap; flex-shrink: 0; }
  .plain { background: none; border: none; padding: 0; cursor: pointer; font: var(--up-type-ui); color: var(--up-text-muted); }
  .plain:hover { color: var(--up-ink); }
  .gear { display: inline-flex; align-items: center; justify-content: center; min-width: 24px; min-height: 24px; color: var(--up-text-muted); }
  .gear:hover { color: var(--up-ink); }
  main.body { display: flex; flex-direction: column; }
  main.body:focus:not(:focus-visible) { outline: none; }
  .route { display: flex; flex-direction: column; gap: 36px; }
  .route-error {
    display: flex; align-items: center; gap: 16px;
    padding: 20px; border: 1px solid var(--up-border-control); border-radius: var(--up-radius-control);
  }
  .route-error button { font: var(--up-type-ui); }
  .skip-link {
    position: fixed;
    left: 12px;
    top: -60px;
    z-index: 200;
    padding: 10px 14px;
    border-radius: var(--up-radius-control);
    background: var(--up-surface-dark);
    color: var(--up-text-on-dark);
    font: var(--up-type-ui);
  }
  .skip-link:focus { top: 12px; }
  @media (max-width: 480px) {
    .right { flex-shrink: 1; flex-wrap: wrap; justify-content: flex-end; white-space: normal; }
  }
</style>

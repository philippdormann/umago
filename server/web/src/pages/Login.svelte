<script lang="ts">
  import { api, type AuthProviders } from '../lib/api'
  import { credentialJSON, requestOptions, supportsWebAuthn } from '../lib/webauthn'
  import Input from '../lib/ui/Input.svelte'
  import Button from '../lib/ui/Button.svelte'

  let { onsuccess }: { onsuccess: () => void } = $props()
  let username = $state('')
  let password = $state('')
  let showPassword = $state(false)
  let code = $state('')
  let challenge = $state('')
  let error = $state('')
  let busy = $state(false)

  $effect(() => {
    // The password form is replaced by the code form; move focus with it.
    if (challenge) document.getElementById('code')?.focus()
  })

  async function submit() {
    busy = true
    error = ''
    try {
      const r = await api.login(username, password)
      if (r.requires_2fa && r.challenge) {
        challenge = r.challenge
        code = ''
      } else {
        onsuccess()
      }
    } catch (e: any) {
      error = e.status === 401 ? 'Wrong username or password.' : e.message
      password = ''
    } finally {
      busy = false
    }
  }

  let providers = $state<AuthProviders | null>(null)
  $effect(() => {
    api.providers().then((p) => (providers = p)).catch(() => {})
  })

  async function passkeyLogin() {
    busy = true
    error = ''
    try {
      const { session_id, options } = await api.webauthnLoginBegin(username.trim() || undefined)
      const cred = (await navigator.credentials.get({ publicKey: requestOptions(options) })) as PublicKeyCredential
      if (!cred) throw new Error('No passkey used.')
      await api.webauthnLoginFinish(session_id, credentialJSON(cred))
      onsuccess()
    } catch (e: any) {
      error = e?.name === 'NotAllowedError' ? 'Passkey sign-in was cancelled.' : (e.message ?? 'Passkey sign-in failed.')
    } finally {
      busy = false
    }
  }

  async function verify() {
    busy = true
    error = ''
    try {
      await api.verify2FA(challenge, code.trim())
      onsuccess()
    } catch {
      error = 'Wrong code. Try again or use a backup code.'
      code = ''
    } finally {
      busy = false
    }
  }
</script>

<div class="login">
  <h1>Sign in</h1>
  {#if !challenge}
    <p class="secondary">Use your Umago account. The first account comes from the server's environment.</p>
    <form
      onsubmit={(e) => {
        e.preventDefault()
        submit()
      }}
    >
      <Input id="username" bind:value={username} placeholder="Username" aria-label="Username" autocomplete="username" required aria-invalid={!!error} aria-describedby={error ? 'login-error' : undefined} />
      <div class="pw">
        <Input id="password" bind:value={password} placeholder="Password" aria-label="Password" type={showPassword ? 'text' : 'password'} autocomplete="current-password" required aria-invalid={!!error} aria-describedby={error ? 'login-error' : undefined} />
        <button type="button" class="toggle" aria-label={showPassword ? 'Hide password' : 'Show password'} aria-pressed={showPassword} onclick={() => (showPassword = !showPassword)}>
          {showPassword ? 'Hide' : 'Show'}
        </button>
      </div>
      {#if error}<p id="login-error" class="error" role="alert">{error}</p>{/if}
      <Button type="submit" disabled={busy || !username || !password}>{busy ? 'Signing in' : 'Sign in'}</Button>
    </form>
    {#if providers?.webauthn.enabled && supportsWebAuthn()}
      <Button variant="secondary" disabled={busy} onclick={passkeyLogin}>Sign in with passkey</Button>
    {/if}
    {#if providers?.oidc.enabled}
      <a class="sso" href="/api/v1/auth/oidc/login">Sign in with SSO</a>
    {/if}
  {:else}
    <p class="secondary">Two-factor check for {username}. Enter a code from your authenticator app or a backup code.</p>
    <form
      onsubmit={(e) => {
        e.preventDefault()
        verify()
      }}
    >
      <Input id="code" bind:value={code} placeholder="123456" aria-label="Two-factor code" autocomplete="one-time-code" inputmode="numeric" required mono aria-invalid={!!error} aria-describedby={error ? 'login-error' : undefined} />
      {#if error}<p id="login-error" class="error" role="alert">{error}</p>{/if}
      <Button type="submit" disabled={busy || !code.trim()}>{busy ? 'Verifying' : 'Verify'}</Button>
      <button
        type="button"
        class="plain"
        onclick={() => {
          challenge = ''
          code = ''
          password = ''
        }}>← Back</button
      >
    </form>
  {/if}
</div>

<style>
  .login { max-width: 320px; width: 100%; margin: 8vh auto 0; display: flex; flex-direction: column; gap: 12px; text-align: center; }
  .pw { position: relative; display: flex; }
  .pw :global(input) { padding-right: 56px; width: 100%; }
  .toggle { position: absolute; right: 4px; top: 50%; transform: translateY(-50%); background: none; border: none; padding: 6px 8px; cursor: pointer; font: var(--up-type-small); color: var(--up-text-muted); }
  .toggle:hover { color: var(--up-ink); }
  h1 { font: var(--up-type-setting); }
  p { font: var(--up-type-meta); line-height: 1.5; }
  form { display: flex; flex-direction: column; gap: var(--up-space-3); margin-top: 8px; text-align: left; }
  .error { color: var(--up-degraded-strong); text-align: center; }
  .plain { background: none; border: none; padding: 0; cursor: pointer; font: var(--up-type-ui); color: var(--up-text-muted); align-self: center; }
  .plain:hover { color: var(--up-ink); }
  .sso { font: var(--up-type-ui); color: var(--up-text-muted); text-align: center; text-decoration: none; }
  .sso:hover { color: var(--up-ink); }
</style>

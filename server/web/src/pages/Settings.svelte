<script lang="ts">
  // Two pages share this component, split by who a setting belongs to:
  // section="system" (/settings, admins only): overview, appearance, retention,
  // data import/export, users, teams, location, API keys + MCP endpoint switch.
  // section="profile" (/profile, everyone): signed-in identity, 2FA, passkeys,
  // sessions and the user's own MCP tokens.
  import { api, IMPORT_FORMATS, type APIKey, type GeneralSettings, type GeoIPStatus, type ImportFormat, type ImportJob, type ImportPreview, type Member, type PasskeyCredential, type SessionInfo, type Site, type Status, type Team, type Token, type User } from '../lib/api'
  import { creationOptions, credentialJSON, supportsWebAuthn, webauthnErrorMessage } from '../lib/webauthn'
  import { fmtAgo, fmtExact, fmtNum, fmtUntil } from '../lib/format'
  import { isHex, setBaseAccent } from '../lib/accent'
  import { panel, reorder } from '../lib/motion'
  import Input from '../lib/ui/Input.svelte'
  import Button from '../lib/ui/Button.svelte'
  import Switch from '../lib/ui/Switch.svelte'
  import Segment from '../lib/ui/Segment.svelte'
  import Swatches from '../lib/ui/Swatches.svelte'
  import MetricStat from '../lib/ui/MetricStat.svelte'
  import BrandIcon from '../lib/ui/BrandIcon.svelte'
  import Modal from '../lib/ui/Modal.svelte'
  import * as Tabs from '../lib/components/ui/tabs/index.js'
  import { confirmAction } from '../lib/confirm.svelte'
  import { pushToast } from '../lib/toast.svelte'
  import { createCopyFeedback } from '../lib/clipboard.svelte'
  import { createKeyedDebouncer } from '../lib/debounce'
  import { WEEKDAYS, clampFirstWeekday, weekdayLabel } from '../lib/weekday'

  let { ontitle, section = 'system' }: { ontitle: (t: string) => void; section?: 'system' | 'profile' } = $props()
  const isProfile = $derived(section === 'profile')
  let status = $state<Status | null>(null)
  let settings = $state<GeneralSettings | null>(null)
  let tokens = $state<Token[]>([])
  let envToken = $state(false)
  let error = $state('')
  let tokenName = $state('')
  let minted = $state<{ name: string; secret: string } | null>(null)
  const copyFeedback = createCopyFeedback()
  let me = $state<{ username?: string; user_id?: string; role?: string; first_weekday?: number; first_weekday_system?: number; first_weekday_user?: number | null }>({})
  // Own first day of the week as a select value: '' follows the system
  // default, '0'-'6' pins a day.
  let myFirstWeekday = $state('')
  // Profile renders once its own (per-user) data has loaded; system waits
  // for status+settings below.
  let profileLoaded = $state(false)
  const isAdmin = $derived(!me.role || me.role === 'admin')
  // Tabs (shadcn Tabs) are deep-linked via location.hash so a tab survives
  // reload and back/forward. Each page owns its tabs; a hash belonging to
  // the other page redirects there (legacy pre-split links keep working).
  const SYSTEM_TABS = ['general', 'api-access', 'users', 'teams', 'location'] as const
  const PROFILE_TABS = ['profile', 'tokens'] as const
  function rawHash(): string {
    return typeof location === 'undefined' ? '' : location.hash.replace(/^#/, '')
  }
  // Where does a hash for the other page live? Null when it belongs here.
  function crossPageTarget(h: string): string | null {
    if (isProfile) {
      if ((SYSTEM_TABS as readonly string[]).includes(h) || h === 'keys' || h === 'api-keys' || h === 'appearance' || h === 'retention' || h === 'data') return `/settings#${h}`
      return null
    }
    if (h === 'tokens') return '/profile#tokens'
    if (h === 'access' || h === 'security' || h === 'profile') return '/profile#profile'
    return null
  }
  function tabFromHash(): string {
    const h = rawHash()
    if (isProfile) return h === 'tokens' ? 'tokens' : 'profile'
    if (h === 'api-access' || h === 'keys' || h === 'api-keys') return 'api-access'
    return (SYSTEM_TABS as readonly string[]).includes(h) ? h : 'general'
  }
  // Old #keys links should land on the API keys section, not at its top.
  // Captured once from the initial hash; cleared after use.
  let pendingCredSection = $state(rawHash() === 'keys' || rawHash() === 'api-keys' ? 'api-keys' : null)
  let tab = $state<string>(tabFromHash())
  $effect(() => {
    const target = crossPageTarget(rawHash())
    if (target) location.replace(target)
  })
  $effect(() => {
    if (tab !== 'api-access' || !pendingCredSection) return
    const section = pendingCredSection
    pendingCredSection = null
    requestAnimationFrame(() => document.getElementById(section)?.scrollIntoView({ block: 'start' }))
  })
  $effect(() => {
    const onHash = () => {
      const target = crossPageTarget(rawHash())
      if (target) {
        location.replace(target)
        return
      }
      const next = tabFromHash()
      if (next !== tab) tab = next
    }
    window.addEventListener('hashchange', onHash)
    return () => window.removeEventListener('hashchange', onHash)
  })
  // System settings are admins only: send everyone else to their profile
  // instead of rendering controls the API would refuse.
  $effect(() => {
    if (!isProfile && me.role && me.role !== 'admin') location.replace('/profile#profile')
  })
  // Keep the hash in sync without adding history entries or scrolling.
  $effect(() => {
    if (typeof location === 'undefined') return
    if (crossPageTarget(rawHash())) return // redirecting to the other page
    const current = tab
    if (location.hash !== `#${current}`) history.replaceState(null, '', `#${current}`)
  })
  // API keys (full access, unlike the read-only MCP tokens).
  let keys = $state<APIKey[]>([])
  let keyName = $state('')
  let keyScopes = $state('read,write')
  let mintedKey = $state<{ name: string; secret: string } | null>(null)
  // Users and teams (admins only; the endpoints 403 otherwise).
  let users = $state<User[]>([])
  let newUsername = $state('')
  let newPassword = $state('')
  let newRole = $state('viewer')
  let teams = $state<Team[]>([])
  let teamName = $state('')
  let members = $state<Record<string, Member[]>>({})
  let memberUser = $state<Record<string, string>>({})
  let memberRole = $state<Record<string, string>>({})
  // Self / last-admin guards for the users list: your own role cannot be
  // changed and the last enabled admin cannot be demoted, disabled or
  // deleted. The server enforces the same rules; the UI just avoids
  // offering actions that are guaranteed to fail.
  const isSelfUser = (u: User) => (!!me.user_id && u.id === me.user_id) || (!me.user_id && !!me.username && u.username === me.username)
  const enabledAdminCount = $derived(users.filter((u) => u.role === 'admin' && !u.disabled).length)
  const isLastAdmin = (u: User) => u.role === 'admin' && !u.disabled && enabledAdminCount <= 1
  function roleLockReason(u: User): string {
    if (isSelfUser(u)) return 'You cannot change your own role — ask another admin'
    if (isLastAdmin(u)) return 'Last admin — promote another user first'
    return ''
  }
  const roleConsequence = (from: string, to: string) =>
    to === 'admin'
      ? 'Admins manage everything, including users, teams, API keys and settings.'
      : from === 'admin'
        ? 'They lose admin rights immediately and keep only the access their new role allows.'
        : to === 'member'
          ? 'Members can manage sites.'
          : 'Viewers can only read; they can no longer create or change sites.'
  // Two-factor for the signed-in account.
  let totpOn = $state(false)
  let totpSecret = $state('')
  let totpQR = $state('')
  let totpCode = $state('')
  let backupCodes = $state<string[]>([])
  let totpPassword = $state('')
  // Passkeys + active sessions for the signed-in account.
  let passkeys = $state<PasskeyCredential[]>([])
  let passkeyName = $state('')
  let mySessions = $state<SessionInfo[]>([])
  // Data import: dry-run preview and background job progress.
  let sites = $state<Site[]>([])
  let importSite = $state('')
  let importFormat = $state<ImportFormat>('umami')
  let importFile = $state<File | null>(null)
  let importPreview = $state<ImportPreview | null>(null)
  let importJob = $state<ImportJob | null>(null)
  let importJobs = $state<ImportJob[]>([])
  let importBusy = $state(false)
  let importTimer: ReturnType<typeof setInterval> | null = null
  // Optional GeoIP location (admins only; the endpoints 403 otherwise).
  let geoip = $state<GeoIPStatus | null>(null)
  let geoKey = $state('')
  let geoBusy = $state(false)
  // Modal visibility for the add/create dialogs.
  let showMintToken = $state(false)
  let showMintKey = $state(false)
  // Minting shows the secret exactly once: a double-submit would mint a
  // second credential and overwrite the first secret unrecoverably.
  let mintingToken = $state(false)
  let mintingKey = $state(false)
  let showAddUser = $state(false)
  let showCreateTeam = $state(false)
  let showTotpSetup = $state(false)
  let memberModalTid = $state<string | null>(null)
  // Debounced general-settings saves share one subtle indicator; GeoIP has its own.
  let saveState = $state<'idle' | 'saving' | 'saved'>('idle')
  let savedAt = $state<Date | null>(null)
  let geoSaveState = $state<'idle' | 'saving' | 'saved'>('idle')
  let geoSavedAt = $state<Date | null>(null)

  async function load() {
    try {
      const meRes = await api.me().catch(() => null)
      me = meRes ?? {}
      myFirstWeekday = me.first_weekday_user == null ? '' : String(clampFirstWeekday(me.first_weekday_user))
      if (isProfile) {
        // My profile loads only per-user endpoints (own tokens, 2FA,
        // passkeys, sessions) — never the admin-only system settings.
        const [tp, tk, pk, ss] = await Promise.all([api.totpStatus().catch(() => null), api.tokens().catch(() => null), api.webauthnCredentials().catch(() => null), api.mySessions().catch(() => null)])
        if (tk) {
          tokens = tk.tokens
          envToken = tk.env_token_set
        }
        if (tp) totpOn = tp.enabled
        if (pk) passkeys = pk.credentials
        if (ss) mySessions = ss.sessions
        profileLoaded = true
        return
      }
      // Non-admins are bounced to /profile by the effect above; don't call
      // the admin-only endpoints for them at all.
      if (me.role && me.role !== 'admin') return
      const [st, g, tk, sl, il] = await Promise.all([api.status(), api.settings(), api.tokens(true), api.sites().catch(() => null), api.imports().catch(() => null)])
      status = st
      settings = g
      tokens = tk.tokens
      envToken = tk.env_token_set
      sites = sl?.sites ?? []
      importJobs = il?.jobs ?? []
      if (!importSite && sites.length) importSite = sites[0].id
      const [tp, ks, pk, ss] = await Promise.all([api.totpStatus().catch(() => null), api.keys().catch(() => null), api.webauthnCredentials().catch(() => null), api.mySessions().catch(() => null)])
      if (tp) totpOn = tp.enabled
      if (ks) keys = ks.keys
      if (pk) passkeys = pk.credentials
      if (ss) mySessions = ss.sessions
      if (isAdmin) {
        const [us, ts, gi] = await Promise.all([api.users().catch(() => null), api.teams().catch(() => null), api.geoip().catch(() => null)])
        if (us) users = us.users
        if (ts) teams = ts.teams
        if (gi) geoip = gi
        for (const t of teams) void loadMembers(t.id)
      }
    } catch (e: any) {
      error = e.message
    }
  }
  async function loadMembers(tid: string) {
    // Initialise per-team form state: Input's value is $bindable('') and
    // Svelte throws props_invalid_value on bind:value={undefined}.
    memberUser[tid] ??= ''
    memberRole[tid] ??= 'member'
    try {
      members[tid] = (await api.members(tid)).members
    } catch (e: any) {
      error = e.message
    }
  }
  $effect(() => {
    load()
  })

  const debounce = createKeyedDebouncer()
  function save(patch: Parameters<typeof api.updateSettings>[0], key = 'x', delay = 0) {
    saveState = 'saving'
    debounce(key, delay, () => {
      error = ''
      api
        .updateSettings(patch)
        .then((g) => {
          settings = g
          setBaseAccent(g.accent)
          ontitle(g.title)
          saveState = 'saved'
          savedAt = new Date()
        })
        .catch((e: any) => {
          error = e.message
          saveState = 'idle'
        })
    })
  }
  function pickAccent(hex: string) {
    if (!isHex(hex)) return
    setBaseAccent(hex) // instant preview
    save({ accent: hex })
  }
  async function saveMyFirstWeekday(value: string) {
    myFirstWeekday = value
    try {
      const next = await api.updateMe({ first_weekday: value === '' ? null : Number(value) })
      me = next
      myFirstWeekday = next.first_weekday_user == null ? '' : String(clampFirstWeekday(next.first_weekday_user))
      error = ''
      pushToast(value === '' ? `First day of the week now follows the system default (${weekdayLabel(next.first_weekday_system)}).` : `First day of the week set to ${weekdayLabel(next.first_weekday)}.`)
    } catch (e: any) {
      myFirstWeekday = me.first_weekday_user == null ? '' : String(clampFirstWeekday(me.first_weekday_user))
      error = e.message
    }
  }
  async function mint() {
    if (mintingToken) return
    mintingToken = true
    try {
      const r = await api.createToken(tokenName.trim() || 'API token')
      minted = { name: r.token.name, secret: r.secret }
      tokenName = ''
      tokens = [r.token, ...tokens]
      showMintToken = false
      error = ''
    } catch (e: any) {
      error = e.message
    } finally {
      mintingToken = false
    }
  }
  async function geoSave(patch: Parameters<typeof api.updateGeoip>[0]) {
    geoSaveState = 'saving'
    try {
      geoip = await api.updateGeoip(patch)
      geoSaveState = 'saved'
      geoSavedAt = new Date()
      error = ''
    } catch (e: any) {
      error = e.message
      geoSaveState = 'idle'
    }
  }
  async function geoRefresh() {
    geoBusy = true
    try {
      geoip = await api.refreshGeoip()
      error = ''
    } catch (e: any) {
      error = e.message
    } finally {
      geoBusy = false
    }
  }
  async function geoUpload(e: Event) {
    const input = e.currentTarget as HTMLInputElement
    const f = input.files?.[0]
    if (!f) return
    geoBusy = true
    try {
      geoip = await api.uploadGeoip(f)
      error = ''
    } catch (err: any) {
      error = err.message
    } finally {
      geoBusy = false
      input.value = ''
    }
  }
  async function geoSaveKey() {
    await geoSave({ maxmind_key: geoKey.trim() })
    geoKey = ''
  }
  async function geoClearData() {
    const ok = await confirmAction({
      title: 'Delete GeoIP database?',
      message: 'Location falls back to time zones until a new one is added.',
      confirmLabel: 'Delete',
    })
    if (!ok) return
    api
      .deleteGeoipData()
      .then((g) => {
        geoip = g
        error = ''
      })
      .catch((e: any) => (error = e.message))
  }
  function trackImport(id: string) {
    if (importTimer) clearInterval(importTimer)
    importTimer = setInterval(() => {
      api
        .importJob(id)
        .then((j) => {
          importJob = j
          importJobs = [j, ...importJobs.filter((x) => x.id !== j.id)].slice(0, 10)
          if (j.status === 'complete' || j.status === 'failed') {
            if (importTimer) clearInterval(importTimer)
            importTimer = null
            if (j.status === 'failed') error = j.error || 'Import failed'
          }
        })
        .catch((e: any) => {
          error = e.message
          if (importTimer) clearInterval(importTimer)
          importTimer = null
        })
    }, 800)
  }
  $effect(() => () => {
    if (importTimer) clearInterval(importTimer)
  })
  async function previewImport() {
    if (!importFile || !importSite) {
      error = 'Choose a site and an export file first.'
      return
    }
    importBusy = true
    error = ''
    try {
      importPreview = await api.previewImport(importFile, importSite, importFormat)
      importJob = null
    } catch (e: any) {
      error = e.message
      importPreview = null
    } finally {
      importBusy = false
    }
  }
  async function startImport() {
    if (!importFile || !importSite) {
      error = 'Choose a site and an export file first.'
      return
    }
    importBusy = true
    error = ''
    try {
      const job = await api.startImport(importFile, importSite, importFormat)
      importJob = job
      importJobs = [job, ...importJobs.filter((x) => x.id !== job.id)].slice(0, 10)
      trackImport(job.id)
    } catch (e: any) {
      error = e.message
    } finally {
      importBusy = false
    }
  }
  function importFileName(job: ImportJob) {
    const site = sites.find((s) => s.id === job.site_id)
    return `${job.filename || job.format} → ${site?.domain ?? job.site_id}`
  }
  async function revoke(t: Token) {
    const ok = await confirmAction({
      title: `Revoke MCP token "${t.name}"?`,
      message: 'Anything using it stops working immediately.',
      confirmLabel: 'Revoke',
    })
    if (!ok) return
    api
      .deleteToken(t.id)
      .then(() => (tokens = tokens.filter((x) => x.id !== t.id)))
      .catch((e: any) => (error = e.message))
  }
  async function mintKey() {
    if (mintingKey) return
    mintingKey = true
    try {
      const r = await api.createKey(keyName.trim() || 'API key', keyScopes)
      mintedKey = { name: r.key.name, secret: r.secret }
      keyName = ''
      keys = [r.key, ...keys]
      showMintKey = false
      error = ''
    } catch (e: any) {
      error = e.message
    } finally {
      mintingKey = false
    }
  }
  async function rotateKey(k: APIKey) {
    const ok = await confirmAction({
      title: `Rotate API key "${k.name}"?`,
      message: 'The old secret stops working immediately and the new one is shown once.',
      confirmLabel: 'Rotate',
    })
    if (!ok) return
    try {
      const r = await api.rotateKey(k.id)
      mintedKey = { name: r.key.name, secret: r.secret }
      keys = keys.map((x) => (x.id === k.id ? r.key : x))
      error = ''
    } catch (e: any) {
      error = e.message
    }
  }
  async function revokeKey(k: APIKey) {
    const ok = await confirmAction({
      title: `Revoke API key "${k.name}"?`,
      message: 'Anything using it stops working immediately.',
      confirmLabel: 'Revoke',
    })
    if (!ok) return
    api
      .deleteKey(k.id)
      .then(() => (keys = keys.filter((x) => x.id !== k.id)))
      .catch((e: any) => (error = e.message))
  }
  async function createUser() {
    try {
      const u = await api.createUser({ username: newUsername.trim(), password: newPassword, role: newRole })
      users = [...users, u]
      newUsername = ''
      newPassword = ''
      showAddUser = false
      error = ''
    } catch (e: any) {
      error = e.message
    }
  }
  async function setUserRole(u: User, role: string, el: HTMLSelectElement) {
    if (role === u.role || roleLockReason(u)) return
    el.value = u.role // hold the old value until the change is confirmed
    const ok = await confirmAction({
      title: `Change "${u.username}" to ${role}?`,
      message: roleConsequence(u.role, role),
      confirmLabel: 'Change role',
      danger: role === 'admin' || u.role === 'admin',
    })
    if (!ok) return
    try {
      const next = await api.updateUser(u.id, { role })
      users = users.map((x) => (x.id === u.id ? next : x))
      pushToast(`${u.username} is now ${role}.`)
      error = ''
    } catch (e: any) {
      error = e.message
    }
  }
  async function setUserDisabled(u: User) {
    const disable = !u.disabled
    if (disable) {
      const ok = await confirmAction({
        title: `Disable "${u.username}"?`,
        message: 'They cannot sign in, and their live sessions end immediately. Their sites and settings stay untouched.',
        confirmLabel: 'Disable user',
      })
      if (!ok) return
    }
    try {
      const next = await api.updateUser(u.id, { disabled: disable })
      users = users.map((x) => (x.id === u.id ? next : x))
      pushToast(disable ? `${u.username} disabled.` : `${u.username} enabled.`)
      error = ''
    } catch (e: any) {
      error = e.message
    }
  }
  async function removeUser(u: User) {
    const ok = await confirmAction({
      title: `Delete "${u.username}"?`,
      message: 'This cannot be undone. Their sessions, passkeys and team memberships are deleted too.',
      confirmLabel: 'Delete user',
    })
    if (!ok) return
    api
      .deleteUser(u.id)
      .then(() => (users = users.filter((x) => x.id !== u.id)))
      .catch((e: any) => (error = e.message))
  }
  async function createTeam() {
    if (!teamName.trim()) return
    try {
      const t = await api.createTeam(teamName.trim())
      teams = [...teams, t]
      memberUser[t.id] ??= ''
      memberRole[t.id] ??= 'member'
      teamName = ''
      showCreateTeam = false
      error = ''
    } catch (e: any) {
      error = e.message
    }
  }
  async function removeTeam(t: Team) {
    const ok = await confirmAction({
      title: `Delete team "${t.name}"?`,
      message: 'Its sites become visible to everyone signed in.',
      confirmLabel: 'Delete',
    })
    if (!ok) return
    api
      .deleteTeam(t.id)
      .then(() => (teams = teams.filter((x) => x.id !== t.id)))
      .catch((e: any) => (error = e.message))
  }
  async function addMember(tid: string) {
    const uid = (memberUser[tid] ?? '').trim()
    if (!uid) return
    try {
      members[tid] = (await api.addMember(tid, uid, memberRole[tid] ?? 'member')).members
      memberUser[tid] = ''
      memberModalTid = null
      error = ''
    } catch (e: any) {
      error = e.message
    }
  }
  async function setMemberRole(t: Team, m: Member, role: string, el: HTMLSelectElement) {
    if (role === m.role) return
    el.value = m.role // hold the old value until the change is confirmed
    const demotingOwner = m.role === 'owner' && role !== 'owner'
    const ok = await confirmAction({
      title: `Change "${m.username}" to ${role} in "${t.name}"?`,
      message: demotingOwner
        ? 'Owners manage this team’s members and settings. They keep member access but lose owner rights.'
        : role === 'owner'
          ? 'Owners manage this team’s members and settings.'
          : role === 'viewer'
            ? 'Viewers can only read this team’s pinned sites.'
            : 'Members can manage this team’s pinned sites.',
      confirmLabel: 'Change role',
      danger: demotingOwner || role === 'owner',
    })
    if (!ok) return
    try {
      members[t.id] = (await api.addMember(t.id, m.user_id, role)).members
      pushToast(`${m.username} is now ${role} in ${t.name}.`)
      error = ''
    } catch (e: any) {
      error = e.message
    }
  }
  async function removeMember(tid: string, m: Member) {
    const ok = await confirmAction({
      title: `Remove "${m.username}"?`,
      message: 'They lose access to this team’s pinned sites.',
      confirmLabel: 'Remove',
    })
    if (!ok) return
    api
      .removeMember(tid, m.user_id)
      .then(() => loadMembers(tid))
      .catch((e: any) => (error = e.message))
  }
  async function setupTotp() {
    try {
      const r = await api.totpSetup()
      totpSecret = r.secret
      totpQR = r.qr
      totpCode = ''
      backupCodes = []
      error = ''
      showTotpSetup = true
    } catch (e: any) {
      error = e.message
    }
  }
  function closeTotpSetup() {
    showTotpSetup = false
    totpSecret = ''
    totpQR = ''
    totpCode = ''
  }
  async function confirmTotp() {
    try {
      const r = await api.totpConfirm(totpCode.trim())
      totpOn = r.enabled
      backupCodes = r.backup_codes
      closeTotpSetup()
      error = ''
    } catch (e: any) {
      error = e.message
    }
  }
  async function registerPasskey() {
    try {
      error = ''
      const { session_id, options } = await api.webauthnRegisterBegin()
      const cred = (await navigator.credentials.create({ publicKey: creationOptions(options) })) as PublicKeyCredential
      if (!cred) throw new Error('No passkey was created.')
      await api.webauthnRegisterFinish(session_id, passkeyName.trim() || 'Passkey', credentialJSON(cred))
      passkeyName = ''
      passkeys = (await api.webauthnCredentials()).credentials
    } catch (e: any) {
      error = webauthnErrorMessage(e)
    }
  }
  async function deletePasskey(pk: PasskeyCredential) {
    const ok = await confirmAction({
      title: `Delete passkey "${pk.name || 'Passkey'}"?`,
      message: 'You will no longer be able to sign in with it. This cannot be undone.',
      confirmLabel: 'Delete passkey',
    })
    if (!ok) return
    try {
      await api.deleteWebauthnCredential(pk.id)
      passkeys = passkeys.filter((p) => p.id !== pk.id)
    } catch (e: any) {
      error = e.message
    }
  }
  async function revokeSession(ss: SessionInfo) {
    const label = sessionLabel(ss)
    const where = [label === 'Unknown device' ? '' : label, ss.ip].filter(Boolean).join(' · ') || kindLabel(ss.kind)
    const ok = await confirmAction({
      title: 'Sign out this session?',
      message: `${where} will be signed out immediately.`,
      confirmLabel: 'Sign out',
    })
    if (!ok) return
    try {
      await api.revokeSession(ss.id)
      mySessions = mySessions.filter((x) => x.id !== ss.id)
    } catch (e: any) {
      error = e.message
    }
  }
  async function revokeOtherSessions() {
    const ok = await confirmAction({
      title: 'Sign out all other devices?',
      message: 'Every other session ends now. You stay signed in on this device.',
      confirmLabel: 'Sign out others',
    })
    if (!ok) return
    try {
      await api.revokeAllSessions()
      mySessions = mySessions.filter((x) => x.current)
    } catch (e: any) {
      error = e.message
    }
  }
  async function disableTotp() {
    try {
      await api.totpDisable(totpPassword)
      totpOn = false
      totpPassword = ''
      error = ''
    } catch (e: any) {
      error = e.message
    }
  }
  const mcpURL = `${location.origin}/mcp`
  const mcpConfig = $derived(JSON.stringify({ mcpServers: { umago: { url: mcpURL, headers: { Authorization: `Bearer ${minted?.secret ?? 'umago_tok_…'}` } } } }, null, 2))
  const fmtBytes = (b: number) => (b >= 1 << 30 ? (b / (1 << 30)).toFixed(1) + ' GB' : b >= 1 << 20 ? (b / (1 << 20)).toFixed(1) + ' MB' : Math.round(b / 1024) + ' KB')
  const fmtUptime = (s: number) => (s >= 86400 ? `${Math.floor(s / 86400)}d ${Math.floor((s % 86400) / 3600)}h` : s >= 3600 ? `${Math.floor(s / 3600)}h ${Math.floor((s % 3600) / 60)}m` : `${Math.floor(s / 60)}m`)
  const cap = (s: string) => (s ? s[0].toUpperCase() + s.slice(1) : s)
  const kindLabel = (k: string) => (k === 'oidc' ? 'OIDC' : cap(k))
  // "Chrome on macOS" from the parsed agent; "Unknown device" when the
  // session was stored without one.
  const sessionLabel = (ss: SessionInfo) => [ss.browser, ss.os ? (ss.browser ? `on ${ss.os}` : ss.os) : ''].filter(Boolean).join(' ') || 'Unknown device'
  // Effective GeoIP state in one line: configured mode is not enough, a
  // database must actually be loaded for lookups to run.
  const geoStatus = $derived(
    !geoip
      ? ''
      : geoip.mode === 'off'
        ? 'Inactive. Using proxy headers and time zones.'
        : geoip.file_path
          ? `Active: ${geoip.mode} resolution via file.`
          : geoip.has_data
            ? `Active: ${geoip.mode} resolution via ${geoip.edition || 'stored database'}.`
            : 'On but no database stored. Using time zones until one is added.',
  )
</script>

{#if (isProfile && profileLoaded) || (!isProfile && status && settings)}
  <h1 class="sr-only">{isProfile ? 'My profile' : 'Settings'}</h1>
  {#if status}
  <div class="metrics">
    <MetricStat label="Websites" value={String(status.sites)} />
    <MetricStat label="Raw events" value={fmtNum(status.raw_events)} />
    <MetricStat label="Rollup rows" value={fmtNum(status.daily_rows)} />
    <MetricStat label="Database" value={fmtBytes(status.db_bytes)} />
    {#if geoip}<MetricStat label="Location" value={geoip.mode === 'off' ? 'Off' : `${cap(geoip.mode)}${geoip.file_path || geoip.has_data ? '' : ' · no DB'}`} />{/if}
    <MetricStat label="Uptime" value={fmtUptime(status.uptime_seconds)} />
  </div>
  {/if}

  <Tabs.Root bind:value={tab} class="settings-tabs">
    <Tabs.List class="settings-tabs-list">
      {#if isProfile}
        <Tabs.Trigger value="profile">Profile</Tabs.Trigger>
        <Tabs.Trigger value="tokens">MCP tokens</Tabs.Trigger>
      {:else}
        <Tabs.Trigger value="general">General</Tabs.Trigger>
        <Tabs.Trigger value="api-access">API access</Tabs.Trigger>
        {#if isAdmin}<Tabs.Trigger value="users">Users</Tabs.Trigger>{/if}
        {#if isAdmin}<Tabs.Trigger value="teams">Teams</Tabs.Trigger>{/if}
        {#if isAdmin}<Tabs.Trigger value="location">Location</Tabs.Trigger>{/if}
      {/if}
    </Tabs.List>

    {#if !isProfile && status && settings}
    <Tabs.Content value="general">
      <div class="tab-stack">
<section class="card">
    <h2 class="card-title">Appearance{#if saveState !== 'idle'}<span class="save-state">{saveState === 'saving' ? 'Saving…' : `Saved ${savedAt?.toLocaleTimeString() ?? ''}`}</span>{/if}</h2>
    <div class="setting">
      <div class="text">
        <div class="label">Accent colour</div>
        <div class="hint">Used for the wordmark, links, charts and the map</div>
      </div>
      <Swatches value={settings.accent} onpick={pickAccent} />
    </div>
    <div class="setting">
      <div class="text">
        <div class="label">Title</div>
        <div class="hint">Shown as the wordmark in the header and the browser tab</div>
      </div>
      <div class="ctl"><Input value={settings.title} placeholder="Umago" aria-label="Title" oninput={(e) => save({ title: e.currentTarget.value }, 'title', 400)} /></div>
    </div>
    <div class="setting">
      <div class="text">
        <div class="label">First day of the week</div>
        <div class="hint">Default weekday order in the Activity heatmap. Users can override it in My profile; shared dashboards use this.</div>
      </div>
      <!-- Option values must stay strings like the select value below: Svelte matches them with Object.is, so numeric option values would leave the select blank. -->
      <select aria-label="First day of the week" value={String(clampFirstWeekday(settings.first_weekday))} onchange={(e) => save({ first_weekday: Number(e.currentTarget.value) })}>
        {#each WEEKDAYS as d (d.value)}<option value={String(d.value)}>{d.label}</option>{/each}
      </select>
    </div>
  </section>

<section class="card">
    <h2 class="card-title">Retention{#if saveState !== 'idle'}<span class="save-state">{saveState === 'saving' ? 'Saving…' : `Saved ${savedAt?.toLocaleTimeString() ?? ''}`}</span>{/if}</h2>
    <div class="setting">
      <div class="text">
        <div class="label">Keep raw events for</div>
        <div class="hint">{settings.retention_from_env ? 'Set by UMAGO_RETENTION_DAYS in the environment.' : 'Raw rows feed the live view, filtered views and the rebuild of recent rollups.'}</div>
      </div>
      <Segment options={[2, 7, 14, 30, 90].map((d) => ({ value: d, label: `${d}d` }))} value={settings.retention_days} gap={14} disabled={settings.retention_from_env} label="Retention" onchange={(d) => save({ retention_days: d })} />
    </div>
    <div class="setting">
      <div class="text">
        <div class="label">Keep rollups for</div>
        <div class="hint">Hourly, daily and visit rollups power the dashboard; older days are pruned.</div>
      </div>
      <Segment options={[90, 180, 365, 730].map((d) => ({ value: d, label: `${d}d` }))} value={settings.rollup_retention_days} gap={14} label="Rollup retention" onchange={(d) => save({ rollup_retention_days: d })} />
    </div>
  </section>

<section class="card">
    <h2 class="card-title">Data</h2>
    <div class="setting">
      <div class="text">
        <div class="label">Export</div>
        <div class="hint">Every site and daily rollup as one JSON file</div>
      </div>
      <a class="btn" href="/api/v1/export" download>Download</a>
    </div>
    <div class="setting">
      <div class="text">
        <div class="label">Ingest</div>
        <div class="hint">{fmtNum(status.written)} events written since start{#if status.dropped > 0} · <span class="bad">{status.dropped} dropped when the queue was full</span>{/if}</div>
      </div>
    </div>
    <div class="import-block">
      <div class="label">Import</div>
      <div class="hint">JSON, CSV, JSON Lines and ZIP exports from Umami, Plausible, SimpleAnalytics and GoatCounter. Up to 100 MB and 100,000 rows per file; rows outside the site's domain are skipped. Re-importing a file never duplicates events.</div>
      <div class="import-form">
        <select aria-label="Import into site" value={importSite} onchange={(e) => (importSite = e.currentTarget.value)}>
          {#each sites as s (s.id)}<option value={s.id}>{s.domain}</option>{/each}
        </select>
        <select aria-label="Source format" value={importFormat} onchange={(e) => (importFormat = e.currentTarget.value as ImportFormat)}>
          {#each IMPORT_FORMATS as f (f.id)}<option value={f.id}>{f.label}</option>{/each}
        </select>
        <input type="file" aria-label="Export file" accept=".json,.csv,.tsv,.ndjson,.jsonl,.zip" onchange={(e) => (importFile = e.currentTarget.files?.[0] ?? null)} />
        <Button variant="secondary" size="sm" disabled={importBusy || !importFile || !importSite} onclick={previewImport}>Preview</Button>
        <Button size="sm" disabled={importBusy || !importFile || !importSite} onclick={startImport}>Import</Button>
      </div>
      {#if importPreview}
        <div class="import-result">
          <div class="hint">{importPreview.rows} rows · {importPreview.events} events · {importPreview.skipped} skipped{#if importPreview.from} · {importPreview.from} → {importPreview.to}{/if}{#if importPreview.truncated} · capped at 100,000 rows{/if}</div>
          {#if importPreview.duplicate}<div class="hint">This exact file was already imported into this site; starting again reuses the existing job.</div>{/if}
          {#if importPreview.sample.length}
            <div class="sample">
              {#each importPreview.sample as s, i (i)}
                <div class="sample-row"><span class="mono">{s.at.slice(0, 10)}</span><span>{s.kind}{s.name ? ` · ${s.name}` : ''}</span><span class="mono">{s.path}</span><span>{s.country || '—'}</span></div>
              {/each}
            </div>
          {/if}
        </div>
      {/if}
      {#if importJob}
        <div class="import-job">
          <div class="hint">{importJob.status}: {importJob.rows_processed}/{importJob.rows_total || '…'} rows · {importJob.events_inserted} inserted · {importJob.events_duplicate} duplicates · {importJob.rows_skipped} skipped</div>
          <div class="progress"><div class="progress-bar" style={`width:${importJob.rows_total ? Math.min(100, Math.round((importJob.rows_processed / importJob.rows_total) * 100)) : 100}%`}></div></div>
        </div>
      {/if}
      {#if importJobs.length}
        <div class="import-history">
          {#each importJobs as j (j.id)}
            <div class="row">
              <div class="text">
                <div class="name">{importFileName(j)}</div>
                <div class="hint">{j.status}{j.error ? ` · ${j.error}` : ''} · {j.events_inserted} inserted / {j.events_duplicate} duplicates</div>
              </div>
            </div>
          {/each}
        </div>
      {/if}
    </div>
  </section>
      </div>
    </Tabs.Content>
    {/if}

    {#if isProfile}
    <Tabs.Content value="profile">
<section class="card">
    <h2 class="card-title">My profile</h2>
    <div class="setting">
      <div class="text">
        <div class="label">Signed in as</div>
        <div class="hint">{me.username || '-'}{me.role ? ` · ${me.role}` : ''} — these security settings apply to this account only</div>
      </div>
    </div>
    <div class="setting">
      <div class="text">
        <div class="label">First day of the week</div>
        <div class="hint">{me.user_id ? `Orders weekdays in your Activity heatmap. “Follow the system default” uses ${weekdayLabel(me.first_weekday_system)} for everyone.` : 'Orders weekdays in your Activity heatmap. Sign in as a user to override the system default.'}</div>
      </div>
      <select aria-label="First day of the week" value={myFirstWeekday} disabled={!me.user_id} onchange={(e) => saveMyFirstWeekday(e.currentTarget.value)}>
        <option value="">Follow the system default ({weekdayLabel(me.first_weekday_system)})</option>
        {#each WEEKDAYS as d (d.value)}<option value={String(d.value)}>{d.label}</option>{/each}
      </select>
    </div>
    <div class="setting">
      <div class="text">
        <div class="label">Two-factor authentication</div>
        <div class="hint">{totpOn ? 'Your account asks for an authenticator code at sign-in.' : 'Add an authenticator app code to your sign-in.'}</div>
      </div>
      {#if totpOn}
        <div class="ctl narrow"><Input bind:value={totpPassword} placeholder="Password to disable" aria-label="Password to disable 2FA" type="password" /></div>
        <Button variant="secondary" size="sm" disabled={!totpPassword} onclick={disableTotp}>Disable</Button>
      {:else}
        <Button variant="secondary" size="sm" onclick={setupTotp}>Set up</Button>
      {/if}
    </div>
    {#if backupCodes.length > 0}
      <div class="tokens">
        <div class="label">Backup codes</div>
        <div class="hint">Each works once. Store them somewhere safe; they are never shown again. <button type="button" class="plain" onclick={() => copyFeedback.copy(backupCodes.join('\n'), 'backup-codes')}>{copyFeedback.copied === 'backup-codes' ? 'Copied' : 'Copy'}</button></div>
        <pre class="config">{backupCodes.join('\n')}</pre>
      </div>
    {/if}
    {#if supportsWebAuthn()}
    <div class="setting">
      <div class="text">
        <div class="label">Passkeys</div>
        <div class="hint">Phishing-resistant sign-in with Touch ID, Face ID, a security key or a browser extension such as Bitwarden. A passkey sign-in does not need the TOTP code. Extension authenticators need an HTTPS origin (http://localhost also works).</div>
      </div>
      <div class="ctl narrow"><Input bind:value={passkeyName} placeholder="Passkey name (optional)" aria-label="Passkey name" /></div>
      <Button variant="secondary" size="sm" onclick={registerPasskey}>Add passkey</Button>
    </div>
    {#each passkeys as pk (pk.id)}
      <div class="row">
        <div class="text">
          <div class="name">{pk.name || 'Passkey'}</div>
          <div class="hint">added <span title={pk.created_at}>{fmtAgo(pk.created_at)}</span>{#if pk.last_used_at} · last used {fmtAgo(pk.last_used_at)}{/if}</div>
        </div>
        <button type="button" class="plain remove" title="Delete passkey" aria-label="Delete passkey" onclick={() => deletePasskey(pk)}>×</button>
      </div>
    {/each}
    {/if}
    <div class="setting sessions-head">
      <div class="text">
        <div class="label">Active sessions</div>
        <div class="hint">Devices signed in to your account. Revoking one signs it out everywhere.</div>
      </div>
      {#if mySessions.length > 1}<Button variant="secondary" size="sm" onclick={revokeOtherSessions}>Sign out others</Button>{/if}
    </div>
    {#if mySessions.length > 0}
    <div class="sessions-list">
    {#each mySessions as ss (ss.id)}
      <div class="row session">
        {#if ss.device}
          <BrandIcon kind="device" name={ss.device} size={30} />
        {:else}
          <span class="glyph-unknown" style="width: 30px; height: 30px" aria-hidden="true"></span>
        {/if}
        <div class="text">
          <div class="name session-name" title={ss.user_agent || undefined}>
            {#if ss.browser}<span class="brand-bit"><BrandIcon kind="browser" name={ss.browser} size={15} />{ss.browser}</span>{/if}
            {#if ss.browser && ss.os}<span class="on">on</span>{/if}
            {#if ss.os}<span class="brand-bit"><BrandIcon kind="os" name={ss.os} size={15} />{ss.os}</span>{/if}
            {#if !ss.browser && !ss.os}Unknown device{/if}
            <span class="pill">{kindLabel(ss.kind)}</span>
            {#if ss.current}<span class="pill current">This device</span>{/if}
          </div>
          <div class="hint mono">{#if ss.ip}{ss.ip} · {/if}<span title={ss.created_at}>Signed in {fmtExact(ss.created_at)} ({fmtAgo(ss.created_at)})</span>{#if ss.expires_at}<span class="session-expires" title={ss.expires_at}>Expires {fmtExact(ss.expires_at)} ({fmtUntil(ss.expires_at)})</span>{/if}</div>
        </div>
        {#if !ss.current}<Button variant="secondary" size="sm" aria-label={`Sign out ${sessionLabel(ss)} session${ss.ip ? ` (${ss.ip})` : ''}`} onclick={() => revokeSession(ss)}>Sign out</Button>{/if}
      </div>
    {/each}
    </div>
    {/if}
    {#if mySessions.length === 0}<div class="empty">No active sessions found for this account.</div>{/if}
  </section>
    </Tabs.Content>
    {/if}

    {#if isProfile}
    <Tabs.Content value="tokens">
<section class="card">
    <h2 class="card-title">MCP tokens</h2>
    <div class="hint intro">Read-only tokens for AI agents at the MCP endpoint (<code>{mcpURL}</code>). They belong to <strong>your</strong> account{me.username ? ` (${me.username})` : ''} — other users never see them here. The endpoint itself is switched on by an admin in <a href="/settings#api-access">System settings → API access</a>{envToken ? '; UMAGO_MCP_TOKEN from the environment works there too' : ''}. Tokens are also accepted on <code>GET /api/v1</code> requests, but never on anything that writes. Each token is shown once when created; only a hash is kept.</div>
    <div class="tokens" style="padding-top: 0">
      {#if minted}
        <div class="minted" transition:panel>
          <div class="code">
            <span class="snippet">{minted.secret}</span>
            <button type="button" class="copy" onclick={() => copyFeedback.copy(minted!.secret, 'minted-token')}>{copyFeedback.copied === 'minted-token' ? 'Copied' : 'Copy'}</button>
          </div>
          <div class="hint">This is the only time "{minted.name}" is shown. Add it to your agent:</div>
          <pre class="config">{mcpConfig}</pre>
          <div><button type="button" class="plain" onclick={() => copyFeedback.copy(mcpConfig, 'mcp-config')}>{copyFeedback.copied === 'mcp-config' ? 'Copied' : 'Copy config'}</button></div>
          <button type="button" class="plain" onclick={() => (minted = null)}>Done</button>
        </div>
      {/if}
      {#each tokens as t (t.id)}
        <div class="row" animate:reorder transition:panel>
          <div class="text">
            <div class="name">{t.name} <span class="pill">Read-only</span></div>
            <div class="hint mono">{t.prefix}… · <span title={t.created_at}>created {fmtExact(t.created_at)} ({fmtAgo(t.created_at)})</span>{#if t.last_used_at}<span title={t.last_used_at}>{' · '}last used {fmtExact(t.last_used_at)} ({fmtAgo(t.last_used_at)})</span>{:else}{' · '}never used{/if}</div>
          </div>
          <button type="button" class="plain remove" title="Revoke" aria-label="Revoke MCP token" onclick={() => revoke(t)}>×</button>
        </div>
      {/each}
      {#if tokens.length === 0 && !minted}<div class="empty">No MCP tokens yet. Create one to connect an AI agent — the secret is shown only once, so paste it into your agent's config right away.</div>{/if}
      {#if me.role === 'viewer'}
        <div class="hint">Viewers are read-only and cannot create MCP tokens. Ask a member or admin to create one for their own account, or ask an admin to upgrade your role.</div>
      {:else}
        <div class="list-actions">
          <Button variant="secondary" size="sm" onclick={() => (showMintToken = true)}>New MCP token</Button>
        </div>
      {/if}
    </div>
  </section>
    </Tabs.Content>
    {/if}

    {#if !isProfile && status && settings}
    <Tabs.Content value="api-access">
<section class="card">
    <h2 class="card-title">API access{#if saveState !== 'idle'}<span class="save-state">{saveState === 'saving' ? 'Saving…' : `Saved ${savedAt?.toLocaleTimeString() ?? ''}`}</span>{/if}</h2>
    <div class="hint intro">Two kinds of credential exist, and they are not interchangeable: an MCP token connects an AI agent but can never write — each user creates and manages their own in <a href="/profile#tokens">My profile → MCP tokens</a>, and the overview below lets admins revoke any of them. An API key drives scripts and CI through the REST API but cannot connect to the MCP endpoint; API keys are created here.</div>
    <div class="compare-wrap">
      <table class="compare">
        <caption class="sr-only">MCP tokens compared with API keys</caption>
        <thead>
          <tr><th scope="col"><span class="sr-only">Property</span></th><th scope="col">MCP token <span class="mono">umago_tok_…</span></th><th scope="col">API key <span class="mono">umago_key_…</span></th></tr>
        </thead>
        <tbody>
          <tr><th scope="row">For</th><td>AI agents, via the MCP endpoint</td><td>Scripts, CI and integrations, via the REST API</td></tr>
          <tr><th scope="row">Reads analytics</th><td>Yes — MCP tools and <code>GET /api/v1</code></td><td>Yes — <code>GET /api/v1</code></td></tr>
          <tr><th scope="row">Writes</th><td>Never</td><td>Yes, unless the key's scope is read-only</td></tr>
          <tr><th scope="row">Works at <code>/mcp</code></th><td>Yes</td><td>No — use an MCP token for AI agents</td></tr>
          <tr><th scope="row">Rotate secret</th><td>No — revoke it and create a new token</td><td>Yes — Rotate keeps its name and scopes</td></tr>
          <tr><th scope="row">Who can create</th><td>Any signed-in user (own tokens, in My profile)</td><td>Admins only</td></tr>
        </tbody>
      </table>
    </div>
    <div class="cred-block">
    <div class="setting">
      <div class="text">
        <div class="label">MCP endpoint</div>
        <div class="hint">Lets an AI agent read your analytics at <code>{mcpURL}</code>. MCP tokens (created in My profile) and the admin login work there{envToken ? ', as does UMAGO_MCP_TOKEN from the environment' : ''}.</div>
      </div>
      <Switch checked={settings.mcp_enabled} label="MCP endpoint" onchange={(v) => save({ mcp_enabled: v })} />
    </div>
    <div class="tokens">
      <div class="label">MCP tokens — all users</div>
      <div class="hint">Every user's MCP token, including legacy ones minted before tokens belonged to an account. Users manage their own in <a href="/profile#tokens">My profile</a>; admins revoke here. Only a hash is kept, so revoking is permanent — the owner must create a new token.</div>
      {#each tokens as t (t.id)}
        <div class="row" animate:reorder transition:panel>
          <div class="text">
            <div class="name">{t.name} <span class="pill">{t.username || (t.user_id ? 'Unknown user' : 'Legacy — no owner')}</span></div>
            <div class="hint mono">{t.prefix}… · <span title={t.created_at}>created {fmtExact(t.created_at)} ({fmtAgo(t.created_at)})</span>{#if t.last_used_at}<span title={t.last_used_at}>{' · '}last used {fmtExact(t.last_used_at)} ({fmtAgo(t.last_used_at)})</span>{:else}{' · '}never used{/if}</div>
          </div>
          <button type="button" class="plain remove" title="Revoke" aria-label={`Revoke MCP token ${t.name}`} onclick={() => revoke(t)}>×</button>
        </div>
      {/each}
      {#if tokens.length === 0}<div class="empty">No MCP tokens have been created yet. Users create their own in My profile → MCP tokens.</div>{/if}
    </div>
    </div>
    {#if isAdmin}
    <div class="cred-block tokens" id="api-keys">
      <div class="label">API keys for scripts and CI</div>
        <div class="hint">For the REST API (<code>/api/v1</code>), not the MCP endpoint. Full access unless you choose the read-only scope. Each secret is shown once; Rotate replaces it in place, keeping the name and scopes. Admins only.</div>
        {#if mintedKey}
          <div class="minted">
            <div class="code">
              <span class="snippet">{mintedKey.secret}</span>
              <button type="button" class="copy" onclick={() => copyFeedback.copy(mintedKey!.secret, 'minted-key')}>{copyFeedback.copied === 'minted-key' ? 'Copied' : 'Copy'}</button>
            </div>
            <div class="hint">This is the only time "{mintedKey.name}" is shown. Store it in your script or CI secret store now.</div>
            <button type="button" class="plain" onclick={() => (mintedKey = null)}>Done</button>
          </div>
        {/if}
        {#each keys as k (k.id)}
          <div class="row">
            <div class="text">
              <div class="name">{k.name} <span class="pill" title={`Scopes: ${k.scopes}`}>{k.scopes === 'read' ? 'Read-only' : k.scopes}</span></div>
              <div class="hint mono">{k.prefix}… · <span title={k.created_at}>created {fmtExact(k.created_at)} ({fmtAgo(k.created_at)})</span>{#if k.rotated_at}<span title={k.rotated_at}>{' · '}rotated {fmtExact(k.rotated_at)} ({fmtAgo(k.rotated_at)})</span>{/if}{#if k.last_used_at}<span title={k.last_used_at}>{' · '}last used {fmtExact(k.last_used_at)} ({fmtAgo(k.last_used_at)})</span>{:else}{' · '}never used{/if}</div>
            </div>
            <div class="row-actions">
              <button type="button" class="plain" title="Rotate" aria-label="Rotate API key" onclick={() => rotateKey(k)}>Rotate</button>
              <button type="button" class="plain remove" title="Revoke" aria-label="Revoke API key" onclick={() => revokeKey(k)}>×</button>
            </div>
          </div>
        {/each}
        {#if keys.length === 0 && !mintedKey}<div class="empty">No API keys yet. Create one for a script or CI job that needs the REST API — the secret is shown only once, so store it in your secret manager right away.</div>{/if}
        <div class="list-actions">
          <Button size="sm" onclick={() => (showMintKey = true)}>New API key</Button>
        </div>
    </div>
    {:else}
    <div class="cred-block" id="api-keys">
      <div class="label">API keys for scripts and CI</div>
      <div class="hint">API keys can only be created and revoked by admins. If a script needs your analytics, ask an admin for a key — or use your own MCP token in <a href="/profile#tokens">My profile</a> for read-only access from an AI agent.</div>
    </div>
    {/if}
  </section>
    </Tabs.Content>
    {/if}

    {#if isAdmin && !isProfile && status && settings}
      <Tabs.Content value="users">
<section class="card">
      <h2 class="card-title">Users</h2>
      <div class="hint">Admins manage everything, members manage sites, viewers only read. The env account is bootstrapped as an admin. You cannot change your own role, disable or delete your own account — and the last admin cannot be demoted, disabled or deleted.</div>
      {#each users as u (u.id)}
        {@const lock = roleLockReason(u)}
        <div class="row" class:dimmed={u.disabled}>
          <div class="text">
            <div class="name">{u.username}{#if isSelfUser(u)} <span class="pill" title="This is you">you</span>{/if}{#if u.totp_enabled} <span class="pill" title="Two-factor authentication is on">2FA</span>{/if}{#if u.disabled} <span class="pill">Disabled</span>{/if}</div>
            <div class="hint mono"><span title={u.created_at}>since {fmtExact(u.created_at)} ({fmtAgo(u.created_at)})</span>{#if u.email} · {u.email}{/if}{#if u.last_login_at}<span title={u.last_login_at}> · last login {fmtAgo(u.last_login_at)}</span>{/if}</div>
          </div>
          <div class="row-actions">
            <select value={u.role} disabled={!!lock} title={lock || 'Change role'} aria-label={`Role for ${u.username}`} onchange={(e) => setUserRole(u, e.currentTarget.value, e.currentTarget)}>
              <option value="admin">admin</option>
              <option value="member">member</option>
              <option value="viewer">viewer</option>
            </select>
            {#if !isSelfUser(u)}
              <button type="button" class="plain" disabled={!!lock && !u.disabled} title={u.disabled ? 'Enable this user' : lock || 'Disable this user'} aria-label={`${u.disabled ? 'Enable' : 'Disable'} user ${u.username}`} onclick={() => setUserDisabled(u)}>{u.disabled ? 'Enable' : 'Disable'}</button>
              {#if !isLastAdmin(u)}<button type="button" class="plain remove" title="Delete user" aria-label={`Delete user ${u.username}`} onclick={() => removeUser(u)}>×</button>{/if}
            {/if}
          </div>
        </div>
      {/each}
      <div class="list-actions">
        <Button size="sm" onclick={() => (showAddUser = true)}>Add user</Button>
      </div>
    </section>
      </Tabs.Content>

      <Tabs.Content value="teams">
<section class="card">
      <h2 class="card-title">Teams</h2>
      <div class="hint">Pin a site to a team in its settings and only that team's members see it. Unpinned sites stay visible to everyone signed in.</div>
      {#each teams as t (t.id)}
        <div class="team">
          <div class="row">
            <div class="text">
              <div class="name">{t.name}</div>
              <div class="hint mono"><span title={t.created_at}>created {fmtExact(t.created_at)} ({fmtAgo(t.created_at)})</span></div>
            </div>
            <button type="button" class="plain remove" title="Delete team" aria-label="Delete team" onclick={() => removeTeam(t)}>×</button>
          </div>
          {#each members[t.id] ?? [] as m (`${m.user_id}`)}
            {@const soleOwner = m.role === 'owner' && (members[t.id] ?? []).filter((x) => x.role === 'owner').length <= 1}
            <div class="row sub">
              <div class="hint">{m.username}</div>
              <div class="row-actions">
                <select value={m.role} disabled={soleOwner} title={soleOwner ? 'Last owner — promote another member first' : 'Change team role'} aria-label={`Team role for ${m.username}`} onchange={(e) => setMemberRole(t, m, e.currentTarget.value, e.currentTarget)}>
                  <option value="owner">owner</option>
                  <option value="manager">manager</option>
                  <option value="member">member</option>
                  <option value="viewer">viewer</option>
                </select>
                <button type="button" class="plain remove" title="Remove member" aria-label={`Remove ${m.username} from team`} onclick={() => removeMember(t.id, m)}>×</button>
              </div>
            </div>
          {/each}
          <div class="list-actions">
            <Button variant="secondary" size="sm" onclick={() => {
              memberUser[t.id] = ''
              memberRole[t.id] = 'member'
              memberModalTid = t.id
            }}>Add member</Button>
          </div>
        </div>
      {/each}
      <div class="list-actions">
        <Button size="sm" onclick={() => (showCreateTeam = true)}>Create team</Button>
      </div>
    </section>
      </Tabs.Content>

      <Tabs.Content value="location">
<section class="card">
      <h2 class="card-title">Location{#if geoSaveState !== 'idle'}<span class="save-state">{geoSaveState === 'saving' ? 'Saving…' : `Saved ${geoSavedAt?.toLocaleTimeString() ?? ''}`}</span>{/if}</h2>
      {#if geoip}
        <div class="setting">
          <div class="text">
            <div class="label">Status</div>
            <div class="hint">{geoStatus}{#if geoip.mode !== 'off' && (geoip.file_path || geoip.has_data) && status}&nbsp;{fmtBytes(status.geoip_bytes)} stored.{/if}</div>
          </div>
        </div>
        <div class="setting">
          <div class="text">
            <div class="label">Location detail</div>
            <div class="hint">{geoip.mode_from_env ? 'Set by UMAGO_GEOIP_MODE in the environment.' : 'Off uses proxy headers and time zones only. Country resolves the country from an IP database; City additionally resolves the city into the region.'}</div>
          </div>
          <Segment options={[{ value: 'off', label: 'Off' }, { value: 'country', label: 'Country' }, { value: 'city', label: 'City' }]} value={geoip.mode} gap={14} disabled={geoip.mode_from_env} label="Location detail" onchange={(v) => geoSave({ mode: v })} />
        </div>
        <div class="setting">
          <div class="text">
            <div class="label">Database source</div>
            <div class="hint">{geoip.source_from_env ? 'Set by UMAGO_GEOIP_SOURCE in the environment.' : 'DB-IP Lite downloads freely with no key. MaxMind GeoLite2 needs a free license key below.'}</div>
          </div>
          <div class="row-actions">
            <select bind:value={geoip.source} aria-label="GeoIP source" disabled={geoip.source_from_env} onchange={() => geoSave({ source: geoip!.source })}>
              <option value="dbip">DB-IP Lite</option>
              <option value="maxmind">MaxMind GeoLite2</option>
            </select>
          </div>
        </div>
        {#if geoip.source === 'maxmind' && !geoip.key_from_env}
          <div class="setting">
            <div class="text">
              <div class="label">MaxMind license key</div>
              <div class="hint">{geoip.has_maxmind_key ? 'A key is stored. Saving replaces it; the key itself is never shown.' : 'Free from your MaxMind account; required to download GeoLite2 files.'}</div>
            </div>
            <div class="row-actions">
              <div class="ctl narrow"><Input bind:value={geoKey} placeholder={geoip.has_maxmind_key ? '•••••• (stored)' : 'MaxMind license key'} aria-label="MaxMind license key" type="password" mono /></div>
              <Button size="sm" disabled={!geoKey.trim()} onclick={geoSaveKey}>Save</Button>
            </div>
          </div>
        {/if}
        <div class="setting">
          <div class="text">
            <div class="label">Database</div>
            {#if geoip.file_path}
              <div class="hint">Reading <code>{geoip.file_path}</code> from UMAGO_GEOIP_PATH; the stored database is ignored.</div>
            {:else if geoip.has_data}
              <div class="hint">{geoip.edition || 'Unknown edition'}{#if geoip.build_date}{' · built '}{geoip.build_date}{/if} · {(geoip.size_bytes / 1048576).toFixed(1)} MB{#if geoip.synced_at}<span title={geoip.synced_at}>{' · synced '}{fmtExact(geoip.synced_at)} ({fmtAgo(geoip.synced_at)})</span>{/if}</div>
              {#if geoip.sync_error}<div class="hint bad">Last refresh failed: {geoip.sync_error}</div>{/if}
            {:else}
              <div class="hint">No database stored. Refresh downloads one for the source above, or upload an .mmdb file.</div>
            {/if}
          </div>
          <div class="row-actions">
            <Button variant="secondary" size="sm" disabled={geoBusy} onclick={geoRefresh}>{geoBusy ? 'Working' : 'Refresh now'}</Button>
            {#if geoip.has_data && !geoip.file_path}<button type="button" class="plain" onclick={geoClearData}>Delete</button>{/if}
          </div>
        </div>
        {#if !geoip.file_path}
          <div class="setting">
            <div class="text">
              <div class="label">Upload .mmdb</div>
              <div class="hint">A DB-IP or MaxMind file, city or country edition, up to 300 MB.</div>
            </div>
            <input type="file" accept=".mmdb" aria-label="Upload .mmdb" onchange={geoUpload} disabled={geoBusy} />
          </div>
        {/if}
        <div class="setting">
          <div class="text">
            <div class="hint">Lookup order per hit: proxy country header, then this database, then the visitor's time zone. IPs are never stored, only the resolved country and city. DB-IP data is CC BY 4.0 and MaxMind GeoLite2 needs its attribution note; see the README.</div>
          </div>
        </div>
      {:else}
        <p class="muted">Loading…</p>
      {/if}
    </section>
      </Tabs.Content>
    {/if}
  </Tabs.Root>

{#if isProfile && showMintToken}
  <Modal title="New MCP token" subtitle="Read-only, for AI agents at the MCP endpoint. The secret is shown once." onclose={() => (showMintToken = false)}>
    <form
      class="modal-form"
      onsubmit={(e) => {
        e.preventDefault()
        mint()
      }}
    >
      <Input bind:value={tokenName} placeholder="Name, e.g. Claude" aria-label="MCP token name" />
      {#if error}<p class="bad" role="alert">{error}</p>{/if}
      <div class="modal-actions">
        <Button variant="secondary" size="sm" type="button" onclick={() => (showMintToken = false)}>Cancel</Button>
        <Button type="submit" size="sm" disabled={mintingToken}>{mintingToken ? 'Creating…' : 'Create MCP token'}</Button>
      </div>
    </form>
  </Modal>
{/if}

{#if showMintKey}
  <Modal title="New API key" subtitle="For scripts and CI via the REST API — not the MCP endpoint. The secret is shown once." onclose={() => (showMintKey = false)}>
    <form
      class="modal-form"
      onsubmit={(e) => {
        e.preventDefault()
        mintKey()
      }}
    >
      <Input bind:value={keyName} placeholder="Name, e.g. CI deploy script" aria-label="API key name" />
      <select bind:value={keyScopes} aria-label="API key scopes"><option value="read,write">Can read and write</option><option value="read">Read-only</option></select>
      {#if error}<p class="bad" role="alert">{error}</p>{/if}
      <div class="modal-actions">
        <Button variant="secondary" size="sm" type="button" onclick={() => (showMintKey = false)}>Cancel</Button>
        <Button type="submit" size="sm" disabled={mintingKey}>{mintingKey ? 'Creating…' : 'Create API key'}</Button>
      </div>
    </form>
  </Modal>
{/if}

{#if showTotpSetup}
  <Modal title="Set up two-factor authentication" subtitle="Scan the QR code, then enter a code to finish." onclose={closeTotpSetup}>
    <form
      class="modal-form"
      onsubmit={(e) => {
        e.preventDefault()
        confirmTotp()
      }}
    >
      {#if totpQR}<img class="totp-qr" src={totpQR} alt="2FA setup QR code" width="160" height="160" />{/if}
      {#if totpSecret}
        <div class="hint">Secret: <code>{totpSecret}</code> <button type="button" class="plain" onclick={() => copyFeedback.copy(totpSecret, 'totp-secret')}>{copyFeedback.copied === 'totp-secret' ? 'Copied' : 'Copy'}</button></div>
      {/if}
      <Input bind:value={totpCode} placeholder="123456" aria-label="Authenticator code" inputmode="numeric" mono />
      {#if error}<p class="bad" role="alert">{error}</p>{/if}
      <div class="modal-actions">
        <Button variant="secondary" size="sm" type="button" onclick={closeTotpSetup}>Cancel</Button>
        <Button type="submit" size="sm" disabled={!totpCode.trim()}>Confirm</Button>
      </div>
    </form>
  </Modal>
{/if}

{#if isAdmin}
{#if showAddUser}
  <Modal title="Add user" subtitle="Admins manage everything, members manage sites, viewers only read." onclose={() => (showAddUser = false)}>
    <form
      class="modal-form"
      onsubmit={(e) => {
        e.preventDefault()
        createUser()
      }}
    >
      <Input bind:value={newUsername} placeholder="Username" aria-label="New username" />
      <Input bind:value={newPassword} placeholder="Password (8+ chars)" aria-label="New password" type="password" />
      <select bind:value={newRole} aria-label="New role"><option value="viewer">viewer</option><option value="member">member</option><option value="admin">admin</option></select>
      {#if error}<p class="bad" role="alert">{error}</p>{/if}
      <div class="modal-actions">
        <Button variant="secondary" size="sm" type="button" onclick={() => (showAddUser = false)}>Cancel</Button>
        <Button type="submit" size="sm" disabled={!newUsername.trim() || newPassword.length < 8}>Add user</Button>
      </div>
    </form>
  </Modal>
{/if}

{#if memberModalTid}
  {@const mtid = memberModalTid}
  <Modal title="Add member" subtitle="They gain access to this team's pinned sites." onclose={() => (memberModalTid = null)}>
    <form
      class="modal-form"
      onsubmit={(e) => {
        e.preventDefault()
        addMember(mtid)
      }}
    >
      <select bind:value={memberUser[mtid]} aria-label="User">
        <option value="" disabled>Choose a user</option>
        {#each users.filter((x) => !(members[mtid] ?? []).some((m) => m.user_id === x.id)) as u (u.id)}<option value={u.id}>{u.username}</option>{/each}
      </select>
      <select bind:value={memberRole[mtid]} aria-label="Member role"><option value="member">member</option><option value="manager">manager</option><option value="owner">owner</option><option value="viewer">viewer</option></select>
      {#if error}<p class="bad" role="alert">{error}</p>{/if}
      <div class="modal-actions">
        <Button variant="secondary" size="sm" type="button" onclick={() => (memberModalTid = null)}>Cancel</Button>
        <Button type="submit" size="sm" disabled={!(memberUser[mtid] ?? '').trim()}>Add</Button>
      </div>
    </form>
  </Modal>
{/if}

{#if showCreateTeam}
  <Modal title="Create team" subtitle="Pin sites to the team from a site's settings." onclose={() => (showCreateTeam = false)}>
    <form
      class="modal-form"
      onsubmit={(e) => {
        e.preventDefault()
        createTeam()
      }}
    >
      <Input bind:value={teamName} placeholder="Team name" aria-label="Team name" />
      {#if error}<p class="bad" role="alert">{error}</p>{/if}
      <div class="modal-actions">
        <Button variant="secondary" size="sm" type="button" onclick={() => (showCreateTeam = false)}>Cancel</Button>
        <Button type="submit" size="sm" disabled={!teamName.trim()}>Create team</Button>
      </div>
    </form>
  </Modal>
{/if}
{/if}

{#if status}
<footer class="version">Umago {status.version === 'dev' ? 'dev' : `v${status.version.replace(/^v/, '')}`} · <a href="https://github.com/philippdormann/umago" target="_blank" rel="noopener" aria-label="Umago GitHub repository (opens in new tab)">GitHub <span aria-hidden="true" class="ext">↗</span></a></footer>
{/if}

  {#if error}<p class="bad" role="alert">{error}</p>{/if}
{:else if error}
  <p class="bad" role="alert">{error}</p>
{/if}

<style>
  .metrics { display: flex; gap: 36px; flex-wrap: wrap; }
  .card { border: 1px solid var(--up-border-hairline); border-radius: var(--up-radius-card); padding: 20px; display: flex; flex-direction: column; gap: 4px; scroll-margin-top: 12px; }
  .card-title { font: var(--up-type-setting); font-weight: 700; margin-bottom: 6px; }
  .save-state { font: var(--up-type-meta); font-weight: 400; color: var(--up-text-faint); margin-left: 8px; }
  /* Classes passed into the shadcn Tabs primitives render inside the child
     components, so they need :global to match at runtime. */
  :global(.settings-tabs) { display: flex; flex-direction: column; gap: 20px; }
  :global(.settings-tabs-list) { width: 100%; justify-content: flex-start; flex-wrap: wrap; height: auto; row-gap: 6px; }
  :global(.settings-tabs-list [data-slot='tabs-trigger']) { flex: 0 0 auto; height: auto; padding: 6px 12px; }
  .tab-stack { display: flex; flex-direction: column; gap: 36px; }
  .setting { display: flex; align-items: center; justify-content: space-between; gap: 24px; padding: 14px 0; border-bottom: 1px solid var(--up-border-hairline); }
  .setting:last-child { border-bottom: none; }
  .import-block { display: flex; flex-direction: column; gap: 10px; padding-top: 14px; }
  .import-form { display: flex; flex-wrap: wrap; gap: 8px; align-items: center; }
  .import-form select, .import-form input[type='file'] { font: var(--up-type-meta); color: var(--up-ink); background: var(--up-bg); border: 1px solid var(--up-control-border); border-radius: var(--up-radius-control); height: 34px; padding: 0 8px; max-width: 100%; }
  .import-form input[type='file'] { font-size: 11px; }
  .sample { display: flex; flex-direction: column; gap: 4px; }
  .sample-row { display: grid; grid-template-columns: 100px 130px 1fr 40px; gap: 8px; font: var(--up-type-meta); color: var(--up-text-secondary); }
  .progress { height: 6px; background: var(--up-bg-hover); border-radius: 999px; overflow: hidden; }
  .progress-bar { height: 100%; background: var(--up-accent); transition: width 200ms ease-out; }
  .text { display: flex; flex-direction: column; gap: 2px; min-width: 0; }
  .label { font: var(--up-type-setting); }
  .name { font: var(--up-type-row-title); }
  .hint { font: var(--up-type-meta); color: var(--up-text-muted); line-height: 1.5; }
  .hint code { font: var(--up-type-code); }
  .mono { font: var(--up-type-code); }
  .ctl { width: 220px; flex-shrink: 0; }
  .tokens { display: flex; flex-direction: column; gap: 10px; padding-top: 14px; }
  .intro { margin-bottom: 4px; }
  .compare-wrap { overflow-x: auto; padding-top: 6px; }
  .compare { border-collapse: collapse; width: 100%; font: var(--up-type-meta); color: var(--up-text-secondary); }
  .compare th, .compare td { border-top: 1px solid var(--up-border-hairline); padding: 8px 10px; text-align: left; vertical-align: top; }
  .compare thead th { border-top: none; color: var(--up-ink); font-weight: 600; }
  .compare tbody th { color: var(--up-text-muted); font-weight: 400; white-space: nowrap; }
  .compare code { font: var(--up-type-code); }
  .cred-block { border-top: 1px solid var(--up-border-hairline); margin-top: 10px; padding-top: 4px; scroll-margin-top: 12px; }
  .pill { display: inline-flex; align-items: center; border: 1px solid var(--up-control-border); border-radius: 999px; padding: 1px 8px; font: var(--up-type-meta); color: var(--up-text-secondary); background: var(--up-bg-hover); vertical-align: middle; white-space: nowrap; }
  .empty { border: 1px solid var(--up-border-hairline); border-radius: var(--up-radius-control); background: var(--up-bg-hover); padding: 12px; font: var(--up-type-meta); color: var(--up-text-muted); line-height: 1.5; }
  .totp-qr { width: 160px; height: 160px; background: #fff; padding: 8px; border-radius: 8px; border: 1px solid var(--up-border-hairline); }
  .row { display: flex; align-items: center; justify-content: space-between; gap: 16px; padding: 10px 0; border-top: 1px solid var(--up-border-hairline); }
  /* Sessions read as one sub-list under their header: the header drops its
     border-bottom and the panel's top border is the only separator above the
     first row; rows keep hairlines only between each other. */
  .setting.sessions-head { border-bottom: none; padding-bottom: 8px; }
  .sessions-list { display: flex; flex-direction: column; border: 1px solid var(--up-border-hairline); border-radius: var(--up-radius-control); background: var(--up-bg-hover); padding: 2px 12px; }
  .sessions-list .row:first-child { border-top: none; }
  .session { gap: 12px; }
  .session .text { flex: 1; }
  .session-expires { display: block; }
  .session-name { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; }
  .brand-bit { display: inline-flex; align-items: center; gap: 5px; }
  .session-name .on { color: var(--up-text-faint); font-weight: 400; }
  .pill.current { border-color: var(--up-accent); color: var(--up-accent); background: var(--up-accent-tint); font-weight: 600; }
  .glyph-unknown { display: inline-flex; align-items: center; justify-content: center; border-radius: 50%; background: var(--up-accent-tint); flex-shrink: 0; }
  .row.dimmed { opacity: 0.55; }
  .plain:disabled { cursor: not-allowed; opacity: 0.5; }
  .plain:disabled:hover { color: var(--up-text-muted); }
  select:disabled { cursor: not-allowed; opacity: 0.6; }
  .plain { background: none; border: none; padding: 0; cursor: pointer; font: var(--up-type-ui); color: var(--up-text-muted); }
  .plain:hover { color: var(--up-ink); }
  .remove { font-size: 16px; color: var(--up-text-faint); line-height: 1; }
  .remove:hover { color: var(--up-degraded-strong); }
  .row-actions select, .modal-form select { font: var(--up-type-meta); color: var(--up-ink); background: var(--up-bg); border: 1px solid var(--up-control-border); border-radius: var(--up-radius-control); height: 30px; padding: 0 8px; }
  /* Bare selects in setting rows (first day of the week): match the text inputs (.ctl is 220px). min-width lets the long "Follow the system default" label in My profile expand past it. */
  .setting select { font: var(--up-type-meta); color: var(--up-ink); background: var(--up-bg); border: 1px solid var(--up-control-border); border-radius: var(--up-radius-control); height: 34px; padding: 0 8px; min-width: 220px; max-width: 100%; flex-shrink: 0; }
  .list-actions { display: flex; padding-top: 6px; }
  .modal-form { display: flex; flex-direction: column; gap: 12px; }
  .modal-form select { height: 34px; }
  .modal-actions { display: flex; justify-content: flex-end; gap: 8px; }
  .row-actions { display: flex; gap: 10px; align-items: center; }
  .team { display: flex; flex-direction: column; gap: 4px; padding: 10px 0; border-top: 1px solid var(--up-border-hairline); }
  .row.sub { border-top: none; padding: 4px 0 4px 16px; }
  .ctl.narrow { width: 180px; flex-shrink: 0; }
  .minted { display: flex; flex-direction: column; gap: 8px; padding: 12px 0 6px; }
  .code { background: var(--up-surface-dark); border-radius: var(--up-radius-tooltip); padding: 12px 14px; display: flex; align-items: flex-start; justify-content: space-between; gap: 16px; }
  .snippet { font: var(--up-type-code); color: var(--up-text-on-dark); word-break: break-all; }
  .copy { background: none; border: none; padding: 2px 0; cursor: pointer; font: var(--up-type-small); color: var(--up-text-on-dark-accent); flex-shrink: 0; }
  .copy:hover { color: var(--up-text-on-dark); }
  .config { font: var(--up-type-code); color: var(--up-text-secondary); background: var(--up-bg-hover); border-radius: var(--up-radius-control); padding: 10px 12px; margin: 0; overflow-x: auto; }
  .btn { font: var(--up-type-ui); color: var(--up-ink); background: var(--up-bg); box-shadow: inset 0 0 0 1px var(--up-control-border); border-radius: var(--up-radius-control); height: 34px; padding: 0 16px; display: inline-flex; align-items: center; }
  .btn:hover { background: var(--up-bg-hover); color: var(--up-ink); }
  .bad { font: var(--up-type-meta); color: var(--up-degraded-strong); }
  .version { font: var(--up-type-meta); color: var(--up-text-faint); text-align: center; padding: 12px 0 4px; }
  .version a { color: inherit; text-decoration: none; }
  .version a:hover { color: var(--up-ink); text-decoration: underline; }
  .version .ext { font-size: 0.85em; line-height: 1; }
  @media (max-width: 600px) {
    .setting { flex-direction: column; align-items: flex-start; gap: 10px; }
    .ctl { width: 100%; }
  }
</style>

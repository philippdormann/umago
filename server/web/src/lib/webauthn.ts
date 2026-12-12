// Browser WebAuthn helpers: convert the server's base64url JSON options
// to/from the ArrayBuffer shapes navigator.credentials expects.

export function b64ToBuffer(b64: string): ArrayBuffer {
  const bin = atob(b64.replace(/-/g, '+').replace(/_/g, '/'))
  const bytes = new Uint8Array(bin.length)
  for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i)
  return bytes.buffer
}

export function bufferToB64(buf: ArrayBuffer | null): string {
  if (!buf) return ''
  const bytes = new Uint8Array(buf)
  let bin = ''
  for (const b of bytes) bin += String.fromCharCode(b)
  return btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}

/** Options JSON from the server ({publicKey:{...}}) ready for create(). */
export function creationOptions(options: { publicKey: any }): PublicKeyCredentialCreationOptions {
  const pk = options.publicKey
  return {
    ...pk,
    challenge: b64ToBuffer(pk.challenge),
    user: { ...pk.user, id: b64ToBuffer(pk.user.id) },
    excludeCredentials: (pk.excludeCredentials ?? []).map((c: any) => ({ ...c, id: b64ToBuffer(c.id) })),
  }
}

/** Options JSON from the server ready for get(). */
export function requestOptions(options: { publicKey: any }): PublicKeyCredentialRequestOptions {
  const pk = options.publicKey
  return {
    ...pk,
    challenge: b64ToBuffer(pk.challenge),
    allowCredentials: (pk.allowCredentials ?? []).map((c: any) => ({ ...c, id: b64ToBuffer(c.id) })),
  }
}

/** A PublicKeyCredential as the JSON shape the server parses. */
export function credentialJSON(cred: PublicKeyCredential): any {
  const anyCred = cred as any
  if (typeof anyCred.toJSON === 'function') return anyCred.toJSON()
  const response: Record<string, string> = {}
  for (const [k, v] of Object.entries(cred.response ?? {})) {
    if (v instanceof ArrayBuffer) response[k] = bufferToB64(v)
  }
  return {
    id: cred.id,
    type: cred.type,
    rawId: bufferToB64(cred.rawId),
    response,
    clientExtensionResults: cred.getClientExtensionResults?.() ?? {},
  }
}

export const supportsWebAuthn = () => typeof window !== 'undefined' && !!window.PublicKeyCredential && !!navigator.credentials

import { describe, expect, test } from 'vitest'
import { b64ToBuffer, bufferToB64, creationOptions, requestOptions, webauthnErrorMessage } from './webauthn'

describe('webauthn helpers', () => {
  test('base64url round-trip', () => {
    const bytes = new Uint8Array([0, 1, 250, 251, 252, 255])
    const b64 = bufferToB64(bytes.buffer)
    expect(b64).not.toContain('+')
    expect(b64).not.toContain('/')
    expect(new Uint8Array(b64ToBuffer(b64))).toEqual(bytes)
  })

  test('creation options convert challenge and user id', () => {
    const opts = creationOptions({
      publicKey: {
        challenge: bufferToB64(new Uint8Array([9, 9]).buffer),
        rp: { name: 'Umago', id: 'example.com' },
        user: { id: bufferToB64(new Uint8Array([7]).buffer), name: 'alice', displayName: 'alice' },
        excludeCredentials: [{ type: 'public-key', id: bufferToB64(new Uint8Array([3]).buffer) }],
      },
    })
    expect(new Uint8Array(opts.challenge as ArrayBuffer)).toEqual(new Uint8Array([9, 9]))
    expect(new Uint8Array(opts.user.id as ArrayBuffer)).toEqual(new Uint8Array([7]))
    expect(new Uint8Array(opts.excludeCredentials![0].id as ArrayBuffer)).toEqual(new Uint8Array([3]))
  })

  test('error messages name the likely cause per DOMException', () => {
    expect(webauthnErrorMessage({ name: 'NotAllowedError' })).toContain('Bitwarden')
    expect(webauthnErrorMessage({ name: 'SecurityError' })).toContain('HTTPS')
    expect(webauthnErrorMessage({ name: 'NotSupportedError' })).toContain('HTTPS')
    expect(webauthnErrorMessage({ name: 'InvalidStateError' })).toContain('already has a passkey')
    expect(webauthnErrorMessage({ name: 'AbortError' })).toContain('timed out')
    expect(webauthnErrorMessage(new Error('boom'))).toBe('boom')
    expect(webauthnErrorMessage({ name: 'NotAllowedError' }, 'Passkey sign-in')).toContain('Passkey sign-in was cancelled')
  })

  test('request options convert allow list', () => {
    const opts = requestOptions({
      publicKey: {
        challenge: bufferToB64(new Uint8Array([1]).buffer),
        allowCredentials: [{ type: 'public-key', id: bufferToB64(new Uint8Array([2]).buffer) }],
      },
    })
    expect(new Uint8Array(opts.allowCredentials![0].id as ArrayBuffer)).toEqual(new Uint8Array([2]))
  })
})

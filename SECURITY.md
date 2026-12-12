# Security

## Reporting a vulnerability

Please do not open a public issue for security problems. Use
[GitHub's private vulnerability reporting](https://github.com/philippdormann/umago/security/advisories/new)
on this repository. You will get an acknowledgement within a few days and a
fix or mitigation as soon as one is ready.

Only the latest release is supported.

## Hardening notes

- Set `UMAGO_ADMIN_USER` and a unique `UMAGO_ADMIN_PASSWORD`. The server
  refuses to start without a login unless `UMAGO_ALLOW_OPEN=true` is set
  explicitly, and refuses well-known default passwords (including the
  placeholder shipped in `.env.example`). Only run open behind your own
  proxy or VPN.
- Put Umago behind an HTTPS proxy. It reads the client IP from
  `X-Forwarded-For` by default (`UMAGO_TRUST_PROXY`), so make sure the
  proxy overwrites that header rather than appending to it, and set
  `UMAGO_TRUST_PROXY=false` when the server is reachable directly.
- Credentials come in classes, stored hashed: browser sessions (30 days,
  revocable per device), API keys (`umago_key_…`, scopes `read`/`write`/
  `admin`/`metrics` — a write or admin key is a full credential for the
  REST API), and per-user MCP tokens (`umago_tok_…`, read-only analytics;
  the MCP endpoint itself is off by default). Revoke any you no longer
  use; changing a user's password ends their sessions, and an admin
  resetting another user's password also revokes their MCP tokens.
- Set `UMAGO_ENCRYPTION_KEY` (32 bytes, base64 or hex) before connecting
  integrations: Google, Polar and notification webhook secrets (and
  TOTP secrets) are sealed at rest with it, and saving those secrets is
  refused while no key is configured rather than storing them in
  plaintext. Keep the key safe: with it lost, the sealed values cannot
  be read and the integrations must be reconnected.
- Favicon and notification webhook fetches go through a guard that
  refuses loopback, private, link-local and carrier-grade NAT addresses,
  including after redirects. Public share links and visitor badges are
  unauthenticated by design — treat their URLs as public.
- Protect the `data` directory (SQLite) or your Postgres instance as you
  would any secret: it holds password hashes, session and token hashes,
  and (unless encrypted as above) integration credentials.

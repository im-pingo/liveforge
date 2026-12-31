# Authentication And TLS

The checked-in sample configuration is for local development only: it disables TLS and authentication and uses the console credentials `admin/admin`. Never expose it publicly unchanged.

## Prerequisites

- Bind API and media listeners to loopback while testing.
- Obtain a trusted certificate for public browser/API use, or use `tls.auto` only for temporary local development.
- Generate independent high-entropy values for management tokens, JWT secrets, SIP credentials, webhook secrets, source tokens, and console password.
- Store secrets outside version control and inject them at runtime.

## Secure Management Configuration

```yaml
tls:
  cert_file: "/etc/liveforge/tls/fullchain.pem"
  key_file: "/etc/liveforge/tls/privkey.pem"
  auto: false
api:
  listen: "127.0.0.1:8090"
  tls: true
  auth:
    bearer_token: ""
    tokens:
      - {name: monitoring, token: "${VIEWER_TOKEN}", role: viewer}
      - {name: operations, token: "${OPERATOR_TOKEN}", role: operator}
      - {name: administration, token: "${ADMIN_TOKEN}", role: admin}
  console:
    username: "${CONSOLE_USERNAME}"
    password: "${CONSOLE_PASSWORD}"
    role: admin
  audit:
    max_entries: 1000
limits:
  rate_limit:
    enabled: true
    rate: 20
    burst: 40
    trusted_proxies: []
auth:
  enabled: true
  publish:
    mode: token
    token: {secret: "${PUBLISH_JWT_SECRET}", algorithm: HS256}
  subscribe:
    mode: token
    token: {secret: "${SUBSCRIBE_JWT_SECRET}", algorithm: HS256}
```

Client-IP forwarding headers are ignored by default. Add only the exact reverse
proxy IP addresses or CIDR networks you operate to `trusted_proxies`; malformed
entries are rejected during configuration validation. Never trust a broad
network merely to make `X-Forwarded-For` appear in logs, because that lets any
peer in the network choose a new rate-limit identity.
For a trusted direct peer, LiveForge scans `X-Forwarded-For` from right to left,
removes configured trusted proxy hops, and uses the first untrusted hop. This
prevents an attacker-controlled left prefix from creating a fresh rate-limit
bucket on every request. A malformed non-empty chain falls back to the direct
peer.

The API, WebRTC signaling, and metrics HTTP listeners use fixed transport
guards: `ReadHeaderTimeout` is 5 seconds and `IdleTimeout` is 2 minutes. API and
WebRTC signaling also use a 10-second total request `ReadTimeout`; incomplete
SDP bodies return408 and release their connection slot. This
limits slow header parsing and idle keep-alive connections without replacing
the existing handler or media write deadlines; no server-level `WriteTimeout`
is added by this policy.

Global TLS files/mode, `api.listen`, `api.tls`, `auth.enabled`, and audit capacity require restart. Named management tokens, the legacy management bearer, console credentials/role, and publish/subscribe rule details are hot-reloadable.

The deprecated management token path is `auth.api.bearer_token`. Move it to `api.auth.bearer_token`. Normalization uses the deprecated value only when the current path is empty; if both exist, `api.auth.bearer_token` wins. They do not create two active credentials. New deployments should prefer named `api.auth.tokens` for attribution and least privilege.

## Verify Locally

```bash
export LIVEFORGE_API=https://127.0.0.1:8090
curl --cacert /etc/liveforge/tls/fullchain.pem -fsS \
  "$LIVEFORGE_API/api/v1/server/health"
curl --cacert /etc/liveforge/tls/fullchain.pem -fsS \
  -H "Authorization: Bearer $VIEWER_TOKEN" \
  "$LIVEFORGE_API/api/v1/server/info"
curl --cacert /etc/liveforge/tls/fullchain.pem -sS -o /dev/null -w '%{http_code}\n' \
  -X DELETE -H "Authorization: Bearer $VIEWER_TOKEN" \
  "$LIVEFORGE_API/api/v1/streams/live/test"
```

Health and authorized reads return 200. Viewer deletion returns 403. Missing or invalid credentials return 401; rate limiting can return 429. Do not use `curl -k` as a production workaround.

Management authentication accepts `Authorization: Bearer <token>` or a valid `lf_session` cookie issued by console login. The cookie is HttpOnly, SameSite=Strict, scoped to `/`, and carries `Secure` whenever the API listener is configured for TLS. A plain HTTP development listener leaves `Secure` unset so local login remains usable; never use that profile on a public endpoint. Health is always public. When neither a management bearer nor named token is configured, compatibility mode grants anonymous admin access; use that only on an isolated development listener.

Registered management endpoints are protected even when a custom signaling
path is outside `/api/`; custom mutations require admin `server:mutate`.
`POST /console/logout` expires the browser cookie and redirects303 to login
(GET returns405). This is browser logout, not revocation of previously copied
signed tokens. A401 pauses Console polling, keeps the draft in page memory, and
allows sign-in in a new tab followed by Resume; no bearer token or draft is
persisted in browser storage.

## Enterprise Sign-In

Set `api.auth.state_path` to one JSON state file before enabling any feature in
this section. The file is created with mode 0600 and stores self-service API
keys (hashes only), TOTP enrollment and recovery-code hashes, and the generated
console session secret. The path is a restart setting; `api_keys`, `mfa`, and
`oidc` hot-reload.

- **Self-service API keys** (`api_keys.enabled`, `api_keys.max_keys`, default
  100): `GET|POST /api/v1/auth/api-keys` and
  `DELETE /api/v1/auth/api-keys/{id}` (`apikeys:read` / `apikeys:write`). The
  bearer token is returned exactly once with `Cache-Control: no-store`; only
  its SHA-256 hash and a display prefix are stored. Keys carry a role, optional
  permission `scopes`, an optional `tenant` binding, and an optional
  `expires_in` Go duration of at most `87600h`. A principal cannot create or
  revoke a key above its own role, tenant, or scopes, and a tenant principal
  sees only its tenant's keys. The Console Security view creates, lists, and
  revokes keys; revocation is immediate.
- **TOTP MFA** (`mfa.enabled`, `mfa.issuer`, `mfa.recovery_codes`):
  `GET /api/v1/auth/mfa/status`, `POST /api/v1/auth/mfa/enroll`,
  `POST /api/v1/auth/mfa/activate` with `{"code":"123456"}`, and
  `POST /api/v1/auth/mfa/disable`. Enrollment starts only from a password
  session; the secret and otpauth URL are shown once with `no-store`, activation
  returns single-use recovery codes once, and later console logins require the
  password plus a TOTP or recovery code. Disabling removes the enrollment and
  restores password-only sign-in.
- **OIDC single sign-on** (`oidc.enabled`, `oidc.issuer`, `oidc.client_id`,
  optional `oidc.client_secret` for confidential clients, `oidc.redirect_url`,
  `oidc.scopes`, `oidc.username_claim`, `oidc.role_claim`,
  `oidc.role_mapping`, `oidc.default_role`, `oidc.session_ttl`): the login page
  offers `Sign in with SSO` at `GET /console/oidc/login`, and the callback
  `/console/oidc/callback` verifies the ID token against the issuer JWKS with
  the authorization-code flow plus PKCE and state/nonce cookies. The principal
  comes from `username_claim` (`email`/`sub` fallbacks); `role_mapping` maps
  `role_claim` values to viewer/operator/admin and the highest-ranked match
  wins, otherwise `default_role` applies. Set `redirect_url` when the console
  is served behind a reverse proxy. The password form remains for break-glass
  access.

WebRTC publish/subscribe authorization is controlled by `auth.publish` and `auth.subscribe`, not management RBAC. Browser camera/microphone access also requires HTTPS or a browser-recognized secure context; ICE/TURN and UDP reachability are separate requirements.

## Diagnostics And Metrics

The notification WebSocket (default `/api/v1/events`) requires management
`server:read` when enabled. A present browser Origin must match the request
host and port; native clients may omit Origin. The library does not compare
Origin scheme. Rejected origins receive 403, and sender shutdown stops new
handshakes with 503. See [protocol input guards](protocol-input-safety.md) for
RTSP framing/read budgets, H.264 assembly limits and shutdown behavior.

Use `GET /api/v1/security/status` and `GET /api/v1/audit` with an authenticated viewer or stronger role. Status never returns token values. Audit metadata removes keys containing token, secret, password, or authorization.

```text
liveforge_api_authentication_failures_total
liveforge_api_authorization_failures_total
liveforge_api_rate_limit_denials_total
liveforge_api_audit_events_total
```

Certificate-name/trust failures occur before HTTP status codes. Once connected, expected failures are 401 for authentication, 403 for permission, and 429 for the per-IP limiter.

## Rollback And Recovery

1. Add and verify replacement management credentials before removing old ones.
2. Keep one offline recovery admin token and the previous valid certificate/key deployment artifact.
3. If a certificate rollout fails, restore the prior matched cert/key pair and restart; do not mix files from different certificates.
4. If hot token rotation fails, restore the last valid source document and refresh from a protected channel.
5. Never recover by disabling authentication or TLS on a public listener. First bind to loopback/private networking or block ingress.

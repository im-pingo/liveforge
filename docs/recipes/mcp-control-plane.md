# MCP Control Plane

LiveForge serves the Model Context Protocol (MCP) at `POST /mcp` on the management API listener, speaking protocol `2026-07-28` through `github.com/modelcontextprotocol/go-sdk` v1.9.1. MCP-capable agents can inspect streams, read the same state as resources, subscribe to change notifications, and—when the corresponding modules are enabled—inspect analysis sessions, moderation reviews, capture artifacts, voice calls, and tenant quotas. With an operator or admin credential they can also disconnect publishers and drive the audited control actions those modules expose.

MCP is a management control plane, not a media transport. Tool calls and resources return management metadata; `liveforge_snapshot` is the single, explicitly bounded exception and returns one JPEG frame as image content.

## Prerequisites

- `api.enabled: true` (the default).
- Management authentication configured with `api.auth.bearer_token` or `api.auth.tokens`.
- Optional OAuth metadata (`api.oauth`) for clients that discover the authorization server with RFC 9728; see [OAuth Protected Resource Metadata](#oauth-protected-resource-metadata).
- The sample `configs/liveforge.yaml` disables authentication and TLS. Do not expose it unchanged.

## Endpoint And Transport

| Property | Value |
| --- | --- |
| URL | `http://HOST:8090/mcp` on the `api.listen` listener |
| Transport | MCP Streamable HTTP, stateless |
| Protocol | `2026-07-28` (older protocol versions negotiate down) |
| Requests | `POST` only; `GET` and `DELETE` return `405` |
| Authentication | `Authorization: Bearer <token>`, the same token or console session accepted by `/api/v1/*` |
| TLS | Follows the API listener TLS configuration |

The server does not issue or require `Mcp-Session-Id`. Each request is independent: every POST builds a fresh `mcp.Server` for the authenticated principal, so the advertised tools, resources, and prompts always match the caller's role and the modules loaded at that moment.

## Tools

| Tool | Required permission | Roles | Behavior |
| --- | --- | --- | --- |
| `liveforge_list_streams` | `streams:read` | viewer, operator, admin | List active streams with state, codecs, subscribers, GOP summary, and live bitrate/FPS. Optional `query` substring and `limit` (default 50, maximum 200). |
| `liveforge_get_stream` | `streams:read` | viewer, operator, admin | Return one stream's detailed state. A missing key is a tool error. |
| `liveforge_server_info` | `server:read` | viewer, operator, admin | Return version, uptime, modules, endpoints, and capability flags. |
| `liveforge_get_transcript` | `streams:read` | viewer, operator, admin | Return the rolling per-stream transcript with optional text and media-time filters. Registered only when the transcript module is enabled. |
| `liveforge_snapshot` | `streams:read` | viewer, operator, admin | Capture the current frame of a publishing stream and return it as image content. Registered only when the capture module provides snapshot capture and content reading. See [Snapshots](#snapshots). |
| `liveforge_kick_publisher` | `streams:kick` | operator, admin | Disconnect the current publisher after confirmation. The stream key remains available for a replacement. Writes an audit entry with action `streams:kick`. |

Optional modules add bounded read tools. Each tool is registered only when its module is loaded:

| Tool | Module | Behavior |
| --- | --- | --- |
| `liveforge_list_analyze_sessions` | `analyze` | List active analysis sessions with stream key, mode, state, publisher generation, window counters, dropped windows, received events, and media bytes. |
| `liveforge_list_moderation_reviews` | `moderation` | List retained moderation hits and review state newest-first. `status` is `open`, `acknowledged`, `resolved`, or `all` (default `open`); optional `stream_key` and `limit` (default 100, maximum 200). |
| `liveforge_list_captures` | `capture` | List retained snapshot and clip artifacts newest-first with stream key, state, content type, size, duration, and content path. Optional `limit`. |
| `liveforge_list_voice_calls` | `voiceai` | List active voice AI bridges with stream key, call ID, direction, publisher, connection state, start time, reconnect count, and frames sent. |
| `liveforge_quota_status` | `quota` | Return tenant quota limits, live admissions, rolling-window cost metrics, and lifetime admission/rejection counters. |

Controlled actions are advertised only when the module exists and the authenticated role holds the matching permission. Every call is audited:

| Tool | Required permission | Roles | Behavior |
| --- | --- | --- | --- |
| `liveforge_start_analysis_session` | `analyze:write` | operator, admin | Start a manual analysis session for a publishing stream with optional `backend`, `sampling`, `format`, `audio_format`, `vad`, `duration_ms`, `interval_ms`, and track overrides. Fails when the stream is missing, not publishing, the backend is unknown, the sampling policy or codec is invalid, the per-stream session limit is reached, consent is denied, or the tenant quota is exhausted. |
| `liveforge_stop_analysis_session` | `analyze:write` | operator, admin | Stop one analysis session by session ID. |
| `liveforge_review_moderation_hit` | `moderation:review` | operator, admin | Move a hit through the review queue. The authenticated principal is recorded as the reviewer; reopening clears review fields, and resolving without a note keeps an earlier note. |
| `liveforge_dial_voice_call` | `voiceai:call` | operator, admin | Start an outbound SIP call and attach a voice bridge after confirmation. Omit `stream_key` to generate one from the outbound prefix. The target must match `voiceai.outbound.allowlist` and the outbound rate limit and tenant quota still apply. |
| `liveforge_hangup_voice_call` | `voiceai:call` | operator, admin | Hang up an active voice call by call ID after confirmation. |

The tool list is built from the authenticated principal. A viewer never sees mutating tools, and a disabled module contributes no tools at all.

### Confirmation Through Multi-Round-Trip Input

Destructive or open-world tools (`liveforge_kick_publisher`, `liveforge_dial_voice_call`, `liveforge_hangup_voice_call`) do not accept a `confirm` argument. Instead they use the MCP multi-round-trip (MRTR) input-required flow:

1. The first call performs no action. It returns a tool result with `isError` unset, `inputRequests.confirm` naming an `elicitation/create` request (`mode: "form"`, a message describing the exact action and target), and a `requestState` token.
2. The client shows the elicitation to the user and retries the same tool call with the same arguments, echoing `requestState` and adding `inputResponses.confirm` with the user's answer (`accept`, `decline`, or `cancel`).
3. Only an `accept` answer with the matching `requestState` executes the action and writes the audit entry. Declining, cancelling, omitting the response, or sending a different `requestState` returns a tool error and performs nothing.

The `requestState` is a stateless hash of the tool name and its target (stream key, dial target plus stream key, or call ID), so a confirmation cannot be replayed for another action or another target. Tool annotations (`readOnlyHint`, `destructiveHint`, `idempotentHint`, `openWorldHint`) are hints for clients only; LiveForge never treats them as authorization. Clients that do not implement MRTR see the input-required result and must stop rather than retry blindly.

### Snapshots

`liveforge_snapshot` is the only tool that returns media. It calls the capture service to decode the current frame of a publishing stream and returns:

- one `image` content item with the frame bytes (base64 on the wire, JPEG by default) and its MIME type;
- a `text` content item and structured output with the capture artifact (`id`, `kind`, `stream_key`, `state`, `content_type`, `size_bytes`, `content_path`), `mime_type`, and `size_bytes`.

Safety bounds:

- The capture module must be loaded and expose both snapshot capture and artifact content reading; otherwise the tool is not advertised.
- Privacy consent: when the privacy module is present, the stream must grant consent for the `analyze` purpose. Without consent the call returns a tool error, records a `denied` audit entry, and captures nothing.
- Tenant quota: the capture service applies capture quota (`max_capture_bytes` and artifact limits); exhaustion returns a tool error.
- Size and time: frame content is capped at 2 MiB and the snapshot operation at 15 seconds. Empty or oversized content is a tool error.
- Audit: every call is recorded under action `streams:read` with resource `/mcp streams/<key>/snapshot` and result `success`, `error`, or `denied`.

Audio clips are intentionally not offered over MCP. Use `POST /api/v1/captures/clips/{stream_key}` and `GET /api/v1/captures/{capture_id}/content` for clips.

## Resources

The same state is exposed as JSON resources so clients can read and cache it without spending tool calls. Every resource uses MIME type `application/json`.

| Resource | Kind | Fields |
| --- | --- | --- |
| `liveforge://streams` | static | The stream list, same fields as `liveforge_list_streams`, capped at 50 streams. |
| `liveforge://streams/{+key}` | template | One stream's detail, same fields as `liveforge_get_stream`, for example `liveforge://streams/live/stream1`. A missing or destroying stream is resource-not-found. |
| `liveforge://transcripts/{+stream_key}` | template | The rolling transcript with default limits, same fields as `liveforge_get_transcript`. Registered only when the transcript module is loaded. |
| `liveforge://captures` | static | Retained snapshot and clip artifacts newest-first, same fields as `liveforge_list_captures` with the default limit. Registered only when the capture module is loaded. |
| `liveforge://captures/{id}` | template | One capture artifact by ID. Registered only when the capture module can look up artifacts. |

Templates use the `{+key}` reserved-expansion operator, so stream keys keep their slashes unencoded. Reading a missing resource returns the MCP resource-not-found error.

## Subscriptions

Clients using protocol `2026-07-28` can subscribe to resources with `subscriptions/listen` (the SDK exposes this as `session.Subscribe`) and receive `notifications/resources/updated` when the underlying state changes. Subscribable URIs are the static `liveforge://streams` and `liveforge://captures` resources and the template URIs under `liveforge://streams/`, `liveforge://transcripts/`, and `liveforge://captures/`. Any other URI is rejected.

Notifications are driven by the internal event bus:

- stream create, destroy, publish, and publish stop notify `liveforge://streams` and `liveforge://streams/<key>`;
- capture artifact completion notifies `liveforge://captures` and `liveforge://captures/<id>`;
- transcript updates notify `liveforge://transcripts/<stream_key>`.

The endpoint stays stateless: the open listen stream is served by the per-request server that handled that POST, and the hub tracks listeners by server instance until the stream closes or the client unsubscribes. Delivery is bounded by a 5-second write timeout per notification; a slow or dead subscriber never blocks the event bus.

## Prompts

Two reusable prompts carry operator instructions; they read no state themselves.

| Prompt | Arguments | Purpose |
| --- | --- | --- |
| `liveforge_diagnose_stream` | `stream_key` (required) | Walk through stream state, transcript, analysis sessions, quota, moderation queue, and captures, then report health, last confirmed media time, any blocker, and the next step. |
| `liveforge_moderation_review` | `stream_key`, `hit_id` (optional) | Work the moderation review queue, inspect capture evidence, optionally take a fresh snapshot, and record decisions with `liveforge_review_moderation_hit`. |

Both prompts tell the model not to call `liveforge_kick_publisher`, `liveforge_dial_voice_call`, or `liveforge_hangup_voice_call` unless the operator explicitly asks.

## OAuth Protected Resource Metadata

Set `api.oauth` (hot reloadable) to publish RFC 9728 protected-resource metadata for MCP clients:

```yaml
api:
  oauth:
    enabled: true
    resource: "https://mcp.example.com/mcp"
    authorization_servers: ["https://auth.example.com"]
    scopes_supported: ["mcp:read", "mcp:write"]
```

- With `api.oauth.enabled: false` the well-known endpoints return `404` and no `WWW-Authenticate` challenge is sent.
- With it enabled, `GET /.well-known/oauth-protected-resource/mcp` returns the document for the MCP endpoint (`api.oauth.resource`, or `scheme://host/mcp` when `resource` is empty). `GET /.well-known/oauth-protected-resource` returns the origin document: the configured resource when it has no path, otherwise `scheme://host`. Neither endpoint requires authentication, both send CORS headers (`Access-Control-Allow-Origin: *`), and `OPTIONS` returns `204`.
- Unauthenticated or invalid-token requests to `/mcp` receive `401` with `WWW-Authenticate: Bearer resource_metadata="<metadata URL>"`; a request that carried an `Authorization` header adds `error="invalid_token"`. Forbidden requests add `error="insufficient_scope"` and `scope="<scopes_supported joined by spaces>"`.
- LiveForge remains the resource server: it does not run an authorization server or OAuth flows. Clients obtain tokens from `authorization_servers` (including deployments that use Client ID Metadata Documents for client registration) and send them as bearer tokens, which LiveForge still validates against `api.auth.tokens` unless a gateway validates and maps them onto a configured token. Metadata is only useful to clients when your authorization server accepts the MCP client and issues tokens that LiveForge accepts.
- RFC 8707 audience binding: an `api.auth.tokens` entry may set `resources` to one or more resource identifiers. A non-empty list restricts the token to requests whose resource identifier matches: `api.oauth.resource` (or `scheme://host/mcp`) for `/mcp` requests, and the server origin `scheme://host` for other management API requests. A mismatch is rejected as unauthenticated (`401`), with the MCP challenge on `/mcp`. Leave `resources` empty to accept the token on every management endpoint.

## Raw HTTP Example

MCP responses may use `application/json` or `text/event-stream`; send both in `Accept`. The sequence below is stateless: no session ID is needed.

```bash
export LIVEFORGE_API_TOKEN='viewer-or-operator-token'

curl -sS http://127.0.0.1:8090/mcp \
  -H "Authorization: Bearer $LIVEFORGE_API_TOKEN" \
  -H "Content-Type: application/json" \
  -H "Accept: application/json, text/event-stream" \
  -d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2026-07-28","capabilities":{},"clientInfo":{"name":"curl","version":"1"}}}'

curl -sS http://127.0.0.1:8090/mcp \
  -H "Authorization: Bearer $LIVEFORGE_API_TOKEN" \
  -H "Content-Type: application/json" \
  -H "Accept: application/json, text/event-stream" \
  -d '{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}'

curl -sS http://127.0.0.1:8090/mcp \
  -H "Authorization: Bearer $LIVEFORGE_API_TOKEN" \
  -H "Content-Type: application/json" \
  -H "Accept: application/json, text/event-stream" \
  -d '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"liveforge_list_streams","arguments":{}}}'

curl -sS http://127.0.0.1:8090/mcp \
  -H "Authorization: Bearer $LIVEFORGE_API_TOKEN" \
  -H "Content-Type: application/json" \
  -H "Accept: application/json, text/event-stream" \
  -d '{"jsonrpc":"2.0","id":4,"method":"resources/read","params":{"uri":"liveforge://streams"}}'

curl -sS http://127.0.0.1:8090/.well-known/oauth-protected-resource/mcp
```

## Agent Client Configuration

Point the client at `http://HOST:8090/mcp` with an `Authorization: Bearer <token>` header. Client configuration syntax differs; use the client's remote HTTP MCP server settings and keep the token in an environment variable rather than in the repository. Clients that support MRTR confirmation prompt the user through their elicitation handler; clients with subscription support open the `subscriptions/listen` stream automatically.

## Authorization And Audit

- `/mcp` uses the same authentication as `/api/v1/*`. Unauthenticated requests return `401` and are audited.
- Tool authorization uses the existing viewer/operator/admin roles and permissions.
- Mutating tools record their permission (`streams:kick`, `analyze:write`, `moderation:review`, or `voiceai:call`) in the bounded audit store with the principal, role, resource, result, and remote address.
- A call that stops at the confirmation round trip performs no action and writes no audit entry. A declined or mismatched confirmation returns a tool error. `liveforge_snapshot` is audited under `streams:read` with results `success`, `error`, or `denied` (consent denied).
- The submitter identity for `liveforge_review_moderation_hit` is the authenticated token name, matching `POST /api/v1/moderation/reviews/{hit_id}`.
- The endpoint obeys the API listener's rate limiting and TLS settings.

## Verification

```bash
CGO_ENABLED=0 go test ./module/api -run 'TestMCP' -count=1
```

## Limitations

- Stateless Streamable HTTP only. GET streams are not used; subscriptions use `subscriptions/listen` POST streams.
- The MCP Tasks extension for long-running tool calls is not supported: go-sdk v1.9.1 has no Tasks API. Slow operations stay bounded and synchronous (snapshot 15 seconds) or return immediately with a session identifier (analysis sessions).
- Tools return management metadata. `liveforge_snapshot` is the only tool that returns media (bounded image content); audio clips and other media require the capture content endpoint or the media protocols.
- Optional module tools and resources appear and disappear with module registration; there is no runtime registry beyond the loaded modules.
- MCP tool calls do not replace the REST API, Console, or OpenAPI contract.

# MCP Control Plane

LiveForge serves the Model Context Protocol (MCP) at `POST /mcp` on the management API listener. MCP-capable agents can inspect streams and—when the corresponding modules are enabled—analysis sessions, moderation reviews, capture artifacts, voice calls, and tenant quotas. With an operator or admin credential they can also disconnect publishers and drive the audited control actions those modules expose.

MCP is a management control plane, not a media transport. Tool calls return management metadata only; they never carry audio or video.

## Prerequisites

- `api.enabled: true` (the default).
- Management authentication configured with `api.auth.bearer_token` or `api.auth.tokens`.
- The sample `configs/liveforge.yaml` disables authentication and TLS. Do not expose it unchanged.

## Endpoint And Transport

| Property | Value |
| --- | --- |
| URL | `http://HOST:8090/mcp` on the `api.listen` listener |
| Transport | MCP Streamable HTTP, stateless |
| Requests | `POST` only; `GET` and `DELETE` return `405` |
| Authentication | `Authorization: Bearer <token>`, the same token or console session accepted by `/api/v1/*` |
| TLS | Follows the API listener TLS configuration |

The server does not issue or require `Mcp-Session-Id`. Each request is independent.

## Tools

| Tool | Required permission | Roles | Behavior |
| --- | --- | --- | --- |
| `liveforge_list_streams` | `streams:read` | viewer, operator, admin | List active streams with state, codecs, subscribers, GOP summary, and live bitrate/FPS. Optional `query` substring and `limit` (default 50, maximum 200). |
| `liveforge_get_stream` | `streams:read` | viewer, operator, admin | Return one stream's detailed state. A missing key is a tool error. |
| `liveforge_server_info` | `server:read` | viewer, operator, admin | Return version, uptime, modules, endpoints, and capability flags. |
| `liveforge_kick_publisher` | `streams:kick` | operator, admin | Disconnect the current publisher. The stream key remains available for a replacement. Writes an audit entry with action `streams:kick`. |
| `liveforge_get_transcript` | `streams:read` | viewer, operator, admin | Return the rolling per-stream transcript with optional text and media-time filters. Registered only when the transcript module is enabled. |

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
| `liveforge_start_analysis_session` | `analyze:write` | operator, admin | Start a manual analysis session for a publishing stream. Fails when the stream is missing, not publishing, already analyzed, or the tenant quota is exhausted. |
| `liveforge_stop_analysis_session` | `analyze:write` | operator, admin | Stop one analysis session by session ID. |
| `liveforge_review_moderation_hit` | `moderation:review` | operator, admin | Move a hit through the review queue. The authenticated principal is recorded as the reviewer; reopening clears review fields, and resolving without a note keeps an earlier note. |
| `liveforge_dial_voice_call` | `voiceai:call` | operator, admin | Start an outbound SIP call and attach a voice bridge. Omit `stream_key` to generate one from the outbound prefix. Requires `confirm: true`; the target must match `voiceai.outbound.allowlist` and the outbound rate limit and tenant quota still apply. |
| `liveforge_hangup_voice_call` | `voiceai:call` | operator, admin | Hang up an active voice call by call ID. Requires `confirm: true`. |

The tool list is built from the authenticated principal. A viewer never sees mutating tools, and a disabled module contributes no tools at all.

## Raw HTTP Example

MCP responses may use `application/json` or `text/event-stream`; send both in `Accept`. The sequence below is stateless: no session ID is needed.

```bash
export LIVEFORGE_API_TOKEN='viewer-or-operator-token'

curl -sS http://127.0.0.1:8090/mcp \
  -H "Authorization: Bearer $LIVEFORGE_API_TOKEN" \
  -H "Content-Type: application/json" \
  -H "Accept: application/json, text/event-stream" \
  -d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"curl","version":"1"}}}'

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
```

## Agent Client Configuration

Point the client at `http://HOST:8090/mcp` with an `Authorization: Bearer <token>` header. Client configuration syntax differs; use the client's remote HTTP MCP server settings and keep the token in an environment variable rather than in the repository.

## Authorization And Audit

- `/mcp` uses the same authentication as `/api/v1/*`. Unauthenticated requests return `401` and are audited.
- Tool authorization uses the existing viewer/operator/admin roles and permissions.
- Mutating tools record their permission (`streams:kick`, `analyze:write`, `moderation:review`, or `voiceai:call`) in the bounded audit store with the principal, role, resource, result, and remote address. A call rejected before execution (for example a voice tool without `confirm: true`) returns a tool error and is not audited as an executed action.
- The submitter identity for `liveforge_review_moderation_hit` is the authenticated token name, matching `POST /api/v1/moderation/reviews/{hit_id}`.
- The endpoint obeys the API listener's rate limiting and TLS settings.

## Verification

```bash
CGO_ENABLED=0 go test ./module/api -run 'TestMCP' -count=1
```

## Limitations

- Stateless Streamable HTTP only. Server-initiated notifications and GET streams are not used.
- Tools return management metadata. Media bytes never travel over MCP; use the capture content endpoint or the media protocols for pixels and audio.
- Optional module tools appear and disappear with module registration; there is no runtime tool registry beyond the loaded modules.
- MCP tool calls do not replace the REST API, Console, or OpenAPI contract.

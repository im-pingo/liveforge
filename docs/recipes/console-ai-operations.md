# Console AI Operations Workspace

AI Operations is a main navigation tab of the authenticated console document (the `AI` group between Workspace and Operations, `tab-ai` / `view-ai`). It is part of the canonical eight-tab view contract (Streams, GB28181, AI Operations, Config, Cluster, SIP Calls, Storage, and Security; Recent Audit is a surface inside Security, not a separate tab). `GET /console/ai` still opens the same console document with the AI tab selected.

The tab opens with a read-only operations overview (live streams, live and unique viewers, QoE, AI events, quota rejections, and AI billable usage) and brings the AI module control planes into one view: moderation review with capture evidence, transcript live view and cross-stream search, automatic highlights, analysis sessions, voice AI calls, viewer chat, tenant quotas, and privacy consent. It talks only to the existing management APIs, so every action is subject to the same RBAC permissions, audit logging, and module availability as the REST endpoints.

## Access And Login

- Unauthenticated `GET /console/ai` redirects to `/console/login?redirect=%2Fconsole%2Fai`.
- A successful login with `redirect=/console/ai` returns to `/console/ai`; any other return target falls back to `/console`.
- The topbar `AI Operations` button switches to the AI tab in place (it falls back to navigating to `/console/ai` when the tab is not present, such as from `/console/publish`).
- The AI tab uses the shared active-view polling: polling starts when the tab becomes active and stops when another tab is selected, the browser tab is hidden, or the console session expires.

The checked-in sample configuration is for local development only: it disables TLS and authentication and uses the console credentials `admin/admin`. Never expose it publicly unchanged.

## Panels, Endpoints, And Permissions

| Panel | Request | Permission |
| --- | --- | --- |
| Operations overview: streams | `GET /api/v1/streams` | `streams:read` |
| Operations overview: QoE | `GET /api/v1/qoe/summary?window=15m` | `server:read` |
| Operations overview: AI events | `GET /api/v1/events/timeline?limit=500` | `server:read` |
| Operations overview: usage and rejects | `GET /api/v1/quota/status` | `server:read` |
| Moderation status | `GET /api/v1/moderation/status` | `server:read` |
| Review queue | `GET /api/v1/moderation/reviews?status=open&stream_key=&limit=100` | `server:read` |
| Review a hit | `POST /api/v1/moderation/reviews/{hit_id}` | `moderation:review` |
| Manually mute, cut, or slate | `POST /api/v1/moderation/actions` | `moderation:review` |
| Erase a hit | `DELETE /api/v1/moderation/reviews/{hit_id}` | `moderation:review` |
| Snapshot from a hit | `POST /api/v1/captures/snapshot/{stream_key}` | `streams:read` |
| Clip from a hit | `POST /api/v1/captures/clips/{stream_key}` | `streams:read` |
| Recent captures | `GET /api/v1/captures?limit=20` | `streams:read` |
| Capture content | `GET /api/v1/captures/{capture_id}/content` | `streams:read` |
| Transcript status | `GET /api/v1/transcripts/status` | `server:read` |
| Transcript live view | `GET /api/v1/transcripts/{stream_key}?limit=100` | `streams:read` |
| Transcript search | `GET /api/v1/transcripts/search?q=&limit=50` | `streams:read` |
| Highlight status | `GET /api/v1/highlights/status` | `server:read` |
| Highlight list | `GET /api/v1/highlights?stream_key=&state=&limit=20` | `streams:read` |
| Highlight clip content | `GET /api/v1/captures/{capture_id}/content` | `streams:read` |
| Analysis status | `GET /api/v1/analyze/status` | authenticated management access |
| Analysis sessions | `GET /api/v1/analyze/sessions` | `server:read` |
| Start analysis session | `POST /api/v1/analyze/sessions` | `analyze:write` |
| Stop analysis session | `DELETE /api/v1/analyze/sessions/{session_id}` | `analyze:write` |
| Voice AI status | `GET /api/v1/voiceai/status` | `server:read` |
| Voice AI calls | `GET /api/v1/voiceai/calls` | `server:read` |
| Dial outbound call | `POST /api/v1/voiceai/calls` | `voiceai:call` |
| Hang up voice call | `DELETE /api/v1/voiceai/calls/{call_id}` | `voiceai:call` |
| Chat status | `GET /api/v1/chat/status` | `server:read` |
| Chat room | `GET /api/v1/chat/streams/{stream_key}?limit=100` | `streams:read` |
| Post bot or system message | `POST /api/v1/chat/streams/{stream_key}` | `chat:write` |
| Delete chat message | `DELETE /api/v1/chat/messages/{message_id}` | `chat:moderate` |
| Pin product card | `PUT /api/v1/chat/products/{stream_key}` | `chat:write` |
| Clear product card | `DELETE /api/v1/chat/products/{stream_key}` | `chat:write` |
| Quota status | `GET /api/v1/quota/status` | `server:read` |
| Privacy status | `GET /api/v1/privacy/status` | `server:read` |
| Stored consent list | `GET /api/v1/privacy/consent` | `privacy:manage` |
| Load consent record | `GET /api/v1/privacy/consent/{stream_key}` | `streams:read` |
| Save consent record | `PUT /api/v1/privacy/consent/{stream_key}` | `privacy:manage` |
| Withdraw or erase consent | `DELETE /api/v1/privacy/consent/{stream_key}` (`?erase=true` erases) | `privacy:manage` |
| Erase all consent | `DELETE /api/v1/privacy/consent?confirm=erase_all` | `privacy:manage` |

All controls call the same-origin console session endpoint through the shared `apiFetch` helper; no bearer token is persisted in browser storage. A `401` expires the console session, stops AI polling, and shows the resume banner.

### Viewer vs operator

Viewers can read the operations overview, every status panel, list moderation hits, view captures and transcript segments, search transcripts, list highlights, list analysis sessions and voice calls, and load one consent record. The highlight and transcript search panels have no operator-only controls. Operator controls (`Start session`, `Dial outbound call`, `Save consent`, `Erase all consent records`) carry `data-permission="operator"` and disabled state for viewers, and the row actions shown below are not rendered for them:

- Moderation rows: `Acknowledge`, `Resolve`, `Reopen`, `Mute`, `Cut`, `Slate`, `Snapshot`, `Clip`, `Erase`.
- Analysis sessions: `Stop` for sessions that are not `stopped`, `completed`, or `expired`.
- Voice calls: `Hang up` when a `call_id` is present.
- Viewer chat: `Post message`, `Pin product`, `Unpin product`, and the per-message `Delete` action.
- Stored consent rows: `Withdraw` and `Erase`.

The stored consent list requires `privacy:manage`, so viewers do not request it; the table shows `Operator role required to list consent decisions` instead.

## Panel Behavior

### Operations overview

- The overview section (`#ai-ops-section`) is rendered at the top of the AI workspace and refreshes with the rest of the workspace every 3 seconds while visible. It is read-only for every role, including viewers.
- Stat cards show live streams (`state` is `publishing` from `GET /api/v1/streams`), live viewers (sum of `active_sessions` in the 15-minute QoE summary), unique viewers (sum of `unique_viewers`), weighted rebuffer ratio (`rebuffer_ms_total / (watch_ms_total + rebuffer_ms_total)`), average startup (`startup_ms_total / startup_samples`, or `-` without samples), and AI events in the last hour (timeline entries whose `time` is within the last hour).
- Fields show the QoE window (`last 15m`), first-frame rate (`first_frames / sessions`), playback `errors / stall_count`, accepted QoE reports (`total_reports`), streams with QoE data, quota rejections (sum of the tenant rejected counters for publishers, subscribers, analyze, voice, capture, and restream), AI billable usage (`analyze <bytes> · voice <seconds> s · capture <bytes>`), and the last-hour event mix (for example `on_analysis 2, on_alarm 1`, or `-` when empty).
- The **Stream QoE (last 15 minutes)** table lists the top 10 streams by live viewers with tenant, active/unique viewers, first-frame rate, average startup, rebuffer ratio, and errors/stalls; stream names fall back to the stream key. The **AI usage and quota rejects by tenant** table lists each quota tenant with analyze bytes, voice seconds, capture bytes, and rejection totals. Both tables show an empty state when there is no data.
- There is no price model in the repository, so the overview shows billable usage units (the cost drivers enforced by tenant quotas) rather than currency. See [observability.md](observability.md) for the Prometheus series and Grafana assets that expose the same data.

### Moderation review queue and captures

- The status filter defaults to `open`; choices are `open`, `acknowledged`, `resolved`, and `all`. An optional stream key narrows the request, and an optional reviewer note is sent with status changes.
- Each row renders time, stream, rule, evidence (text, label, event type, confidence, policy, kicked/applied flags), action, status, reviewer/note, and actions.
- Evidence also shows an inline thumbnail of the newest `ready` snapshot for the stream (from `GET /api/v1/captures?limit=20`), linked to its authenticated content endpoint; the fetch is non-fatal, so moderation still renders when capture is disabled.
- `Mute`, `Cut`, and `Slate` confirm first and then call `POST /api/v1/moderation/actions` with the hit ID. Mute and cut use a five-second `duration_ms`; slate omits `duration_ms` and lets the server use the hit policy (or request `slate_stream`). A successful action toasts the applied outcome and refreshes both the review queue and captures. Errors use the shared management error banner; `404` means the hit is no longer retained and `409` means the stream stopped publishing or the slate is not ready.
- `Snapshot` requests a JPEG snapshot of the hit's stream through the capture API (`POST /api/v1/captures/snapshot/{stream_key}`). `Clip` sends the hit's `window_start_ms`/`window_end_ms` as `from`/`to` when they form a positive media DTS window; otherwise it requests `{"duration_seconds":10}`. Both refresh the recent-captures table.
- `Erase` is a permanent delete of the retained hit and its evidence and is guarded by a confirmation dialog; `Acknowledge` and `Resolve` are reversible through `Reopen`.
- Recent captures list the newest 20 artifacts. A `ready` artifact exposes `Open image` or `Open clip` linking to its authenticated content endpoint; a failed artifact shows its bounded error.

### Transcript live view

- The status cards show whether transcripts are enabled, stream and segment counts, accepted/dropped counters, and whether segments come from analysis events or API ingest.
- Enter a stream key and submit `Show transcript` to fetch the latest 100 segments `(Start, End, Speaker, Text, Language, Confidence, Source)`.
- With `Follow live` checked, the selected stream's transcript is re-fetched on every poll. Unchecked, the visible transcript stays fixed until the next manual submit.
- When the server truncates a response, the note shows `Showing N of M segments for {stream_key}.`

### Transcript search

- Enter a search term and submit `Search transcripts` to query `GET /api/v1/transcripts/search?q=<term>&limit=50`. The search is a case-insensitive substring match across every retained stream transcript.
- Results list stream, start, end, speaker, text, and language, newest first. The note shows `Showing N of M matches for "{query}".` when the server truncated the result set, and the empty state prompts for a search term before any query has run.
- Search runs only on submit, not on the 3-second poll, so the result list stays stable while reading.

### Automatic highlights

- Status cards show triggered count, ready/failed counts, queued/active jobs, and skipped/dropped triggers; fields show whether the module is enabled, its trigger events, the clip mode (`DVR rewind with live fallback` or `Live clip`), and the stream pattern.
- The filter form sends `stream_key` (exact) and `state` (`pending`, `ready`, `failed`) with `limit=20` to `GET /api/v1/highlights`. Rows show created time, stream, trigger, event type/label, text, the requested window, state, and the clip link.
- A `ready` highlight exposes an `Open clip` link to its authenticated capture content (`content_path`); a `failed` highlight shows its bounded error. Highlights refresh on every poll, on `Load highlights`, and on filter submit.
- `503` from the status or list request means the module is disabled or unavailable; the panel shows the error banner and the empty state.

### Analysis sessions

- Status cards show active sessions, jobs sent/failed, events emitted, and consent/quota skips. Backend names from `analyze.backends` populate the backend input suggestions.
- `Start session` posts `stream_key`, optional `backend`, track selectors derived from the mode (`video`, `audio`, `both`, or backend default), and `duration_ms` when a positive duration in seconds is entered. A session that would exceed `analyze.max_sessions_per_stream` returns `409`, denied consent returns `403`, and exhausted quota returns `429`.
- Sessions show session ID, stream, backend, trigger, mode, state, window counters, event count, start/expiry times, and a `Stop` action that calls `DELETE /api/v1/analyze/sessions/{session_id}` after confirmation.

### Voice AI calls

- Status cards show active calls, frames sent, barge-ins/clears, and reconnects; fields show whether the bridge is enabled, its credential-redacted endpoint, protocol/sample rate, and outbound dialing state.
- `Dial outbound call` sends `{target, stream_key}` to `POST /api/v1/voiceai/calls`. Targets must match `voiceai.outbound.allowlist` (`403` otherwise), and accepted dials are rate-limited (`429`).
- Calls list stream, call ID, direction, state, start time, reconnects, frames sent, and a `Hang up` action guarded by confirmation.

### Viewer chat

- Status cards show rooms/viewers, accepted/rejected messages, blocked/redacted messages, and bot messages/deleted messages. Fields show whether the `chat` module is enabled, the access mode (`open` or `signed`), whether the external moderation webhook is configured, and the stream pattern. A `last_error` appears as a warning note under the cards.
- `Load room` reads `GET /api/v1/chat/streams/{stream_key}?limit=100` and fills the room fields (viewers, likes, pinned product title and price) and the message table with time, kind (`chat`, `bot`, `system`), name, text, and a `Delete` action for each message.
- `Post as bot or system` sends `{kind, name?, text}` to `POST /api/v1/chat/streams/{stream_key}`; the message is broadcast to connected viewers immediately and does not emit `on_chat_message`. `Pin product` sends `{title, price, url, image_url}` to `PUT /api/v1/chat/products/{stream_key}`, and `Unpin product` calls `DELETE` on the same path. Both broadcast a `product` frame to viewers.
- `Delete` calls `DELETE /api/v1/chat/messages/{message_id}` and broadcasts a `delete` frame; the deletion is recorded in the audit log.
- When the module is disabled, the status endpoint fails and the panel renders the error in the workspace banner; enable `chat` and reload the runtime configuration to restore the panel.

### Tenant quotas

- Status fields show quota enforcement, rolling cost window, and global rejection totals.
- The table shows one row per tenant: pattern, live usage against each concurrent or byte limit (`used / max` or `used / unlimited`), analyze bytes, voice seconds, and admitted/rejected counters.

### Privacy consent

- Status cards show stored consent record count, default decision, redaction state, and built-in plus custom pattern counts.
- The form loads `GET /api/v1/privacy/consent/{stream_key}` into the record preview and edits `status` (`granted` or `denied`), optional comma-separated purposes (`analyze`, `transcript`, `recording`), and a bounded note. `Save consent` sends `PUT`; an empty purposes list grants or denies all purposes as defined by the privacy module.
- Stored decisions show stream, status, purposes, update time, principal, note, and `Withdraw`/`Erase` actions. `Withdraw` deletes the explicit record so the stream follows `privacy.consent.default` again; `Erase` deletes it with `?erase=true`, including persisted storage when `privacy.consent.persist` is enabled. `Erase all consent records` calls `DELETE /api/v1/privacy/consent?confirm=erase_all`. All three ask for confirmation first.

## Refresh And Error Handling

- The workspace refreshes every panel on entry, on `Refresh all`, and every 3 seconds while visible. Each refresh first reads `GET /api/v1/security/status` to update `console_role` and permission-aware control states, then fetches status and list endpoints in parallel.
- `Refresh all`, form submits, and row actions refresh only the affected panel; row action responses refresh that panel's list.
- Errors are shown in the workspace error banner and as per-action toasts. A `409` or `422` on a clip request means the stream is not publishing or the requested rewind window is not retained; use the live clip option or wait for the stream. A `503` means the module is disabled or a persistence write failed; inspect the module status `persist` object and `last_error`.
- Polling pauses with the browser tab and resumes when it becomes visible again; selecting another tab or stopping the active view aborts the in-flight workspace request.

## Diagnostics And Verification

Status endpoints used by the page are also the diagnostic surface:

```bash
curl -s -c /tmp/lf.cookies -X POST http://127.0.0.1:8090/console/login \
  -d 'username=admin&password=admin&redirect=/console/ai'
curl -s -b /tmp/lf.cookies http://127.0.0.1:8090/api/v1/streams
curl -s -b /tmp/lf.cookies 'http://127.0.0.1:8090/api/v1/qoe/summary?window=15m'
curl -s -b /tmp/lf.cookies 'http://127.0.0.1:8090/api/v1/events/timeline?limit=500'
curl -s -b /tmp/lf.cookies 'http://127.0.0.1:8090/api/v1/moderation/reviews?status=open&limit=100'
curl -s -b /tmp/lf.cookies -X POST http://127.0.0.1:8090/api/v1/moderation/reviews/hit_123 \
  -H 'Content-Type: application/json' -d '{"status":"acknowledged","note":"reviewed"}'
curl -s -b /tmp/lf.cookies -X POST http://127.0.0.1:8090/api/v1/captures/clips/live/test \
  -H 'Content-Type: application/json' -d '{"from":1000,"to":4000}'
curl -s -b /tmp/lf.cookies 'http://127.0.0.1:8090/api/v1/transcripts/live/test?limit=100'
curl -s -b /tmp/lf.cookies 'http://127.0.0.1:8090/api/v1/transcripts/search?q=budget&limit=50'
curl -s -b /tmp/lf.cookies http://127.0.0.1:8090/api/v1/highlights/status
curl -s -b /tmp/lf.cookies 'http://127.0.0.1:8090/api/v1/highlights?limit=20'
curl -s -b /tmp/lf.cookies http://127.0.0.1:8090/api/v1/chat/status
curl -s -b /tmp/lf.cookies 'http://127.0.0.1:8090/api/v1/chat/streams/live/test?limit=100'
curl -s -b /tmp/lf.cookies http://127.0.0.1:8090/api/v1/quota/status
```

Expected status codes: `200` for reads and reviews, `201` for an analysis session or outbound call, `202` for an asynchronous clip, `204`/`200` for stops and deletes, `400` for invalid input, `403` for a denied role, consent, or dial target, `404` for an unknown hit, session, call, or stream, `409` for a stream that is not publishing or DVR not enabled, `422` for unsupported conversion or an unretained rewind range, `429` for quota or capture capacity, and `503` when the module is unavailable or persistence fails.

When the metrics module is enabled, the same operations feed `liveforge_analyze_roundtrip_seconds`, `liveforge_voiceai_turn_seconds`, `liveforge_voiceai_bargein_seconds`, `liveforge_voiceai_asr_seconds`, and `liveforge_capture_snapshot_seconds`. See [AI latency metrics](ai-metrics.md).

## Recovery And Rollback

- `401` on any action: sign in again from the console login page and use `Resume` on the expired-session banner; the workspace reloads all panels.
- `403` on an operator action: the signed-in session is a viewer or the dial target/consent operation was denied. Sign in with an operator or admin account; do not work around it by exposing the management listener.
- Review state: `Acknowledge` and `Resolve` can be reversed with `Reopen`. `Erase` and the privacy erase actions are permanent; take an export first when retention is required (`GET /api/v1/moderation/export`, `GET /api/v1/privacy/consent`).
- Consent: `Withdraw` restores the configured default decision for that stream; saving a new record overrides the default again.
- If a module is disabled in configuration, its panel renders an unavailable/disabled status and write actions fail; enable the module and reload the runtime configuration to restore the controller.

Related recipes: [observability](observability.md), [analysis-driven moderation](moderation.md), [rolling transcripts](transcript.md), [automatic highlights](ai-highlights.md), [streaming analysis sessions](analyze-streaming.md), [voice AI bridge](voice-ai-bridge.md), [viewer chat](viewer-chat.md), [tenant quotas](tenant-quotas.md), [privacy controls](privacy-controls.md), [media capture](media-capture.md), [RBAC and audit](rbac-audit.md), and [AI data persistence](ai-data-persistence.md).

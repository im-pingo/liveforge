# Watch and Embed Pages, Official Player, SDKs, and QoE

The management listener (`api.listen`, default `:8090`) serves shareable `/watch/{stream_key}` and `/embed/{stream_key}` pages. Both load the official `liveforge-player.js` bundle from the same origin, try WebRTC (WHEP) first and fall back to HLS and HTTP-FLV, honor viewer tokens and AIGC labels, and report playback quality beacons to the server. The watch page also renders the viewer chat panel when the `chat` module is enabled for the stream; the embed page never includes chat. Go, Python, and JavaScript clients mirror the same management API.

Examples use the loopback management listener. The checked-in `configs/liveforge.yaml` disables authentication and TLS and uses `admin/admin`; never expose it publicly. Generate a safe starter config with `liveforge init` (see [cli-setup.md](cli-setup.md)).

## URLs and assets

| Surface | URL |
| --- | --- |
| Watch page | `http://127.0.0.1:8090/watch/live/demo` |
| Embed page (iframe) | `http://127.0.0.1:8090/embed/live/demo` |
| Official player | `http://127.0.0.1:8090/sdk/liveforge-player.js` |
| API client bundle | `http://127.0.0.1:8090/sdk/liveforge.js` |
| Vendored players | `http://127.0.0.1:8090/sdk/hls.min.js`, `http://127.0.0.1:8090/sdk/mpegts.min.js` |

`/sdk/` serves only those four embedded files (with `X-Content-Type-Options: nosniff`); any other name returns 404. The pages are served on the same listener as the management API and need no console session.

Stream keys keep slashes as path separators and each segment is URL-escaped (`live/a b` becomes `/watch/live/a%20b`). A key must be non-empty, at most 256 bytes, have no empty, `.` or `..` segments, and contain no whitespace or control characters; otherwise the page answers `400 invalid stream key`.

Both pages accept query parameters that override the embedded configuration: `token`, `layer` (`auto`, `high`, `low`, or a configured RID), and `protocol` (`webrtc`, `hls`, or `flv`).

## Viewer tokens

When subscribe authentication is enabled (`auth.enabled: true` with `auth.subscribe.mode: token` or `token+callback`), the pages mark the player `authRequired`. Mint a viewer token through the management API (`streams:read`):

```bash
curl -sS -X POST http://127.0.0.1:8090/api/v1/watch/tokens \
  -H 'Authorization: Bearer <admin-or-viewer-token>' \
  -H 'Content-Type: application/json' \
  -d '{"stream_key":"live/demo","ttl_seconds":3600}'
```

The response data contains `token`, `stream_key`, `action` (`subscribe`), `expires_at` (RFC 3339), and `expires_in` (seconds).

| Input | Rule |
| --- | --- |
| `stream_key` | Required; same rules as the page path |
| `ttl_seconds` | Optional; `0` or omitted uses 3600; otherwise 30..86400 |
| Body size | 4 KiB; larger bodies return 413 |

`409` is returned when `auth.enabled` is false, `auth.subscribe.mode` is not `token` or `token+callback`, or `auth.subscribe.token.secret` is empty. `400` covers invalid keys or TTLs.

The token is an HS256 JWT with `sub` set to the stream key and `action` set to `subscribe`, signed with `auth.subscribe.token.secret`; `liveforge token -c liveforge.yaml --action subscribe --stream live/demo --ttl 1h` produces an equivalent token offline. Pass it to the pages as `?token=`:

```text
http://127.0.0.1:8090/watch/live/demo?token=<viewer-token>
http://127.0.0.1:8090/embed/live/demo?token=<viewer-token>
```

The page hands the token to the player, which adds it to WHEP `POST /webrtc/whep/{stream_key}?token=...`, HLS playlist and segment requests, and HTTP-FLV requests. RTMP playback reads `?token=` from the stream name. Token-mode HTTP playback requires `?token=` on every playlist, segment, and init request, which the official player handles. When the page requires a token but none is supplied, the player shows `A viewer token is required for this stream. Add ?token=... to the page URL.` without trying any protocol.

Treat viewer tokens as short-lived credentials: query strings appear in browser history, proxy logs, and referrers, so avoid long TTLs in public pages.

## Player configuration

The `/watch` and `/embed` pages embed a JSON object in `<script id="liveforge-player-config" type="application/json">`, merge the query overrides, and call `LiveForgePlayer.create(document.getElementById("liveforge-player"), config)`. The embedded config carries `streamKey`, `mode`, `endpoints` and `endpointSchemes` for `http` and `webrtc` (from `/api/v1/server/info`, with wildcard bind hosts replaced by the page hostname), `authRequired`, `qoeEndpoint` (`/api/v1/qoe`), `simulcastLayers` when the stream has an active WHIP RID simulcast family, and `aigc` when the stream declares or received AIGC metadata.

To build a custom page, load the bundle and create a player directly:

```html
<div id="player" style="width:640px;height:360px"></div>
<script src="http://127.0.0.1:8090/sdk/hls.min.js"></script>
<script src="http://127.0.0.1:8090/sdk/mpegts.min.js"></script>
<script src="http://127.0.0.1:8090/sdk/liveforge-player.js"></script>
<script>
  var player = LiveForgePlayer.create(document.getElementById("player"), {
    streamKey: "live/demo",
    httpBase: "http://127.0.0.1:8080",
    webrtcBase: "http://127.0.0.1:8443",
    layer: "auto",
    qoe: true
  });
</script>
```

| Option | Default | Meaning |
| --- | --- | --- |
| `streamKey` | required | Stream key to play |
| `mode` | `watch` | `watch` or `embed` styling |
| `endpoints`, `endpointSchemes` | none | `http` and `webrtc` listener maps as reported by `/api/v1/server/info` |
| `httpBase`, `webrtcBase` | derived | Explicit media bases that override `endpoints` |
| `token` | empty | Viewer token added to WHEP, HLS, and FLV requests |
| `protocols` | `["webrtc","hls","flv"]` | Fallback order |
| `protocol` | empty | Force one protocol instead of falling back |
| `layer` | `auto` | WHEP simulcast layer: `auto`, `high`, `low`, or a RID |
| `simulcastLayers` | empty | RIDs that enable the layer selector; changing it reconnects over WebRTC |
| `authRequired` | `false` | Stop with the token-required message when `token` is empty |
| `aigc` | none | `AIGCState` shown immediately as the AIGC badge, with the `disclosure` text on a second line when present |
| `qoe` | `true` | Set `false` to disable quality beacons |
| `qoeEndpoint` | `/api/v1/qoe` | Beacon URL |
| `muted` | `true` | Start muted so browser autoplay policies allow playback |
| `autoPlay` | `true` | Start playback in the constructor |

The player tries WebRTC (WHEP with `mode=live`), then HLS (hls.js, or native HLS where supported), then HTTP-FLV (mpegts.js). Each attempt has a 15-second timeout. A WHEP offer requests video and audio; when the server answers `415` because the source audio codec cannot be offered, the player retries without audio. HLS playlist parsing also refreshes the AIGC badge from `EXT-X-SESSION-DATA` and `EXT-X-DATERANGE` (`com.liveforge.aigc.*`) entries, including `format`, `template`, `disclosure`, and the `gb45438.*` fields; the disclosure text is shown beneath the label when the declaration or inbound metadata carries one.

The built-in controls expose Play/Pause, Mute/Unmute, the simulcast layer selector, subtitle and audio track selectors when the browser or hls.js exposes tracks, an error overlay with Retry, and the active protocol badge. The returned player has `retry()` and `destroy()`. Utility exports are `LiveForgePlayer.version`, `create`, `withToken`, `parseAIGCMetadata`, `aigcFromState`, `streamKeyPath`, `resolveAuthority`, `buildBase`, and `Player`.

## Viewer chat panel

When the `chat` module is enabled and the stream key matches `chat.stream_pattern`, the `/watch` page renders a chat panel below the player that talks to `GET /chat/{stream_key}` over WebSocket through `LiveForge.chat` from `/sdk/liveforge.js`. The embed page never shows chat; embedding a player inside another page keeps the host page free to use its own chat UI. See [viewer-chat.md](viewer-chat.md) for the full frame contract, moderation pipeline, and management API.

| Query parameter | Meaning |
| --- | --- |
| `chat_token` | Viewer chat token (HS256 JWT with action `chat`) minted through `POST /api/v1/chat/tokens`. Required when `chat.access: signed`; optional in open mode. |
| `name` | Display name prefilled in the name field. The page also remembers the last name in `localStorage` under `liveforge.chat.name`. |

```text
http://127.0.0.1:8090/watch/live/demo?chat_token=<chat-token>&name=viewer
```

The panel shows the viewer count, a like button with the running total, the pinned product card, the message history, a status line, and a form with a name field and message box. In `signed` mode, a watch page opened without `chat_token` shows `Chat needs an invitation link with a chat_token.` and does not connect; in `open` mode anyone can join. The client reconnects with exponential backoff capped at 30 seconds, restores history from the welcome frame, and sends like counts through the per-room token bucket. To add a custom chat UI, call the same SDK entry point:

```javascript
const chat = LiveForge.chat({
  baseUrl: "http://127.0.0.1:8090",
  streamKey: "live/demo",
  token: "<chat-token>", // omit in open mode
  name: "viewer",
  onWelcome: (frame) => { chat.viewers = frame.viewers; chat.likes = frame.likes; },
  onMessage: (message) => console.log(message.name, message.text),
  onDelete: (id) => console.log("deleted", id),
  onProduct: (product) => console.log("product", product),
  onLikes: (total) => console.log("likes", total),
  onError: (err) => console.warn(err.message),
  onClose: (event) => console.log("closed", event.code),
});
chat.send("hello");
chat.like(1);
```

## QoE beacons

The player posts JSON beacons to the public `POST /api/v1/qoe` endpoint (no management credential; bodies over 4 KiB return 413):

| Event | When sent | Additional fields |
| --- | --- | --- |
| `start` | First playback attempt | `protocol` |
| `first_frame` | First playing event | `startup_ms` |
| `rebuffer` | Playback resumes after waiting | `rebuffer_ms`, `stall_count` |
| `error` | Every protocol attempt failed | `error` |
| `ended` | `destroy()` or page `pagehide` | `watched_ms` |
| `sample` | Every 10 seconds while playing | `latency_ms`, `watched_ms`, `resolution` |

Every beacon carries `stream_key`, `session_id`, `protocol`, and `event`. The server validates the stream key, requires a whitespace-free `session_id` of at most 128 bytes, accepts lowercase protocols (`[a-z0-9_.-]`, at most 32 bytes, defaulting to `unknown`), and bounds metric values to 0..86400000 milliseconds. A session id cannot switch to another stream key after its first report. The first `first_frame` per session records startup; `startup_ms` of 0 falls back to the session age. Rebuffers accumulate `rebuffer_ms` and stall counts (0 counts as 1), `error` events increment the error count, and `sample`/`ended` keep the latest latency and watched time. Unknown JSON fields are ignored.

```bash
curl -sS -X POST http://127.0.0.1:8090/api/v1/qoe \
  -H 'Content-Type: application/json' \
  -d '{"stream_key":"live/demo","session_id":"demo-1","protocol":"hls","event":"first_frame","startup_ms":650}'
# {"code":0,"message":"ok","data":{"accepted":true}}
```

### CMCD

In addition to JSON beacons, authorized HTTP streaming requests can carry Common Media Client Data (CTA-5004) in the `CMCD` query parameter or the `CMCD`, `CMCD-Object`, `CMCD-Request`, `CMCD-Session`, and `CMCD-Status` headers on HLS, LL-HLS, DASH, fMP4, HTTP-FLV, and HTTP-TS requests. The official player sets hls.js `cmcd: {sessionId, contentId}` so hls.js attaches the data to its own playlist and segment requests. `sid` is required (same whitespace-free, at most 128-byte rule and shared session namespace as JSON beacons), `sf` maps to the session protocol (`h` → `hls`, `d` → `dash`, `s` → `smooth`, otherwise `cmcd`), `bl` contributes buffer-length samples, `mtp` contributes throughput samples, and `bs` counts a stall. Each accepted request counts as one report and one CMCD report. Requests without CMCD, or that fail subscribe authorization, are ignored. See [observability.md](observability.md#cmcd) for the full key table.

### Summary query

`GET /api/v1/qoe/summary` (`server:read`) returns aggregates sorted by stream key. Without time parameters it returns lifetime aggregates; with a time range it aggregates minute buckets retained for six hours (`core.QoERetention`). Reports are folded into the bucket of their arrival minute.

| Parameter | Rule |
| --- | --- |
| `window` | Positive Go duration (for example `15m`, `1h`) up to `6h`. Cannot be combined with `from` or `to`. |
| `from` | RFC 3339 start timestamp; `to` defaults to now. |
| `to` | Optional RFC 3339 end timestamp; requires `from`, must not be before `from`, and the span must not exceed `6h`. |
| `stream_key` | Exact stream key filter. |
| `tenant` | Exact quota tenant filter (`default` when no tenant matches). |

Invalid time parameters return `400`. Ranged responses include `from` and `to`; lifetime responses omit them. `total_reports` sums reports in the returned range (lifetime reports when no range is given).

```bash
curl -sS 'http://127.0.0.1:8090/api/v1/qoe/summary?stream_key=live/demo' \
  -H 'Authorization: Bearer <admin-or-viewer-token>'
curl -sS 'http://127.0.0.1:8090/api/v1/qoe/summary?window=15m&tenant=default' \
  -H 'Authorization: Bearer <admin-or-viewer-token>'
```

Each stream summary reports `stream_key`, `tenant`, `reports`, `cmcd_reports`, `sessions`, `unique_viewers`, `active_sessions` (sessions that have not sent `ended` and last reported within 60 seconds before the range end), `first_frames`, `first_frame_rate`, `startup_samples`, `startup_ms_total`, `startup_ms_avg`, `rebuffer_ms_total`, `stall_count`, `rebuffer_ratio` (`rebuffer_ms / (watched_ms + rebuffer_ms)`, rounded to one decimal), `errors`, `latency_samples`, `latency_ms_total`, `latency_ms_avg`, `watch_ms_total`, `buffer_ms_avg`, `throughput_kbps_avg`, `protocols`, and `last_update`.

The store is in memory and resets on restart. It retains at most 512 streams and 2048 sessions; the least recently updated session is evicted first while its stream totals are kept. A report for a new stream beyond the stream limit returns `429`, and beacon validation errors return `400`.

Prometheus QoE series, Grafana assets, OTel traces, structured logs, and the console operations overview are covered in [observability.md](observability.md).

## SDK clients

All three clients call the same management API, mint viewer tokens and chat tokens, build watch/embed/chat URLs, post chat bot messages, report and read QoE, and verify webhook signatures.

| Language | Location | Highlights |
| --- | --- | --- |
| Go | `sdk/go/liveforge` | `NewClient(baseURL)`, `WithToken`, `Health`, `ServerInfo`, `ListStreams`, `GetStream`, `CreateWatchToken`, `CreateChatToken`, `PostChatMessage`, `ReportQoE`, `QoESummary`, `WatchURL`, `EmbedURL`, `VerifyWebhookSignature` |
| Python | `sdk/python` | Standard library only; `Client(base_url, token=...)` with `health`, `server_info`, `list_streams`, `get_stream`, `create_watch_token`, `create_chat_token`, `post_chat_message`, `report_qoe`, `qoe_summary`, `watch_url`, `embed_url`; module functions `verify_webhook`, `watch_url`, `embed_url`, `stream_key_path` |
| JavaScript | `sdk/liveforge.js` (served at `/sdk/liveforge.js`) | UMD global `LiveForge`: `client({baseUrl, token})` with chat helpers `createChatToken`, `postChatMessage`, and `chatURL`, `LiveForge.chat({baseUrl, streamKey, token, name, ...})` for viewer chat, `publish({streamKey, ...})` for WHIP camera publishing, `verifyWebhook(secret, body, signature)`, `streamKeyPath` |

```go
client := liveforge.NewClient("http://127.0.0.1:8090").WithToken("<admin-or-viewer-token>")
token, err := client.CreateWatchToken(ctx, "live/demo", 3600)
if err != nil {
    log.Fatal(err)
}
fmt.Println(client.WatchURL("live/demo", liveforge.PlaybackOptions{Token: token.Token}))
fmt.Println(client.EmbedURL("live/demo", liveforge.PlaybackOptions{Token: token.Token}))
```

```python
from liveforge import Client

client = Client("http://127.0.0.1:8090", token="<admin-or-viewer-token>")
token = client.create_watch_token("live/demo", ttl_seconds=3600)
print(client.watch_url("live/demo", token=token["token"]))
print(client.embed_url("live/demo", token=token["token"]))
```

```javascript
const lf = LiveForge.client({ baseUrl: "http://127.0.0.1:8090", token: "<admin-or-viewer-token>" });
const minted = await lf.createWatchToken("live/demo", { ttlSeconds: 3600 });
console.log(lf.watchURL("live/demo", { token: minted.token }));
console.log(lf.embedURL("live/demo", { token: minted.token }));
```

Webhook notifications carry `X-Signature: <hex HMAC-SHA256 of the raw body using the endpoint secret>`. The Go client exposes `liveforge.VerifyWebhookSignature(secret, body, signature)`, Python exposes `liveforge.verify_webhook(secret, body, signature)`, and the JavaScript bundle exposes `await LiveForge.verifyWebhook(secret, body, signature)`; all compare the decoded HMAC with a constant-time comparison and accept upper- or lowercase hex.

## Console share dialog

In the console Streams view, the `Share` action on any row opens a dialog with the watch page URL and a ready-to-paste iframe embed code. `Generate viewer token` requests a one-hour token from `POST /api/v1/watch/tokens` and appends `?token=` to both fields. When viewer-token auth is not configured, the dialog keeps the plain URLs and explains which `auth.subscribe` settings are required.

## Verification

```bash
go test ./module/api/ -run 'Watch|QoE|Share|Simulcast|StreamKey|PlayerPage|SDK|Embed' -count=1
go test ./sdk/go/liveforge/ -count=1
(cd sdk/python && python3 -m unittest discover -s tests -t .)
```

The Go and Python clients are tested against local `httptest`/`http.server` fixtures rather than a running server.

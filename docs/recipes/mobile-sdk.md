# Mobile SDK and Native Client Integration

LiveForge ships no native mobile SDK packages. The official client is the web bundle `liveforge-player.js` served from `/sdk/`, and the `/watch/{stream_key}` and `/embed/{stream_key}` pages drive it. Native iOS and Android apps integrate today through a WebView, through the standard playback outputs (HLS, LL-HLS, DASH, HTTP-FLV, and WHEP), and through the chat and QoE endpoints. Native wrapper packages around HLS/LL-HLS, WHEP, and HTTP-FLV playback are listed as planned in [ROADMAP.md](../../ROADMAP.md); this guide records the contracts such a wrapper, or an in-house app, implements.

Examples use the loopback listeners. The checked-in `configs/liveforge.yaml` disables authentication and TLS and uses `admin/admin`; never expose it publicly. Generate a safe starter config with `liveforge init` (see [cli-setup.md](cli-setup.md)).

## Integration options

| Approach | Transport | What you get |
| --- | --- | --- |
| WebView | `/watch/{stream_key}` or `/embed/{stream_key}` | The official player with WebRTC, HLS, and HTTP-FLV fallback, viewer tokens, the AIGC badge, QoE beacons, and the chat panel on `/watch` only |
| Native HLS or LL-HLS | `GET /{app}/{key}.m3u8` | Platform playback, subtitles, and low-latency parts |
| Native DASH | `GET /{app}/{key}.mpd` | A standard MPEG-DASH manifest |
| Native HTTP-FLV | `GET /{app}/{key}.flv` | Low-latency playback over HTTP; needs a third-party FLV player |
| Native WHEP | `POST /webrtc/whep/{stream_key}?mode=live` | WebRTC playback with simulcast layer selection; needs a WebRTC stack |
| Chat and QoE | `GET /chat/{stream_key}`, `POST /api/v1/qoe` | Viewer chat over WebSocket and playback quality reporting |

The embed page never includes chat. The watch page renders chat when the `chat` module is enabled and the stream key matches `chat.stream_pattern`. Both pages accept the same query overrides: `token`, `layer` (`auto`, `high`, `low`, or a configured RID), and `protocol` (`webrtc`, `hls`, or `flv`).

## WebView embedding

Load the management listener URL in the WebView:

```text
https://<management-host>/embed/live/demo?token=<viewer-token>
https://<management-host>/watch/live/demo?token=<viewer-token>&chat_token=<chat-token>
```

- Load the page from the management listener, or from a page the server serves. The page loads `liveforge-player.js`, `hls.min.js`, and `mpegts.min.js` from `/sdk/` on the same origin; `/sdk/` serves only those embedded files and answers `404` for any other name.
- When subscribe authentication is enabled, pass the viewer token as `token`. The player adds it to WHEP, HLS, and HTTP-FLV requests. Without a token the page shows `A viewer token is required for this stream. Add ?token=... to the page URL.` and does not try any protocol.
- `protocol=webrtc|hls|flv` forces one protocol instead of the fallback order; `layer=low|high|<RID>` selects the WHEP simulcast layer.
- `/watch` accepts `chat_token` and `name` for the chat panel; `/embed` never includes chat.
- The player starts muted so platform autoplay policies allow playback, reports QoE beacons to `/api/v1/qoe`, and shows an AIGC badge when the stream declares AI-generated content.
- WebView WebRTC playback depends on the platform WebView's WebRTC support. When WHEP is unavailable the official player falls back to HLS and then HTTP-FLV, with a 15-second timeout per attempt.

## Endpoint discovery

`GET /api/v1/server/info` (permission `server:read`) returns `version`, `uptime_sec`, `modules`, `endpoints`, `endpoint_schemes`, and `capabilities`. `endpoints` maps `http`, `webrtc`, `rtmp`, `rtsp`, and `dvr` to the bound `host:port`; `endpoint_schemes` gives `http` or `https` for each. A wildcard bind host such as `0.0.0.0` or `::` is not reachable from a device: replace it with the host the app used to reach the management listener, as the `/watch` page does. Fetch these values from your backend rather than calling the management API with an admin token from the app.

## Stream keys and URL escaping

Stream keys keep slashes as path separators, and each segment is URL-escaped (`live/a b` becomes `/live/a%20b`). A key must be non-empty, at most 256 bytes, contain no empty, `.`, or `..` segment, and contain no whitespace or control characters; invalid keys are rejected with `400`. The same rules apply to page paths, playback paths, and token requests.

## Playback URLs

| Protocol | Request |
| --- | --- |
| HLS or LL-HLS | `GET http://<http-endpoint>/<stream_key>.m3u8`, for example `http://127.0.0.1:8080/live/demo.m3u8` |
| HLS master playlist | `GET /<stream_key>/master.m3u8` |
| DASH | `GET /<stream_key>.mpd` |
| HTTP-FLV | `GET /<stream_key>.flv` |
| HTTP-TS | `GET /<stream_key>.ts` |
| fMP4 | `GET /<stream_key>.mp4` |
| WHEP | `POST /webrtc/whep/<stream_key>?mode=live` on the WebRTC listener |

### HLS and LL-HLS

The `.m3u8` route serves HLS or LL-HLS according to the active module policy. Plain HLS needs no custom client code. LL-HLS uses `EXT-X-PART` parts, blocking playlist reload, `_HLS_msn`, and `_HLS_part`, so the native player must support LL-HLS. Configure it under `http_stream.llhls` (`part_duration`, `segment_duration`, `container: fmp4|ts`); an initial LL-HLS request waits for one complete segment within a `segment_duration + part_duration` budget bounded between 10 and 30 seconds, and returns `503` if the budget expires.

`/<stream_key>/master.m3u8` is a single-variant master playlist. When subtitles or dub audio renditions are enabled it adds the `EXT-X-MEDIA` entries that point at the subtitle and audio media playlists; see [hls-subtitles.md](hls-subtitles.md) and [dub-audio-renditions.md](dub-audio-renditions.md).

### WHEP

WHEP is implemented against the IETF draft `draft-ietf-wish-whep-05`; the full resource semantics are in [WebRTC WHIP and WHEP conformance](webrtc-whip-whep-conformance.md). A native WebRTC client performs the same HTTP exchange.

- Start: `POST /webrtc/whep/{stream_key}?mode=live` with `Content-Type: application/sdp` and an SDP offer. Offers over 1 MiB return `413`. Success is `201` with `Content-Type: application/sdp`, `Location: /webrtc/session/{resource}`, and a strong `ETag`. Use the `Location` value as returned: `{resource}` is 32 lowercase hex digits and cannot be derived from session or stream IDs.
- `mode=live` is the default and sends the cached GOP for immediate playback. `mode=realtime` skips the GOP cache and waits for the next live keyframe.
- Trickle ICE: `PATCH /webrtc/session/{resource}` with `Content-Type: application/trickle-ice-sdpfrag` and `If-Match: <etag>`. An entity-tag mismatch returns `412`, an ICE restart attempt `422`, an unknown session `404`, a body over 64 KiB `413`, and a malformed fragment `400`. The server waits up to 500 ms for ICE gathering before answering and does not send server candidates after the answer.
- Stop: `DELETE /webrtc/session/{resource}` closes the session and returns `200`. Feed diagnostics are at `GET /webrtc/session/{resource}/status`.
- Waiting and errors: `409` with `Retry-After: 2` when the stream is missing, is not publishing, or its generation ended during setup; `503` when the server is at capacity or draining; `415` for a non-SDP content type or an offer whose codecs cannot be negotiated. The official player retries without an audio track when the server answers `415` for a source audio codec it cannot offer.
- Simulcast layers: append `layer=low` (or `layer=high`, a RID, or `layer=auto`) to the WHEP URL. Omitted, `auto`, and `high` select the highest-ranked layer; a single-layer stream accepts only omitted or `auto`. See [whip-simulcast.md](whip-simulcast.md).
- Discovery: `GET` or `HEAD /webrtc/whep/{stream_key}` returns `200` with `Content-Type: application/sdp` and `Link: <urn:ietf:params:whep>; rel="profile"`; `OPTIONS` returns `Accept-Post: application/sdp`.

### HTTP-FLV

`GET /<stream_key>.flv` returns a chunked `video/x-flv` response with `Cache-Control: no-cache, no-store`; `/<stream_key>.ts` and `/<stream_key>.mp4` behave the same for MPEG-TS and fMP4. The system players on iOS and Android do not play HTTP-FLV natively, so a native app needs a third-party FLV library or the WebView path.

## Viewer tokens

When `auth.enabled` is true and `auth.subscribe.mode` is `token` or `token+callback`, every playback request must carry a viewer token. Mint tokens from your own backend: never ship an admin token or a `streams:read` API token in an app.

`POST /api/v1/watch/tokens` requires an API token with the `streams:read` permission:

```bash
curl -sS -X POST https://<management-host>/api/v1/watch/tokens \
  -H 'Authorization: Bearer <backend-token>' \
  -H 'Content-Type: application/json' \
  -d '{"stream_key":"live/demo","ttl_seconds":3600}'
```

The response data contains `token`, `stream_key`, `action` (`subscribe`), `expires_at` (RFC 3339), and `expires_in` (seconds). `ttl_seconds` is optional: `0` or omitted uses 3600, otherwise it must be `30..86400`; bodies over 4 KiB return `413`. `409` is returned when `auth.enabled` is false, the subscribe mode is not `token` or `token+callback`, or `auth.subscribe.token.secret` is empty; `400` covers invalid stream keys and TTLs.

The token is an HS256 JWT with `sub` set to the stream key and `action` set to `subscribe`, signed with `auth.subscribe.token.secret`. `liveforge token -c liveforge.yaml --action subscribe --stream live/demo --ttl 1h` produces an equivalent token offline.

Pass the token as `?token=`:

- WebView pages: `/watch/{stream_key}?token=<viewer-token>` and `/embed/{stream_key}?token=<viewer-token>`.
- WHEP: `POST /webrtc/whep/{stream_key}?mode=live&token=<viewer-token>`.
- HTTP playback: token-mode HTTP playback requires `?token=` on every playlist, segment, and init request, which the official player handles. Native players fetch the playlist once and then follow the relative URLs it contains, so they do not carry the query string forward; configure the player to append `?token=` to every request (a custom resource loader for AVPlayer, an intercepting data source for ExoPlayer, or an HTTP proxy in front of the player). There is no header alternative: the token is read from the `token` query parameter.
- RTMP playback reads `?token=` from the stream name.

A viewer token is bound to its stream key. Treat it as a short-lived credential: query strings appear in proxy logs, crash reports, and playback logs, so keep TTLs short and mint a token per viewer session.

## Viewer chat

`GET /chat/{stream_key}` upgrades to a WebSocket on the management listener. The route is self-authenticated and does not use API bearer tokens.

- `chat.access: open` admits any viewer; `signed` requires `?token=<chat token>` minted for the same stream key.
- `?name=` sets the display name.
- The upgrade checks the browser `Origin` header against `chat.allowed_origins`; an empty list accepts any origin, a request with the same host as the server is accepted, and a request without an `Origin` header (a native WebSocket client) is not origin-checked.
- Mint a chat token with `POST /api/v1/chat/tokens` (permission `streams:read`), body `{"stream_key":"live/demo","ttl_seconds":3600}`. `ttl_seconds` defaults to 3600 and must be 30..86400; bodies are limited to 8 KiB (`413`), and `409` is returned when `chat.token_secret` is empty. The response contains `token`, `stream_key`, `action` (`chat`), `expires_at`, and `expires_in`. The token is an HS256 JWT with `sub` set to the stream key and `action` set to `chat`, signed with `chat.token_secret`.
- Client frames are JSON text: `{"type":"message","text":"hello"}` posts a message, and `{"type":"like","count":3}` adds likes (count defaults to 1 and is clamped to 1..10).
- Server frames are JSON text: `welcome`, `message`, `delete`, `product`, `likes`, and `error`.
- Rejections before upgrade: `503` when chat is disabled, `400` for an invalid stream key, `403` when the key does not match `stream_pattern`, `401` for a missing or invalid token in signed mode, and `429` when the room or server is full.

## QoE beacons and CMCD

A native player reports the same quality metrics the WebView player reports by posting JSON beacons to the public `POST /api/v1/qoe` endpoint. It needs no management credential and bodies over 4 KiB return `413`.

| Field | Rule |
| --- | --- |
| `stream_key` | Required; valid stream key |
| `session_id` | Required; whitespace-free, at most 128 bytes; a session cannot switch to another stream key |
| `event` | Required; `start`, `first_frame`, `rebuffer`, `error`, `ended`, or `sample` |
| `protocol` | Lowercase `[a-z0-9_.-]`, at most 32 bytes, default `unknown` |
| `startup_ms`, `rebuffer_ms`, `stall_count`, `latency_ms`, `watched_ms` | Optional; milliseconds bounded to 0..86400000; `resolution` and `error` are optional strings |

A valid report returns `{"code":0,"message":"ok","data":{"accepted":true}}`. Invalid fields return `400`, and `429` is returned when the in-memory store already holds 512 streams and the report names a new one.

Authorized HTTP streaming requests can also carry Common Media Client Data (CTA-5004) in the `CMCD` query parameter or the `CMCD`, `CMCD-Object`, `CMCD-Request`, `CMCD-Session`, and `CMCD-Status` headers on HLS, LL-HLS, DASH, fMP4, HTTP-FLV, and HTTP-TS requests. `sid` is required and shares the session namespace with JSON beacons; see [observability.md](observability.md#cmcd) for the key table.

## AIGC labels

When a stream declares or receives AIGC metadata, the HLS playlist carries `EXT-X-SESSION-DATA` and `EXT-X-DATERANGE` entries with `com.liveforge.aigc.*` attributes (`format`, `template`, `disclosure`, `gb45438.*`), fMP4 output carries `emsg` boxes, and keyframes carry a SEI `user_data_unregistered` message. Optional burn-in draws the label into the picture. Native players that do not surface these signals should still show the `disclosure` text; see [aigc-labeling.md](aigc-labeling.md).

## TLS and transport security

Production apps must use `https://` for pages, API calls, HLS, LL-HLS, DASH, HTTP-FLV, and WHEP, and `wss://` for chat. Configure the top-level `tls` section (and `api.tls` for the management listener); `endpoint_schemes` from `GET /api/v1/server/info` reports which scheme each endpoint uses. On iOS, App Transport Security blocks cleartext HTTP unless you add an exception, so plan for TLS rather than an exception. On Android, cleartext traffic is blocked by default for apps that target API 28 or later. Viewer and chat tokens travel in URLs, so their confidentiality depends on the transport. See [auth-and-tls.md](auth-and-tls.md).

## Security checklist

- Mint viewer and chat tokens on your backend; never embed an admin token or a `streams:read` API token in an app binary.
- Keep viewer and chat token TTLs short (the minimum is 30 seconds) and mint per viewer session.
- Use `https://` and `wss://`; do not add broad cleartext exceptions for local development.
- Set `chat.allowed_origins` when chat is used from WebViews or custom pages; native clients that send no `Origin` header bypass that browser check, so rely on `chat.access: signed` for private rooms.
- Never expose the sample configuration (`admin/admin`, no TLS, no authentication) to devices.

## Limitations

- There are no native mobile SDK packages yet. They are a planned roadmap item in `ROADMAP.md`: thin iOS and Android wrappers around HLS/LL-HLS, WHEP, and HTTP-FLV playback.
- DRM, forensic watermarking, geo-restriction, and SSAI are not implemented by LiveForge; [content-protection.md](content-protection.md) lists integration recipes.
- HTTP-FLV playback needs a third-party native player library.
- WHEP targets `draft-ietf-wish-whep-05`, not an RFC, so behavior may change with a new draft or the published RFC.

## Related

- [Watch and embed pages, official player, SDKs, and QoE](watch-embed-player.md) (`docs/recipes/watch-embed-player.md`)
- [WebRTC WHIP and WHEP conformance](webrtc-whip-whep-conformance.md) (`docs/recipes/webrtc-whip-whep-conformance.md`)
- [Viewer chat](viewer-chat.md) (`docs/recipes/viewer-chat.md`)
- [Observability: QoE, metrics, traces, and logs](observability.md) (`docs/recipes/observability.md`)
- [AIGC labeling](aigc-labeling.md) (`docs/recipes/aigc-labeling.md`)
- [Content protection integration](content-protection.md) (`docs/recipes/content-protection.md`)
- [Authentication and TLS](auth-and-tls.md) (`docs/recipes/auth-and-tls.md`)
- [WHIP simulcast](whip-simulcast.md)
- [HLS subtitles](hls-subtitles.md)
- [Dub audio renditions](dub-audio-renditions.md)
- [Roadmap](../../ROADMAP.md)

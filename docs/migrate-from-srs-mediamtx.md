# Migrate from SRS or MediaMTX

LiveForge covers the same ingest and playback protocols as SRS and MediaMTX, but it is configured with a YAML document, addresses streams by `app/key` keys, and authenticates through its own token or HTTP-callback rules instead of per-vhost hooks or per-path users. This guide maps the common settings and URLs so an existing deployment can be moved without changing client software where possible.

SRS and MediaMTX configuration formats change between releases; the tables below use their common defaults. Keep the original server running until the new URLs have been verified.

## 1. Inventory what clients use

Before switching, list:

- every ingest and playback URL (host, port, path shape),
- the authentication mechanism (MediaMTX `authInternalUsers`, external auth, or SRS `http_hooks`),
- recording, DVR, and forwarding targets,
- webhooks or callbacks that other systems consume.

LiveForge URLs keep the `app/key` structure (`live/demo`), so clients that already publish to an `app/key` path only need the host and port changed. MediaMTX uses a single path segment (`mystream`); move those clients to `live/mystream` or keep the old path as the stream key (any valid key works, for example `mystream`).

## 2. Choose ports

LiveForge defaults differ from MediaMTX and SRS. Either change client URLs to LiveForge defaults or set LiveForge listeners to the ports clients already use.

| Purpose | LiveForge default | MediaMTX default | SRS default | LiveForge config |
| --- | --- | --- | --- | --- |
| RTMP | `:1935` | `:1935` | `:1935` | `rtmp.listen` |
| RTSP | `:8554` | `:8554` | — | `rtsp.listen` |
| HTTP streaming (HLS/LL-HLS/DASH/HTTP-FLV/HTTP-TS/FMP4) | `:8080` | `:8888` (HLS) | `:8080` | `http_stream.listen` |
| WebRTC signaling (WHIP/WHEP) | `:8443` | `:8889` | `:1985` (API) / `:8000/udp` (media) | `webrtc.listen` |
| WebRTC media UDP | `20000-30000` | `:8189` | `:8000/udp` | `webrtc.udp_port_range` |
| SRT | `:6000` | `:8890` | `:10080` | `srt.listen` |
| Management API / Console | `:8090` | `:9997` | `:1985` | `api.listen` |
| Prometheus metrics | `:9090` | `:9998` | — | `metrics.listen` |

Example: to keep MediaMTX HLS URLs working unchanged, set `http_stream.listen: ":8888"` and publish HLS at `/{app}/{key}.m3u8`. Remember that one LiveForge listener serves HLS, LL-HLS, DASH, HTTP-FLV, HTTP-TS, FMP4, and WebSocket, so the old SRS `http_server` and `http_remux` ports collapse into `http_stream.listen`.

The default LiveForge listeners are described in the [FAQ](faq.md#which-ports-does-liveforge-use) and the full reference is [`configs/liveforge.yaml`](../configs/liveforge.yaml).

## 3. Map URLs

| Media | MediaMTX | SRS | LiveForge |
| --- | --- | --- | --- |
| RTMP publish/play | `rtmp://host:1935/mystream` | `rtmp://host:1935/live/stream` | `rtmp://host:1935/live/stream` |
| RTSP | `rtsp://host:8554/mystream` | — | `rtsp://host:8554/live/stream` |
| SRT | `srt://host:8890?streamid=publish:mystream` | `srt://host:10080?streamid=#!::r=live/stream,m=publish` | `srt://host:6000?streamid=publish:/live/stream` |
| WHIP publish | `POST http://host:8889/mystream/whip` | — | `POST http://host:8443/webrtc/whip/live/stream` |
| WHEP play | `POST http://host:8889/mystream/whep` | — | `POST http://host:8443/webrtc/whep/live/stream` |
| HLS | `http://host:8888/mystream/index.m3u8` | `http://host:8080/live/stream.m3u8` | `http://host:8080/live/stream.m3u8` |
| LL-HLS | — | `http://host:8080/live/stream.m3u8` (with LL-HLS enabled) | `http://host:8080/live/stream.m3u8` (auto with `http_stream.llhls.enabled`) |
| HTTP-FLV | — | `http://host:8080/live/stream.flv` | `http://host:8080/live/stream.flv` |
| HTTP-TS | — | — | `http://host:8080/live/stream.ts` |
| DASH | — | — | `http://host:8080/live/stream.mpd` |
| FMP4 | — | — | `http://host:8080/live/stream.mp4` |
| WebSocket FLV/TS | — | — | `ws://host:8080/live/stream.flv` / `.ts` |
| Watch / Embed | — | — | `http://host:8090/watch/live/stream`, `/embed/live/stream` |

Notes:

- HLS playlists in LiveForge live at `/{app}/{key}.m3u8` (no `index.m3u8`), with segments under `/{app}/{key}/`.
- MediaMTX has no application prefix; the full path is the stream key. A key such as `live/cam1` is valid in LiveForge, and a bare `mystream` key works too, but `live/*`-style patterns in `analyze.stream_pattern`, `record.stream_pattern`, and `quota` rules are easier to manage when clients use `app/key`.
- WebRTC media needs UDP `webrtc.udp_port_range` open; see [the FAQ](faq.md#webrtc-does-not-connect-behind-docker-nat-or-a-reverse-proxy).
- With token-mode subscribe auth, append `?token=` to every playback URL; the watch/embed pages add it automatically. See [watch, embed, player, and SDKs](recipes/watch-embed-player.md).

## 4. Map configuration

### MediaMTX (`mediamtx.yml`)

| MediaMTX | LiveForge |
| --- | --- |
| `rtmp: yes`, `rtmpAddress` | `rtmp.enabled: true`, `rtmp.listen` |
| `rtsp: yes`, `rtspAddress`, `rtspTransports` | `rtsp.enabled: true`, `rtsp.listen` (TCP and UDP are both supported) |
| `hls: yes`, `hlsAddress`, `hlsVariant` | `http_stream.enabled: true`, `http_stream.listen`, `http_stream.llhls.enabled` |
| `webrtc: yes`, `webrtcAddress`, `webrtcLocalUDPAddress` | `webrtc.enabled: true`, `webrtc.listen`, `webrtc.udp_port_range`, `webrtc.candidates` |
| `srt: yes`, `srtAddress` | `srt.enabled: true`, `srt.listen` |
| `api: yes`, `apiAddress` | `api.enabled: true`, `api.listen` |
| `metrics: yes`, `metricsAddress` | `metrics.enabled: true`, `metrics.listen` |
| `playback: yes`, `playbackAddress` | `dvr.enabled: true`, `dvr.listen`, `dvr.path` |
| `record: yes`, `recordPath`, `recordFormat` | `record.enabled: true`, `record.path`, `record.format`, `record.stream_pattern` |
| `paths:` (per-path settings) | No per-path blocks: streams are created on publish and matched by stream-key globs in `record.stream_pattern`, `analyze.stream_pattern`, `quota.rules`, and `http_stream` features |
| `authInternalUsers` / external auth | `auth.publish` and `auth.subscribe` with `mode: token`, `callback`, or `token+callback`; `api.auth.tokens` for the management API and Console |
| `runOnPublish` and other hooks | `notify.http.endpoints` (events such as `on_publish`, `on_publish_stop`, `on_subscribe`, `on_subscribe_stop`) and `auth.*.callback` |

LiveForge has no per-path "ready/not ready" source list; any publish creates the stream, and the Console Streams view lists it.

### SRS (`srs.conf`)

| SRS | LiveForge |
| --- | --- |
| `listen 1935;` | `rtmp.enabled: true`, `rtmp.listen: ":1935"` |
| `http_api { listen 1985; }` | `api.enabled: true`, `api.listen: ":8090"` (or `:1985`) |
| `http_server { listen 8080; }` | `http_stream.enabled: true`, `http_stream.listen: ":8080"` |
| `vhost { hls { enabled on; } }` | `http_stream.llhls.enabled: true` (HLS is served whenever `http_stream` is enabled) |
| `http_remux { enabled on; }` | `http_stream.enabled: true` (HTTP-FLV, HTTP-TS, and WebSocket outputs are built in) |
| `http_hooks { on_publish ...; on_unpublish ...; }` | `auth.publish.mode: callback` (HTTP 200 allows; anything else rejects) and `notify.http.endpoints` for post-event webhooks |
| `dvr { enabled on; dvr_path ...; }` | `record.enabled: true` (formats `flv`, `fmp4`, `mp4`, `ts`, `hls`) and `dvr.enabled: true` for time-shift playback |
| `forward { destination ...; }` | `cluster` forward rules (RTMP, SRT, RTSP, RTP, GB28181) with static targets or an HTTP scheduler |
| `srt_server { listen 10080; }` | `srt.enabled: true`, `srt.listen` |
| `rtc_server { listen 8000; }` | `webrtc.enabled: true`, `webrtc.listen` (signaling) and `webrtc.udp_port_range` (media) |
| `srs_log_tank`, log levels | `server.log_level` |

SRS `http_hooks` callbacks receive form-encoded SRS fields; LiveForge's callback auth instead posts JSON to `auth.publish.callback.url` and allows the action only on HTTP 200:

```json
{"stream_key":"live/demo","protocol":"rtmp","remote_addr":"203.0.113.10:50000","token":"","action":"publish"}
```

If an existing SRS hook server must stay, put a small adapter in front of it that accepts this JSON body and returns 200 or 403.

LiveForge webhook events use a different JSON envelope than SRS callbacks (`{"event":"on_publish","stream_key":"live/demo","protocol":"rtmp","remote_addr":"...","timestamp":1700000000}`) and can be signed with HMAC-SHA256. See [webhook notifications](recipes/notifications.md).

## 5. Map authentication

- **MediaMTX `authInternalUsers`**: create named `api.auth.tokens` for the management API and Console, and use `auth.publish` / `auth.subscribe` with `mode: token` for stream access. Mint per-stream tokens with `liveforge token -c liveforge.yaml --action publish --stream live/demo` or through your own JWT issuer using the same HS256 secret.
- **MediaMTX external auth or SRS `http_hooks`**: set `auth.publish.mode: callback` and/or `auth.subscribe.mode: callback` with `callback.url`; use `token+callback` to accept a valid token first and fall back to the callback.
- **SRS API**: LiveForge has its own REST API under `/api/v1/` and an MCP endpoint at `POST /mcp`; see [OpenAPI](api/openapi.yaml) and [MCP control plane](recipes/mcp-control-plane.md).

## 6. Migrate step by step

1. Install LiveForge next to the existing server on different ports (or on a new host) and start it with `liveforge init --profile ... -o liveforge.yaml`, then `liveforge doctor -c liveforge.yaml`.
2. Publish one test stream to the new server with the same encoder settings you use in production.
3. Check playback in the Console (`/console`), the watch page (`/watch/{stream_key}`), and each protocol your clients use.
4. Enable recording, DVR, notifications, and forwarding with `liveforge doctor` passing.
5. Move a small set of clients (for example one encoder and one player group) to the new URLs, then cut over the rest.
6. Stop the old server only after recordings and webhooks have been verified on LiveForge.

If you run both servers on the same host, change either the old or the new listen ports so they do not collide; the sample configuration and `deploy/` assets list every listener explicitly.

## Related

- [Five-minute quickstart](quickstart.md)
- [Deployment guides](../deploy)
- [Runtime configuration sources](recipes/runtime-config-sources.md)
- [Authentication and TLS](recipes/auth-and-tls.md)
- [Webhook notifications](recipes/notifications.md)
- [中文版迁移指南](zh-CN/migrate-from-srs-mediamtx.md)

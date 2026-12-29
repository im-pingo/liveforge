# FAQ and troubleshooting

Short answers to common questions. Each section links to the recipe or reference with the full detail.

## Getting started

### Which ports does LiveForge use?

| Listener | Default | Config key |
| --- | --- | --- |
| RTMP | `:1935` | `rtmp.listen` |
| RTSP | `:8554` | `rtsp.listen` |
| HTTP streaming (HLS, LL-HLS, DASH, HTTP-FLV, HTTP-TS, FMP4, WebSocket) | `:8080` | `http_stream.listen` |
| WebRTC WHIP/WHEP signaling | `:8443` | `webrtc.listen` |
| WebRTC media | UDP `20000-30000` | `webrtc.udp_port_range` |
| SRT | `:6000` | `srt.listen` |
| SIP / GB28181 signaling | `:5060` | `sip.listen` |
| DVR playback | `:8070` | `dvr.listen` |
| Management API and Console | `:8090` | `api.listen` |
| Prometheus metrics | `:9090` | `metrics.listen` |

Ports are configurable; a module only listens when its `enabled` flag is true.

### What is the difference between the sample configuration and `liveforge init`?

`configs/liveforge.yaml` is a local-development sample: authentication and TLS are disabled and the console login is `admin/admin`. `liveforge init --profile <name> -o liveforge.yaml` writes a different posture: token-mode publish/subscribe auth, a random console password, an API bearer token, fresh HS256 secrets, and only the modules the profile needs. Use `init` (or the deployment assets in [`deploy/`](../deploy)) for anything beyond localhost. See [CLI setup](recipes/cli-setup.md).

### What do the `init` profiles include?

| Profile | Adds |
| --- | --- |
| `minimal` | RTMP, HTTP streaming (LL-HLS), WebSocket, API/console, metrics, token auth |
| `ai` | WebRTC, subtitle and metadata bridges, analyze, moderation, transcript, capture, viewer chat, AIGC labeling |
| `live-commerce` | `ai` modules plus SRT, HLS dubs, recording, DVR |
| `surveillance` | SIP + GB28181, capture, alarm enrichment, analyze, moderation, recording, AIGC labeling |

### How do I check a configuration before starting the server?

```bash
liveforge doctor -c liveforge.yaml
```

`doctor` checks the config, auth and TLS posture, listener ports, FFmpeg, S3 settings, and output directories. Warnings do not fail the command; any failed check exits `1`. Pass `--skip-ports` when a server is already running on the same host. See [CLI setup](recipes/cli-setup.md).

### How do I publish or subscribe when token auth is enabled?

Mint a token bound to the stream key, then append it as `?token=` on the protocol URL:

```bash
TOKEN=$(liveforge token -c liveforge.yaml --action publish --stream live/demo --ttl 1h)
ffmpeg -re -i input.mp4 -c copy -f flv "rtmp://localhost:1935/live/demo?token=$TOKEN"
```

For viewers, use the watch page, the Share dialog, or `POST /api/v1/watch/tokens`; the official player adds the token to WHEP, HLS, and FLV requests. See [authentication and TLS](recipes/auth-and-tls.md) and [watch, embed, player, and SDKs](recipes/watch-embed-player.md).

## Streaming and playback

### Do I need FFmpeg installed?

The server itself does not: the default build has no FFmpeg dependency. An external `ffmpeg` binary on `PATH` (or `ffmpeg_path`) is required for snapshot captures, JPEG analysis frames, and burned-in subtitles. Audio transcoding (AAC ↔ Opus ↔ G.711 ↔ MP3) additionally requires a build with `CGO_ENABLED=1 -tags audiocodec` and the FFmpeg/libav development libraries. Release binaries are built without `audiocodec`; the Docker image includes the libraries and the tagged build. See [source build](recipes/source-build.md) and [RTMP playback troubleshooting](recipes/rtmp-to-hls.md).

### Why is there no audio in WebRTC playback?

AAC/MP3 audio from RTMP or HLS sources needs AAC→Opus transcoding, which is only available when the server reports audio transcoding as available (`audiocodec` build and `audio_codec.enabled`). Without it, the Console requests video only for WebRTC and shows a persistent notice; external WHEP clients that require unsupported audio receive HTTP 415. Use HLS/DASH/FLV for AAC sources on portable builds, or enable the tagged build. See [RTMP playback troubleshooting](recipes/rtmp-to-hls.md).

### Why does the Console preview fail with 404 or stay black while RTMP works?

Another process (for example nginx or a local helper) may own `127.0.0.1:8080`. Preview URLs use the bound HTTP listener; if that port belongs to another process, HTTP-FLV/HLS/DASH/FMP4 preview requests reach that process instead. Release the port or change `http_stream.listen` to an unused address. See [RTMP playback troubleshooting](recipes/rtmp-to-hls.md).

### WebRTC does not connect behind Docker, NAT, or a reverse proxy

WebRTC media uses UDP ports `webrtc.udp_port_range` (default `20000-30000`), which are separate from the signaling port. Publish those UDP ports, set `webrtc.candidates` to addresses clients can reach, or use host networking. Kubernetes Services do not forward this range; see the Helm, Kubernetes, and systemd notes in [`deploy/`](../deploy).

### Where are the watch and embed pages?

On the management listener: `http://localhost:8090/watch/{stream_key}` and `http://localhost:8090/embed/{stream_key}`. Both load the official player from `/sdk/` and need no console session. See [watch, embed, player, and SDKs](recipes/watch-embed-player.md).

### How do I get a GB28181 stream to appear?

Configure the camera or NVR to register at the SIP listener (`:5060`), or run the built-in simulator (`go run ./tools/gb28181-sim -server 127.0.0.1:5060`). Inbound GB28181 streams normally use the key `{gb28181.stream_prefix}/{channel_id}` (default prefix `gb28181`), so use `gb28181/*` in `record.stream_pattern` and similar patterns. See [GB28181 alarms](recipes/gb28181-alarms.md) and [cluster relay operations](recipes/cluster-relay-operations.md).

## Console and configuration

### Why does Console Apply return 409?

The runtime configuration source is read-only. File sources are writable only when the server process can write the file; HTTP, Consul, and Redis sources depend on the configured read-only flags; and the Helm ConfigMap, Kubernetes ConfigMap, systemd `/etc/liveforge/liveforge.yaml` (owned by root), and the production Compose mount are read-only by design. Edit the file or ConfigMap and reload (for example `systemctl reload liveforge` or `docker kill -s HUP liveforge`), or point `runtime.file.path` at a writable file. See [runtime configuration sources](recipes/runtime-config-sources.md).

### How do I switch the Console to Chinese or light mode?

Use the topbar language selector, or open `/console?lang=zh-CN`. The topbar theme toggle switches between dark and light. The language preference is the only setting persisted in browser storage.

### Where do I see audit events?

Security → Recent Audit in the Console. Recent Audit is a surface inside Security, not a separate tab. The same events are available through the security/audit API and optional bounded NDJSON persistence (`api.audit.path`). See [RBAC and audit](recipes/rbac-audit.md).

### How do I store secrets safely?

Use `${VAR}` placeholders in the configuration and provide the values through environment variables (systemd `EnvironmentFile`, Compose `.env`, Kubernetes Secret, Helm `secrets.*`). Never commit real credentials, tokens, recordings, or local configuration. See [security policy](../SECURITY.md) and [authentication and TLS](recipes/auth-and-tls.md).

## AI features

### Does LiveForge run AI models in-process?

No. Inference is externalized: `analyze` posts bounded encoded-frame jobs or WebSocket windows to an HTTP/WebSocket backend, and `voiceai` exchanges PCM16 with a duplex WebSocket backend. Every AI module is disabled by default and bounded. See [analysis backend](recipes/analysis-backend.md) and [voice AI bridge](recipes/voice-ai-bridge.md).

### How do I try the AI pipeline quickly?

Run the reference stack in `examples/ai-backends/` (`docker compose up -d --build`) and open `/console/ai`. It is for local development only. See [reference AI backend examples](recipes/ai-backend-examples.md) and [console AI operations](recipes/console-ai-operations.md).

### How do I send notifications to Slack, Feishu, DingTalk, or WeCom?

Configure `notify.http.endpoints` with the matching `format` (`slack`, `feishu`, `dingtalk`, `wecom`, or `json`), or edit endpoints and run a test from Console → Config → Notifications. `POST /api/v1/notify/test` sends a one-shot test event. See [webhook notifications](recipes/notifications.md).

### Can I connect an AI agent through MCP?

Yes. The management listener serves MCP at `POST /mcp` with the same bearer tokens and console sessions, per-role tool filtering, audited mutations, and input-required confirmation for destructive actions. See [MCP control plane](recipes/mcp-control-plane.md).

## Releases and deployment

### What does a release contain?

After a `v*` tag completes the Release workflow, GitHub Releases carry `linux/amd64`, `linux/arm64`, `darwin/amd64`, and `darwin/arm64` binaries with `SHA256SUMS`, cosign signature bundles for every binary and for `SHA256SUMS`, an SPDX JSON SBOM for the container image and for the source tree, and GHCR images for `liveforge` plus the example backends and demo publisher. Portable release binaries do not provide audio transcoding.

Verify an image signature and a binary bundle with keyless cosign:

```bash
cosign verify ghcr.io/im-pingo/liveforge:vX.Y.Z \
  --certificate-identity-regexp '^https://github.com/im-pingo/liveforge/\.github/workflows/release\.yml@refs/tags/v' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com

cosign verify-blob dist/liveforge-linux-amd64 \
  --bundle dist/liveforge-linux-amd64.bundle \
  --certificate-identity-regexp '^https://github.com/im-pingo/liveforge/\.github/workflows/release\.yml@refs/tags/v' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

### Which deployment option should I use?

| Environment | Start with |
| --- | --- |
| Kubernetes | [Helm chart](../deploy/helm/liveforge/README.md), or [plain manifests](../deploy/k8s/README.md) without Helm |
| Linux host | [systemd unit](../deploy/systemd/README.md) |
| Docker host | [production Compose profile](../deploy/compose/README.md) |
| Local evaluation | [five-minute quickstart](quickstart.md) or [local Docker Compose](recipes/docker-local.md) |

Streams are in memory and the data volume is not shared, so run one replica per data volume unless you configure cluster relay.

### How do I move from SRS or MediaMTX?

See the [migration guide](migrate-from-srs-mediamtx.md) for port, URL, auth, and configuration mapping.

### Where do I report a security issue?

Privately through GitHub's vulnerability reporting as described in [SECURITY.md](../SECURITY.md). Do not open a public issue for vulnerabilities.

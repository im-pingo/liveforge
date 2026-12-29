# Five-minute quickstart

Get a LiveForge server running, publish one stream, watch it in a browser, and open the Console. Every step uses the loopback interface; nothing here is meant to be exposed to a public network.

## 1. Run the server

**Option A — released Docker image** (verify the tag exists before using it; prefer a versioned release over `latest`):

```bash
docker run -d --name liveforge \
  -p 1935:1935 -p 8554:8554 -p 8080:8080 -p 8443:8443 \
  -p 6000:6000 -p 5060:5060/udp -p 8090:8090 \
  ghcr.io/im-pingo/liveforge:vX.Y.Z
```

The image runs the checked-in sample configuration, which disables authentication and TLS and uses the console credentials `admin/admin`. Never expose it publicly; for anything beyond localhost use Option C or the deployment assets in [`deploy/`](../deploy).

**Option B — build from source**:

```bash
git clone https://github.com/im-pingo/liveforge.git
cd liveforge
go build -o liveforge ./cmd/liveforge
./liveforge -c configs/liveforge.yaml
```

**Option C — safe starter configuration** (recommended):

```bash
./liveforge init --profile minimal -o liveforge.yaml
./liveforge doctor -c liveforge.yaml
./liveforge -c liveforge.yaml
TOKEN=$(./liveforge token -c liveforge.yaml --action publish --stream live/demo)
```

`init` enables token-mode publish/subscribe authentication, generates a random console password, API bearer token, and signing secrets (file mode `0600`), and prints the credentials once. Profiles are `minimal`, `ai`, `live-commerce`, and `surveillance`; see [CLI setup](recipes/cli-setup.md).

## 2. Publish a test stream

With the sample configuration (Option A or B):

```bash
ffmpeg -re -f lavfi -i testsrc2=size=1280x720:rate=25 -f lavfi -i sine=frequency=440 \
  -c:v libx264 -preset veryfast -tune zerolatency -g 50 -pix_fmt yuv420p \
  -c:a aac -f flv rtmp://localhost:1935/live/demo
```

With token auth (Option C), append the publish token to the RTMP URL:

```bash
ffmpeg -re -i input.mp4 -c copy -f flv "rtmp://localhost:1935/live/demo?token=$TOKEN"
```

Other ingest protocols use the same stream key: RTSP `rtsp://localhost:8554/live/demo`, SRT `srt://localhost:6000?streamid=publish:/live/demo`, WebRTC `POST http://localhost:8443/webrtc/whip/live/demo`, or the browser workspace at `/console/publish`.

## 3. Watch the stream

| Surface | URL |
| --- | --- |
| Watch page | `http://localhost:8090/watch/live/demo` |
| Embed page | `http://localhost:8090/embed/live/demo` |
| HLS | `http://localhost:8080/live/demo.m3u8` |
| HTTP-FLV | `http://localhost:8080/live/demo.flv` |
| DASH | `http://localhost:8080/live/demo.mpd` |

The watch and embed pages load the official player, which tries WebRTC (WHEP) first and falls back to HLS and HTTP-FLV. With subscribe token auth enabled, mint a viewer token with `POST /api/v1/watch/tokens` or the Console Share dialog and append `?token=`; see [watch, embed, player, and SDKs](recipes/watch-embed-player.md).

## 4. Open the Console

Open `http://localhost:8090/console` (sample configuration: `admin` / `admin`; `init` prints the generated password). The tabs are Streams, GB28181, AI Operations, Config, Cluster, SIP Calls, Storage, and Security; Recent Audit is a surface inside Security, not a separate tab. Add `?lang=zh-CN` or use the topbar language selector for Simplified Chinese, and the topbar theme toggle for light mode.

- Select a stream in **Streams** to see its preview, codec details, trend charts, and event timeline.
- Use **Share** on a stream for watch/embed URLs and viewer tokens.
- Use `/console/publish` to publish from a browser camera and microphone over WHIP, SIP, or GB28181.
- Use **Config** to validate and apply runtime configuration changes when the source is writable.

## 5. Try the AI pipeline (optional)

The reference stack in `examples/ai-backends/` wires LiveForge to an out-of-process analysis backend, a duplex voice backend, and a sample publisher that loops a synthetic stream to `live/demo`:

```bash
cd examples/ai-backends
cp .env.example .env
docker compose up -d --build
```

Open `http://localhost:8090/console/ai` for moderation review, transcripts, analysis sessions, voice calls, quotas, and privacy consent. The stack is for local development only; see [reference AI backend examples](recipes/ai-backend-examples.md) and [console AI operations](recipes/console-ai-operations.md).

## Next steps

- **Deploy**: [Helm chart](../deploy/helm/liveforge/README.md), [Kubernetes manifests](../deploy/k8s/README.md), [systemd](../deploy/systemd/README.md), [production Compose](../deploy/compose/README.md)
- **Secure**: [authentication and TLS](recipes/auth-and-tls.md), [RBAC and audit](recipes/rbac-audit.md), [security policy](../SECURITY.md)
- **Configure**: [runtime configuration sources](recipes/runtime-config-sources.md), [configuration schema](config/config.schema.json)
- **Notify**: [webhook notifications](recipes/notifications.md) for Slack, Feishu, DingTalk, WeCom, or generic JSON
- **Migrate**: [from SRS or MediaMTX](migrate-from-srs-mediamtx.md)
- **Troubleshoot**: [FAQ](faq.md)

# Showcase: Reference patterns built from LiveForge

These are reference patterns, not customer deployments. Each pattern describes
what you can assemble from features in this repository, which examples and
recipes to run, and what the server itself does and does not do. LiveForge does
not operate a hosted demo instance or a managed cloud service; every pattern
runs locally with the quickstart configuration and the listed examples. For a
static player page that uses the official browser player, see
[`examples/demo-site/README.md`](../examples/demo-site/README.md).

## Live commerce

An interactive sales stream: a host or AI participant publishes, viewers watch
on the embeddable player, chat with product cards and bots, and the stream is
restreamed to external platforms.

| What it demonstrates | Build it from | Try it locally |
| --- | --- | --- |
| AI participant that speaks a script through a TTS backend and publishes an avatar over WHIP or RTMP | [AI participant](recipes/ai-participant.md), [reference AI backends](recipes/ai-backend-examples.md) | `examples/ai-backends/avatar/avatar_publisher.py` in the `multilingual` or `realtime` Compose profile |
| Viewer chat with product cards, moderation, and chat bots | [Viewer chat](recipes/viewer-chat.md) | `/watch/{stream_key}` with the `chat` module enabled |
| External danmaku feeds bridged into viewer chat with dedupe and pacing | [Danmaku bridge](recipes/danmaku-bridge.md) | `examples/ai-backends/danmaku/danmaku_bridge.py` |
| Moderation hits that mute, cut, or slate a stream | [Moderation](recipes/moderation.md), [pre-air moderation](recipes/pre-air-moderation.md) | `examples/ai-backends/analyze/` |
| Automatic highlights from analysis, moderation, and alarm events | [AI highlights](recipes/ai-highlights.md) | `GET /api/v1/highlights` |
| Restream to YouTube, Twitch, Facebook, or a custom RTMP/RTMPS/SRT destination | [Multi-destination restream](recipes/restream.md) | `POST /api/v1/restream/destinations` |

LiveForge does not run a payment or order system; product cards are pinned
messages in the viewer chat, and the host page owns checkout.

## GB28181 surveillance

A GB28181 deployment with device registration, live and playback views, PTZ,
alarms, and voice broadcast, extended with AI alarm handling.

| What it demonstrates | Build it from | Try it locally |
| --- | --- | --- |
| SIP signaling, device registration, live view, playback, PTZ, and alarms | [SIP Gateway management](recipes/sipgateway-management.md), [SIP and GB28181 protocol test lab](recipes/protocol-test-lab.md) | `POST /api/v1/gb28181/devices`, `GET /api/v1/gb28181/channels` |
| Alarm capture and context enrichment with snapshots and recent analysis | [Alarm enrichment](recipes/alarm-enrichment.md), [GB28181 alarms](recipes/gb28181-alarms.md) | `alarm_enrich.enabled: true` with `gb28181` and `capture` |
| Voice broadcast and cascading to subordinate platforms | [GB28181 voice broadcast and cascade](recipes/gb28181-voice-broadcast-cascade.md) | `POST /api/v1/gb28181/voice/broadcast` |
| Voice agents that call out over SIP when an alarm is enriched | [Voice agent quickstart](recipes/voice-agent-quickstart.md), [Voice AI bridge](recipes/voice-ai-bridge.md) | `examples/ai-backends/voice/` with the `realtime` Compose profile |
| Device simulator for local checks | [Protocol test lab](recipes/protocol-test-lab.md) | `examples/` test helpers and `go test ./module/gb28181/...` |

## AI content pipeline

An out-of-process AI pipeline that turns one live stream into transcripts,
subtitles, dubbed renditions, highlights, vertical clips, and labeled output.
Models and inference run outside the server; LiveForge provides the media bus,
bounded jobs, and the management API.

| What it demonstrates | Build it from | Try it locally |
| --- | --- | --- |
| External analysis, ASR, vision, and moderation backends | [Media analysis](recipes/analysis-backend.md), [reference AI backends](recipes/ai-backend-examples.md) | `examples/ai-backends/` with `docker compose up -d --build` |
| Rolling transcripts with search and AI insights | [Rolling transcript](recipes/transcript.md) | `GET /api/v1/transcripts/search`, `PUT /api/v1/transcripts/insights/{stream_key}` |
| Translated subtitle tracks posted to HLS | [Translated subtitles](recipes/translated-subtitles.md), [HLS subtitles](recipes/hls-subtitles.md) | `examples/ai-backends/translate/translate_subtitles.py` |
| Dubbed audio renditions and burned subtitles | [Dub audio renditions](recipes/dub-audio-renditions.md), [Burned subtitles](recipes/burned-subtitles.md) | `examples/ai-backends/dub/` |
| Vertical reframing for short-form clips | [Vertical reframing](recipes/vertical-reframing.md) | `examples/ai-backends/reframe/` |
| Multi-camera layout composition | [Multi-camera layout compositor](recipes/multicamera-layout.md) | `examples/ai-backends/layout/layout_compositor.py` |
| AIGC labels in SEI, fMP4 emsg, HLS date ranges, and optional burn-in | [AIGC labeling](recipes/aigc-labeling.md) | `GET/PUT /api/v1/streams/{stream_key}/aigc` |

## Agent operations

An MCP-capable agent inspects streams, subscribes to stream updates, reads
bounded snapshots, and performs audited, confirmed publisher actions through
the management control plane.

| What it demonstrates | Build it from | Try it locally |
| --- | --- | --- |
| MCP control plane with tools, resources, subscriptions, prompts, and OAuth protected-resource metadata | [MCP control plane](recipes/mcp-control-plane.md) | `POST /mcp` on the management listener |
| Reverse proxy and OAuth 2.1 topology for remote agents | [MCP gateway and multi-agent template](recipes/mcp-gateway.md) | `examples/mcp/mcp_client.py` |
| Coordinator and worker agents with per-agent tokens | [MCP gateway and multi-agent template](recipes/mcp-gateway.md) | `python3 examples/mcp/multi_agent.py demo` |
| Console AI operations workspace for human review | [Console AI operations](recipes/console-ai-operations.md) | `/console/ai` |
| Webhook notifications to Slack, Feishu, DingTalk, WeCom, or a JSON endpoint | [Webhook notifications](recipes/notifications.md) | `POST /api/v1/notify/test` |

## Multi-tenant

A self-hosted multi-tenant deployment with enterprise sign-in, per-tenant
limits, usage billing, privacy consent, and audit export.

| What it demonstrates | Build it from | Try it locally |
| --- | --- | --- |
| OIDC console SSO, TOTP MFA, self-service API keys, and named tokens | [Authentication and TLS](recipes/auth-and-tls.md), [RBAC and audit](recipes/rbac-audit.md) | `api.auth.oidc`, `api.auth.tokens` |
| Per-tenant quotas and rejection counters | [Tenant quotas](recipes/tenant-quotas.md) | `GET /api/v1/tenants` |
| Calendar-month usage metering and plan pricing | [Multi-tenant usage billing](recipes/billing.md) | `GET /api/v1/billing/status`, `GET /api/v1/billing/usage` |
| Privacy redaction, consent, and erasure | [Privacy controls](recipes/privacy-controls.md) | `/api/v1/privacy/...` |
| Audit trail forwarded to a SIEM as JSON lines or CEF | [Audit export to SIEM](recipes/audit-siem.md) | `api.audit.siem` |
| Declarative server management on Kubernetes | [Kubernetes operator](recipes/kubernetes-operator.md), [Helm chart](../deploy/helm/liveforge/README.md) | `examples/kubernetes/operator/liveforge_operator.py` |

## Restream and playout

A 24/7 linear channel and distribution setup: scheduled playout from files,
recordings, and DVR segments, restreamed to external platforms and served from
S3-backed replay libraries.

| What it demonstrates | Build it from | Try it locally |
| --- | --- | --- |
| 24/7 VOD-as-live channels with EPG and start/stop/switch control | [Scheduled playout and EPG](recipes/playout.md) | `POST /api/v1/playout/channels` |
| Multi-destination restream with presets, backup failover, and dub targeting | [Multi-destination restream](recipes/restream.md) | `POST /api/v1/restream/destinations` |
| Origin-edge cluster relay over RTMP, SRT, RTSP, RTP, and GB28181 | [Cluster relay operations](recipes/cluster-relay-operations.md) | `cluster.peers`, `cluster.forward` |
| Recording, DVR, S3 storage, replay library, and signed share links | [Recording and DVR](recipes/recording-dvr-management.md), [Replay library and share links](recipes/replay-library.md) | `GET /api/v1/replays`, `POST /api/v1/replays/shares` |
| Content protection composed with external DRM, watermarking, geo-restriction, and SSAI | [Content protection](recipes/content-protection.md) | external packager and CDN |

## Embed and observe playback

| What it demonstrates | Build it from | Try it locally |
| --- | --- | --- |
| Shareable watch and embed pages with the official player, viewer tokens, and chat | [Watch, embed, player, and SDKs](recipes/watch-embed-player.md) | `/watch/{stream_key}`, `/embed/{stream_key}` |
| A static demo page that drives the official player from query parameters | [Demo site](../examples/demo-site/README.md) | `python3 -m http.server 8000 -d examples/demo-site` |
| Viewer QoE beacons, CMCD, Prometheus series, Grafana dashboard, and OTLP traces | [Observability](recipes/observability.md) | `GET /api/v1/qoe/summary`, `deploy/grafana/` |

## What these patterns are not

- They are not customer deployments or case studies, and the repository
  contains no customer names, production URLs, or hosted endpoints.
- LiveForge does not run in-process models, video transcoding beyond the
  optional `audiocodec` audio path and external `ffmpeg` subprocesses, DRM
  license servers, forensic watermarking, GeoIP enforcement, or ad stitching.
  Those capabilities stay in external systems composed through the documented
  interfaces; see [content protection](recipes/content-protection.md).
- A pattern is not a compliance certification. Compliance artifacts and
  boundaries are described in [AIGC labeling](recipes/aigc-labeling.md) and
  [Open-source core and commercial offerings](editions.md).

## Related

Repository paths are shown in parentheses for agents searching the tree.

- [Documentation index](README.md) (`docs/README.md`)
- [Five-minute quickstart](quickstart.md) (`docs/quickstart.md`)
- [Demo site](../examples/demo-site/README.md) (`examples/demo-site/README.md`)
- [Module development](recipes/module-development.md) (`docs/recipes/module-development.md`)
- [Mobile SDK and native client integration](recipes/mobile-sdk.md) (`docs/recipes/mobile-sdk.md`)
- [MCP gateway and multi-agent template](recipes/mcp-gateway.md) (`docs/recipes/mcp-gateway.md`)
- [AI participant](recipes/ai-participant.md) (`docs/recipes/ai-participant.md`)
- [Alarm enrichment](recipes/alarm-enrichment.md) (`docs/recipes/alarm-enrichment.md`)
- [Multi-destination restream](recipes/restream.md) (`docs/recipes/restream.md`)
- [Multi-tenant usage billing](recipes/billing.md) (`docs/recipes/billing.md`)
- [Roadmap](../ROADMAP.md) (`ROADMAP.md`)

# LiveForge Documentation

This index organizes the repository documentation into five sections: **Quickstart**, **Guides**, **Recipes**, **Reference**, and **Concepts**. Recipes are focused, runnable walkthroughs kept next to the source and checked in CI. Primary guides are also available in Simplified Chinese under [`docs/zh-CN/`](zh-CN/README.md) and in [`README.zh-CN.md`](../README.zh-CN.md), and in Japanese under [`docs/ja/`](ja/README.md) and [`README.ja.md`](../README.ja.md).

## Quickstart

Get a server running, publish one stream, and play it back.

| Document | What it covers |
| --- | --- |
| [Five-minute quickstart](quickstart.md) | Docker or source, publish with ffmpeg, watch page, Console |
| [CLI setup](recipes/cli-setup.md) | `liveforge init` profiles, `doctor` preflight, `token` minting |
| [Local Docker Compose](recipes/docker-local.md) | Build from source or run a released image |
| [RTMP playback troubleshooting](recipes/rtmp-to-hls.md) | First stream, preview listeners, browser playback issues |
| [中文快速上手](zh-CN/quickstart.md) | Chinese version of the five-minute path |
| [日本語クイックスタート](ja/quickstart.md) | Japanese version of the five-minute path |

## Guides

End-to-end tasks: deploy, operate, and integrate.

### Deploy

| Document | What it covers |
| --- | --- |
| [Helm chart](../deploy/helm/liveforge/README.md) | Deployment, Service, Ingress, PVC, ServiceMonitor, values and secrets |
| [Kubernetes manifests](../deploy/k8s/README.md) | Single-file Deployment without Helm |
| [Kubernetes operator](recipes/kubernetes-operator.md) | Reference LiveForgeInstance operator with CRD, RBAC, and example |
| [systemd unit](../deploy/systemd/README.md) | Host install with a hardened unit and environment file |
| [Production Docker Compose](../deploy/compose/README.md) | Read-only root filesystem, non-root UID, healthcheck |
| [Migration from SRS or MediaMTX](migrate-from-srs-mediamtx.md) | Port, URL, auth, and configuration mapping |

### Operate

| Document | What it covers |
| --- | --- |
| [Runtime configuration sources](recipes/runtime-config-sources.md) | File, HTTP/HTTPS, Consul, Redis; validate, apply, history |
| [Authentication and TLS](recipes/auth-and-tls.md) | Publish/subscribe auth, API tokens, TLS |
| [RBAC and audit](recipes/rbac-audit.md) | Named tokens, roles, console sessions, audit trail |
| [Audit export to SIEM](recipes/audit-siem.md) | Syslog JSON/CEF forwarding, bounded queue, health status |
| [Recording and DVR management](recipes/recording-dvr-management.md) | Recording formats, retention, download, time-shift |
| [Replay library and share links](recipes/replay-library.md) | S3 recording/DVR storage, replay library, signed share links, public `/replay` routes |
| [SIP Gateway management](recipes/sipgateway-management.md) | Inbound/outbound calls and call control |
| [SIP and GB28181 protocol test lab](recipes/protocol-test-lab.md) | Local fake-device checks |
| [Cluster relay operations](recipes/cluster-relay-operations.md) | Forward, origin pull, peer exchange, scheduler |
| [Multi-destination restream](recipes/restream.md) | Platform presets, URL templates, backup failover, dub targeting, status |
| [Scheduled playout and EPG](recipes/playout.md) | VOD-as-live channels, recording/DVR items, XMLTV/JSON EPG, start/stop/switch |
| [Multi-tenant usage billing](recipes/billing.md) | Calendar-month metering, plan pricing, statements JSON/CSV, persistence, tenant scoping |
| [Webhook notifications](recipes/notifications.md) | JSON/Slack/Feishu/DingTalk/WeCom templates, signing, test API |
| [Console AI operations](recipes/console-ai-operations.md) | Moderation review, captures, highlights, transcript search, viewer chat, sessions, calls, quotas, consent |
| [Observability](recipes/observability.md) | QoE beacons and CMCD, Prometheus QoE series, Grafana dashboard and alerts, OTLP traces, JSON logs, console operations overview |

### Build and integrate

| Document | What it covers |
| --- | --- |
| [Watch, embed, player, and SDKs](recipes/watch-embed-player.md) | `/watch`, `/embed`, `liveforge-player.js`, viewer tokens, chat panel, QoE, Go/Python/JS SDKs |
| [Mobile SDK and native clients](recipes/mobile-sdk.md) | No native SDK packages yet; WebView embedding, native HLS/LL-HLS/DASH/HTTP-FLV/WHEP playback, viewer tokens, chat, QoE, AIGC labels, TLS |
| [Observability](recipes/observability.md) | QoE ranges and CMCD, `liveforge_qoe_*` metrics, `deploy/grafana/` dashboard and alerts, `tracing.*`, `server.log_format`, console operations overview |
| [Viewer chat](recipes/viewer-chat.md) | Chat WebSocket, tokens, moderation, product cards, chat bots, `on_chat_message` |
| [Browser camera publishing](recipes/browser-camera-publishing.md) | WHIP, SIP, and GB28181 capture from `/console/publish` |
| [MCP control plane](recipes/mcp-control-plane.md) | Agent tools, resources, subscriptions, protocol 2026-07-28 alignment, OAuth metadata, stream subscription example |
| [MCP gateway and multi-agent template](recipes/mcp-gateway.md) | Reverse proxy and OAuth 2.1 topology, proxy header and SSE requirements, per-agent tokens, coordinator/worker example |
| [Reference AI backend examples](recipes/ai-backend-examples.md) | Local Compose stack with analyze, ASR (mock/Whisper/Deepgram), voice, realtime and chat bots, multilingual dubbing (mock/OpenAI/ElevenLabs), reframing CLI, and demo publisher |
| [Voice agent quickstart](recipes/voice-agent-quickstart.md) | Voice agent in five minutes: realtime bot image, Compose profile, and a SIP call |
| [WHIP/WHEP conformance](recipes/webrtc-whip-whep-conformance.md) | RFC 9725 and draft-ietf-wish-whep-05 behavior |
| [WHIP Simulcast](recipes/whip-simulcast.md) | RID layers and WHEP layer selection |
| [WHIP H.265 + Opus playback](recipes/whip-h265-opus-playback.md) | HEVC/Opus bridging across outputs |
| [GB28181 voice broadcast and cascade](recipes/gb28181-voice-broadcast-cascade.md) | Speaker broadcast and upper-platform cascade |
| [Module development](recipes/module-development.md) | `core.Module` contract, hooks, optional reload interfaces, management endpoints, and `examples/modules/logpublisher` |

Chinese guides: [部署指南](zh-CN/deployment.md), [控制台指南](zh-CN/console.md), [配置指南](zh-CN/configuration.md), [AI 运维](zh-CN/ai-operations.md), [从 SRS/MediaMTX 迁移](zh-CN/migrate-from-srs-mediamtx.md).

## Recipes

Feature-level walkthroughs, grouped by domain. All live under [`docs/recipes/`](recipes/).

| Domain | Recipes |
| --- | --- |
| Analysis | [analysis-backend](recipes/analysis-backend.md), [analyze-streaming](recipes/analyze-streaming.md), [analyze-sampling](recipes/analyze-sampling.md) |
| Evidence | [media-capture](recipes/media-capture.md), [AI highlights](recipes/ai-highlights.md), [vertical reframing](recipes/vertical-reframing.md), [artifact-storage](recipes/artifact-storage.md), [replay library](recipes/replay-library.md) |
| Text and moderation | [transcript](recipes/transcript.md), [moderation](recipes/moderation.md), [pre-air-moderation](recipes/pre-air-moderation.md), [viewer chat](recipes/viewer-chat.md), [danmaku bridge](recipes/danmaku-bridge.md), [privacy-controls](recipes/privacy-controls.md), [aigc-labeling](recipes/aigc-labeling.md) |
| Voice | [voice-ai-bridge](recipes/voice-ai-bridge.md), [voice-agent-quickstart](recipes/voice-agent-quickstart.md), [AI participant](recipes/ai-participant.md) |
| Viewer delivery | [mobile SDK](recipes/mobile-sdk.md), [multi-camera layout](recipes/multicamera-layout.md), [HLS subtitles](recipes/hls-subtitles.md), [translated subtitles](recipes/translated-subtitles.md), [dub audio renditions](recipes/dub-audio-renditions.md), [burned-in subtitles](recipes/burned-subtitles.md), [fMP4 timed metadata](recipes/timed-metadata.md), [WebRTC DataChannel metadata](recipes/webrtc-datachannel-metadata.md) |
| Protection | [content protection](recipes/content-protection.md) |
| Surveillance | [GB28181 alarms](recipes/gb28181-alarms.md), [alarm enrichment](recipes/alarm-enrichment.md) |
| Tenancy, cost, and observability | [tenant quotas](recipes/tenant-quotas.md), [billing](recipes/billing.md), [restream](recipes/restream.md), [AI data persistence](recipes/ai-data-persistence.md), [AI metrics](recipes/ai-metrics.md), [observability](recipes/observability.md) |
| Playout | [playout and EPG](recipes/playout.md) |
| Agents | [MCP control plane](recipes/mcp-control-plane.md), [MCP gateway and multi-agent template](recipes/mcp-gateway.md) |
| Build and verification | [source build](recipes/source-build.md), [protocol input safety](recipes/protocol-input-safety.md), [loop executor](recipes/loop-executor.md), [project verification](recipes/project-verification.md), [release verification](recipes/release-verification.md), [review regression gate](recipes/review-regression-gate.md) |

## Reference

| Document | What it covers |
| --- | --- |
| [FAQ and troubleshooting](faq.md) | Common questions, ports, FFmpeg, WebRTC, Console Apply 409 |
| [REST API (OpenAPI 3.1)](api/openapi.yaml) | Management API contract |
| [Configuration schema](config/config.schema.json) | Typed configuration schema used by Config Validate |
| [Sample configuration](../configs/liveforge.yaml) | Local development reference (not for public exposure) |
| [Agent manifest](../agent-manifest.json), [llms.txt](../llms.txt), [llms-full.txt](../llms-full.txt), [AGENTS.md](../AGENTS.md), [LiveForge agent skill](../skills/liveforge/SKILL.md) | Machine-readable facts and the operating manual for coding agents |
| [Project progress](PROGRESS.md) | Source-aligned capability status |
| [Technical risks](TECHNICAL-RISKS.md) | Performance, lifecycle, and security risk record |
| [Changelog](../CHANGELOG.md) | Release history |
| [Roadmap](../ROADMAP.md), [Open-source core and commercial offerings](editions.md), [Release notes and versioning](releases.md) | What is planned, the OSS and commercial boundary, versioning, and the deprecation policy |
| [Contributing](../CONTRIBUTING.md), [Security policy](../SECURITY.md), [Code of Conduct](../CODE_OF_CONDUCT.md) | Community and vulnerability reporting |
| [常见问题与故障排查](zh-CN/faq.md) | Chinese FAQ |
| [Showcase](showcase.md) | Reference patterns built from existing recipes and examples; not customer deployments |
| [日本語ドキュメント](ja/README.md) | Japanese documentation index and quickstart |

## Concepts

| Document | What it covers |
| --- | --- |
| [Architecture](architecture.md) | Module boundaries, media flow, startup snapshots, buffering, relays, transcoding |
| [Cluster deployment guide](cluster-guide.md) | Topology, protocol selection, configuration, verification |
| [架构概览（中文）](architecture.zh-CN.md) | Chinese overview of the architecture |
| [集群部署概览（中文）](cluster-guide.zh-CN.md) | Chinese overview of cluster deployment |
| [AI architecture and capabilities](../README.md#ai-architecture-and-capabilities) | Externalized AI plane, module map, control plane |

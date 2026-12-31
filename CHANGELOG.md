# Changelog

All notable changes to LiveForge are documented in this file.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and releases use [Semantic Versioning](https://semver.org/spec/v2.0.0.html).
GitHub release notes contain the full merged pull request list for each tag.

## [Unreleased]

### Added

- CLI subcommands: `liveforge init` (safe starter configurations for the
  `minimal`, `ai`, `live-commerce`, and `surveillance` profiles),
  `liveforge doctor` (configuration, security, port, and tool checks), and
  `liveforge token` (offline publish and subscribe tokens).
- AI demo stack: sample publisher, mock analysis and voice backends, and
  published example images.
- Console first-login onboarding and AI Operations workspace navigation.
- Watch and embed pages, the official browser player
  (`/sdk/liveforge-player.js`), viewer tokens, QoE beacons and summary, and
  Go, Python, and JavaScript SDK clients.
- Console zh-CN localization, light/dark themes, responsive layout and
  accessibility improvements, and a subtitle track selector in the console
  player.
- Stream detail charts and unified event timeline API and console view.
- Manual moderation actions (mute, cut, slate) and console evidence previews.
- Webhook notification templates (`json`, `slack`, `feishu`, `dingtalk`,
  `wecom`) with platform signing, `POST /api/v1/notify/test`, and a Console
  Config Notifications section with endpoint editing, test buttons, and alarm
  rule examples.
- Deployment assets: Helm chart under `deploy/helm/liveforge`, plain Kubernetes
  manifests under `deploy/k8s`, a hardened systemd unit under `deploy/systemd`,
  and a production Compose profile under `deploy/compose`.
- Community files: `CONTRIBUTING.md`, `SECURITY.md`, `CODE_OF_CONDUCT.md`,
  issue and pull request templates, and Chinese documentation under
  `docs/zh-CN/` with a full `README.zh-CN.md`.
- Release pipeline publishes SBOMs and cosign signatures for images and
  binaries.
- Management audit SIEM export: `api.audit.siem` forwards sanitized audit
  events to a syslog collector over UDP or TCP as JSON lines or ArcSight CEF.
- Transcript insights: `PUT/GET/DELETE /api/v1/transcripts/insights/{stream_key}`
  stores an externally produced AI summary and chapter outline beside the
  rolling transcript with privacy redaction, consent, retention, export, and
  persistence; the `examples/ai-backends/summarize` CLI generates insights
  from an OpenAI-compatible model.
- Translated subtitles example: `examples/ai-backends/translate/translate_subtitles.py`
  polls the transcript API, translates new segments through an
  OpenAI-compatible model, and posts per-language cues to the HLS subtitle
  API.
- AI participant example: `examples/ai-backends/avatar/avatar_publisher.py`
  synthesizes a script through the dubbing backend and publishes an avatar
  image, video, or color program over WHIP or RTMP.
- Multi-camera layout compositor example:
  `examples/ai-backends/layout/layout_compositor.py` composites 2 to 9 live
  inputs into grid, hstack, vstack, picture-in-picture, or timed-switch
  layouts with an external ffmpeg and publishes the result over WHIP or
  RTMP.
- Danmaku bridge example: `examples/ai-backends/danmaku/danmaku_bridge.py`
  posts a neutral JSON Lines feed into viewer chat through the chat API
  with dedupe, rate pacing, and retries; platform-specific danmaku
  protocols are out of scope.
- Content protection recipe: `docs/recipes/content-protection.md` explains
  how DRM, forensic watermarking, geo-restriction, and server-side ad
  insertion compose with external packagers, license servers, CDNs, and
  ad-stitching services; LiveForge itself does not encrypt, watermark, or
  stitch.
- Kubernetes operator example:
  `examples/kubernetes/operator/liveforge_operator.py` reconciles
  `LiveForgeInstance` custom resources into a Deployment, a Service, and an
  optional PersistentVolumeClaim with status conditions; manifests are in
  `deploy/k8s/operator/` and the walkthrough is
  `docs/recipes/kubernetes-operator.md`.
- Open-source and commercial boundary, roadmap, and release policy:
  `docs/editions.md` records that the repository is the single MIT-licensed
  edition (OIDC SSO, audit SIEM export, S3 storage, and MCP stay MIT) and
  what a commercial offering would package; `ROADMAP.md` lists delivered,
  planned, under-evaluation, and not-planned work; `docs/releases.md`
  describes Semantic Versioning, release notes, and the deprecation policy.
- MCP gateway and multi-agent template: `examples/mcp/mcp_client.py` is a
  standard-library MCP client for protocol 2026-07-28, and
  `examples/mcp/multi_agent.py` is a coordinator/worker template (`plan`,
  `work --plan`, `demo`) where each worker token executes only the tasks its
  advertised tools cover. `docs/recipes/mcp-gateway.md` covers reverse proxy
  and OAuth 2.1 topology, proxy header and SSE requirements, and per-agent
  tokens; LiveForge itself does not host a gateway or cloud service.
- Module development guide and example: `docs/recipes/module-development.md`
  documents the `core.Module` interface, hook registration, optional reload
  interfaces, and management endpoints, with a runnable
  `examples/modules/logpublisher` module and tests; modules are compiled in
  and there is no out-of-tree plugin loading.
- Reference patterns and local demo site: `docs/showcase.md` maps deployment
  patterns to existing recipes and examples and states that they are
  reference patterns, not customer deployments; `examples/demo-site/` is a
  local-only page that loads the official player from `/sdk/`.
- Japanese documentation: `README.ja.md`, `docs/ja/README.md`, and
  `docs/ja/quickstart.md`.
- Mobile SDK and native client integration guide: `docs/recipes/mobile-sdk.md`
  states that no native mobile SDK packages ship yet (thin iOS and Android
  wrappers around HLS/LL-HLS, WHEP, and HTTP-FLV are planned in `ROADMAP.md`)
  and records the contracts native apps use today: WebView embedding, endpoint
  discovery, native playback URLs, viewer and chat tokens, QoE beacons and
  CMCD, AIGC labels, and TLS.

### Changed

- The Docker image runs as unprivileged UID 10001 with `/data` as its home
  directory, and ships its sample configuration readable by the service group.

## [v0.1.0] - 2026-12-23

First tagged release. Highlights from the merged pull requests:

- Multi-protocol ingest and playback: RTMP (including Enhanced RTMP),
  RTSP/RTSP-over-HTTP, SRT, HTTP-FLV, HLS, LL-HLS, DASH, fMP4, WebRTC
  WHIP/WHEP, GB28181, and SIP.
- Management API, web console, RBAC with named tokens, audit trail, MCP control
  plane, and cluster relay.
- Recording and DVR, on-demand snapshot and clip capture, HLS WebVTT subtitles,
  burned subtitles, timed metadata, and audio dubbing renditions.
- Out-of-process AI pipelines: analysis backends, moderation rules and review
  queue, rolling transcripts, alarm enrichment, voice AI bridge, AIGC labeling,
  tenant quotas, and privacy consent controls.
- Runtime configuration sources, Prometheus metrics with optional OpenTelemetry
  GenAI histograms, and Go/Python/JavaScript SDK clients.
- Container images for linux/amd64 and linux/arm64 plus linux/darwin binaries
  for amd64 and arm64.

# Open Source and Enterprise Editions

LiveForge is released under the [MIT License](../LICENSE). This repository is the open-source edition: the streaming server, the protocols, the management API and console, the MCP control plane, the AI bypass contracts and examples, and the enterprise-readiness features listed below are all in this repository under MIT. There is no separate enterprise build, closed-source module, license key, or feature gate in the code.

This page records the boundary between the open-source core and any commercial offering so operators can plan deployments without wondering which capability will move behind a paywall.

## Open-source core

Everything in this repository is MIT. The main areas are:

| Area | Included in the open-source core |
| --- | --- |
| Protocols | RTMP, RTSP/RTSP-over-HTTP, SRT, HTTP-FLV, WebSocket-FLV, HLS/LL-HLS, DASH, fMP4, WebRTC WHIP/WHEP, GB28181, SIP |
| Media pipeline | GOP cache, relay and cluster, recording/DVR, replay library and signed share links, subtitles, timed metadata, playout and EPG, optional FFmpeg-based audio transcoding and dubbing renditions |
| Management | REST API and OpenAPI contract, web console (English and Simplified Chinese), RBAC, audit trail, audit SIEM export, OIDC console SSO, TOTP MFA, self-service API keys, tenant principals and quotas, billing statements, MCP control plane |
| Storage | Recording/DVR to local storage and S3 (`storage.s3`), artifact storage, capture, automatic highlights |
| AI bypass | External analysis, ASR, voice, dubbing, and chat-bot backend contracts; transcripts, moderation, AIGC labeling; the `examples/ai-backends/` and `examples/mcp/` reference clients |
| Deployment and supply chain | Dockerfile and Compose, Helm chart, Kubernetes manifests, systemd unit, release binaries and container images with SBOMs and cosign signatures |

SSO (OIDC), audit export to SIEM, and S3 recording/DVR storage were delivered in the open-source codebase and remain MIT. They are not moved behind a paywall, and no capability present in this repository is disabled by configuration to create a paid tier.

## Commercial offerings

There is no commercial edition or paid plan in this repository today. If a commercial offering is introduced, it adds operational and assurance artifacts around the open-source core rather than removing protocol or AI features from it:

| Offering | What it would package |
| --- | --- |
| Support SLA | Response-time commitments, named contacts, security-fix backports to a supported release line, and upgrade assistance |
| Compliance package | Deployment hardening reviews, security questionnaire responses, audit-evidence and log-retention templates, data-processing addendum templates, and SBOM and signature verification guidance. It documents a deployment; it is not a certification of the operator's compliance |
| Enterprise distribution | A vendor-validated, signed build of the same MIT source with assisted configuration for OIDC SSO, audit SIEM export, S3 storage, and tenant quotas, and optionally a long-term support branch |
| Managed hosting | Operated LiveForge instances, if the hosted evaluation below ever changes the decision |
| Training and onboarding | Workshops, SRS/MediaMTX migration assistance, and architecture reviews |

## Boundary commitments

- Core protocols and the AI bypass stay MIT: ingest, playback, relay, cluster, WebRTC, GB28181, SIP, the media pipeline, and the external-backend contracts for analysis, ASR, voice, dubbing, and chat bots are never closed-source.
- No feature removal: a commercial offering does not remove capabilities from this repository, add license checks, or disable features by configuration.
- Enterprise packaging is about support, assurance artifacts, and operations (SLA, compliance documentation, managed hosting, training), not about withholding the SSO, audit export, or S3 code that is already MIT.
- The MCP control plane and its client examples stay MIT; they are the integration surface for third-party agents.
- Changes to this boundary are announced in [CHANGELOG.md](../CHANGELOG.md) and the release notes (see [Release Notes and Versioning](releases.md)) before they take effect.

## Hosted demo and cloud evaluation

Decision: LiveForge does not operate a hosted demo instance or a managed cloud service today, and this repository contains no hosted endpoint, public demo URL, or cloud deployment. Nothing in the documentation points at one.

| Option | What it would take | Why it is not offered now |
| --- | --- | --- |
| Hosted demo | A publicly reachable deployment with TLS, authentication, a demo publisher, and abuse controls, plus an owner and budget for patching, monitoring, and incident response | A public streaming endpoint with open publishing or demo credentials invites abuse and needs continuous operations. The local demo stack (`examples/ai-backends/` and `deploy/compose/`) and the [quickstart](quickstart.md) give the same first-run experience without operating a shared service |
| Managed cloud | A multi-tenant control plane, per-tenant isolation, billing, support, SLAs, and a security program | It is a separate product with its own operations and compliance burden; self-hosting is the current deployment model and the project has no operations team for a shared service |
| Static showcase and local demo stack (current) | Static pages built from checked-in assets and the official player (see [Showcase](showcase.md)), plus the local Compose demo stack | No shared infrastructure, no credentials, and no operational burden; the static pages can be hosted anywhere later without changing the product |

Re-evaluate when at least one of these is true:

- a commercial support offering or managed-hosting partner exists that can own the operations, budget, and incident response;
- user research shows that self-hosting the quickstart is the main obstacle to evaluation;
- the project has an operations owner and a security program for a public multi-tenant service.

The status of this evaluation is tracked in [ROADMAP.md](../ROADMAP.md).

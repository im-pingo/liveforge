# LiveForge Roadmap

This is the public roadmap for LiveForge. It records what is planned next, what is under evaluation, and what is deliberately not planned. Shipped capabilities are not repeated here: see [docs/PROGRESS.md](docs/PROGRESS.md) for the source-aligned capability status and the Deferred Work table, and [CHANGELOG.md](CHANGELOG.md) for what each release contains. Versioning, release notes, and deprecation policy are in [docs/releases.md](docs/releases.md).

The roadmap is a direction, not a commitment or a schedule. Items move between sections as evidence changes, and anything not in a release is not available yet. The open-source and commercial boundary is described in [docs/editions.md](docs/editions.md).

## Recently delivered

The M10 product-design pass closed the AI-era product gaps identified in the 2026-12 review: the one-command AI demo stack, official player and SDK clients, console localization and AI Operations workspace, Helm/Kubernetes/systemd deployment assets, restream, S3 recording/DVR and replay library, AI content pipeline examples, viewer interaction, compliance productization, QoE observability, enterprise sign-in (OIDC SSO, TOTP MFA, API keys, tenant quotas), AI integration templates, the MCP control plane, content protection integration, the Kubernetes operator, the MCP gateway and multi-agent template, the open-source and enterprise boundary, this roadmap, release notes policy, the module development guide, the showcase and demo site, Japanese documentation, and the mobile SDK guide.

## Planned

- Native mobile SDK packages: thin iOS and Android wrappers around HLS/LL-HLS, WHEP, and HTTP-FLV playback. The integration guide is [docs/recipes/mobile-sdk.md](docs/recipes/mobile-sdk.md).
- A versioned Go module SDK: a supported package surface for `core.Module` implementations and an out-of-tree example module. The in-tree contract is described in [docs/recipes/module-development.md](docs/recipes/module-development.md).
- More translated guides beyond English, Simplified Chinese, and Japanese.

## Under evaluation

| Topic | Status |
| --- | --- |
| Hosted demo | Not offered. The evaluation and re-evaluation criteria are in [docs/editions.md](docs/editions.md); the static showcase and local demo stack are the current substitutes |
| Managed cloud | Not offered. A managed multi-tenant service would need its own operations, billing, and security program |
| MCP Apps and MCP Tasks | Watch list. go-sdk v1.9.1 has no Tasks API and no MCP Apps/UI extension support; re-evaluate when the SDK ships them and a client exercises them |
| Media over QUIC (MoQ) | Watch list. MoQ Transport is a draft, not an RFC; see the Deferred Work table in [docs/PROGRESS.md](docs/PROGRESS.md) |
| C2PA live video signing | Watch list. c2pa-rs keeps live video behind a feature flag; AIGC labeling remains the in-band mechanism |
| WHEP draft revisions | Implemented against draft-ietf-wish-whep-05; may change when a new draft or the RFC is published |
| DRM, forensic watermarking, geo-restriction, SSAI | Integration recipes exist ([docs/recipes/content-protection.md](docs/recipes/content-protection.md)); LiveForge does not implement DRM, watermarking, GeoIP, or ad stitching itself |

## Not planned

- In-process models or inference. AI runs through external backends and the documented HTTP contracts.
- Video transcoding beyond the external ffmpeg subprocess and the optional audio codec build tag.
- An agent framework or a general-purpose LLM gateway. LiveForge exposes MCP and HTTP APIs; agent orchestration belongs to the client.
- DRM license servers, forensic watermarking, GeoIP databases, and server-side ad stitching.
- Compliance certification claims. LiveForge ships labeling and audit features; it does not certify an operator's compliance.
- A hosted demo or managed cloud service shipped from this repository (see the evaluation above).

## Release notes and versioning

Every `v*` tag publishes GitHub Releases with the signed assets, SBOMs, and the merged pull request list, and the curated change record is kept in [CHANGELOG.md](CHANGELOG.md). The versioning, cadence, and deprecation policy is in [docs/releases.md](docs/releases.md).

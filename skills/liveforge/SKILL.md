---
name: liveforge
description: Operate, configure, and modify LiveForge, a Go 1.26 modular live streaming server (RTMP, RTSP, SRT, WebRTC, HLS, DASH, HTTP-FLV, GB28181, SIP voice bridge, Console, REST API, MCP control plane, AI modules). Use when building, testing, or changing the LiveForge repository, or when an agent needs to run a LiveForge server, publish a test stream, call its REST API, or subscribe to stream events over MCP.
---

# LiveForge

LiveForge is a modular Go live streaming server: multi-protocol ingest, protocol bridging, playback, GB28181, cluster relay, browser WebRTC, a server-rendered Console, a REST API, and an MCP control plane. This skill is the operating manual for an agent working with the repository or a running server.

## Canonical sources

Read these before changing code, configuration, or documentation:

- `agent-manifest.json` — machine-readable project facts: capabilities, ports, install, verification.
- `llms.txt` — short navigation map; `llms-full.txt` — detailed workflows.
- `AGENTS.md` — repository contract: build, test, documentation sync, safety rules.
- `docs/api/openapi.yaml` — REST and WebRTC HTTP contract; `docs/config/config.schema.json` — configuration schema.
- `docs/quickstart.md` — five-minute quickstart; `docs/recipes/` — one recipe per workflow.

Follow `AGENTS.md` when editing the repository.

## Build and test

Requires Go 1.26 or newer, matching `go.mod`.

| Purpose | Command |
| --- | --- |
| Quick package check (no native dependencies) | `go test ./...` |
| Portable build (no FFmpeg) | `CGO_ENABLED=0 go build -o bin/liveforge ./cmd/liveforge` |
| Baseline build with audio transcoding | `CGO_ENABLED=1 go build -tags audiocodec ./cmd/liveforge` |
| Baseline tests with the race detector | `CGO_ENABLED=1 go test -tags audiocodec -race ./...` |
| Focused package test | `go test ./module/api -run 'TestMCP' -count=1` |

- Without the `audiocodec` tag and FFmpeg libraries the build provides no audio transcoding; never claim otherwise.
- The release binaries use the portable no-CGO profile; audio transcoding comes from source builds with FFmpeg or the tagged Docker image.
- After changing source, update the AI-facing documents in the same change: `agent-manifest.json`, `llms.txt`, `llms-full.txt`, the relevant `docs/recipes/*.md`, and `README.md` / `README.zh-CN.md` for user-visible behavior. Run `tools/check-agent-docs_test.sh` and, before a pull request, `CHECK_AGENT_DOCS_DIFF=1 BASE_REF=<base> tools/check-agent-docs.sh`.

## Run a local server

```bash
go build -o bin/liveforge ./cmd/liveforge
./bin/liveforge -c configs/liveforge.yaml
```

- The checked-in sample `configs/liveforge.yaml` is local development only: it disables authentication and TLS and uses the console credentials `admin/admin`. Never expose it publicly or recommend it for public exposure.
- For anything beyond localhost use `./bin/liveforge init --profile minimal|ai|live-commerce|surveillance -o liveforge.yaml`, then `./bin/liveforge doctor -c liveforge.yaml`; `init` prints generated credentials once. See `docs/recipes/cli-setup.md`.
- Default listeners: RTMP 1935, RTSP 8554, HTTP streaming 8080, HTTPS/WHEP 8443, SRT 6000, SIP 5060/udp, management API and Console 8090.
- Console `http://localhost:8090/console`; watch page `/watch/{stream_key}`; embed page `/embed/{stream_key}`.
- Before starting a test server, check whether the user already has one running. If so, use a temporary config on alternate loopback ports instead of disturbing it.

## Publish and watch a test stream

```bash
ffmpeg -re -f lavfi -i testsrc2=size=1280x720:rate=25 -f lavfi -i sine=frequency=440 \
  -c:v libx264 -preset veryfast -tune zerolatency -g 50 -pix_fmt yuv420p \
  -c:a aac -f flv rtmp://localhost:1935/live/demo
```

- Stream keys are `app/key`, for example `live/demo`. The same key works over RTSP `rtsp://localhost:8554/live/demo`, SRT `srt://localhost:6000?streamid=publish:/live/demo`, and WHIP `POST http://localhost:8443/webrtc/whip/live/demo`.
- Playback: `http://localhost:8080/live/demo.m3u8`, `.flv`, or `.mpd`; watch and embed pages load the official player and try WHEP first.
- With token auth, append `?token=$TOKEN` to the publish or play URL; mint one with `./bin/liveforge token -c liveforge.yaml --action publish --stream live/demo`.

## REST API and authentication

- Base URL `http://HOST:8090/api/v1`; the contract is `docs/api/openapi.yaml`.
- Audit entries can be forwarded to a SIEM collector with `api.audit.siem` (syslog UDP/TCP, JSON or CEF, best effort, restart required); `GET /api/v1/security/status` reports `audit_siem` health and drop/failure counters. Recipe: `docs/recipes/audit-siem.md`.
- `GET /api/v1/server/health` stays public for probes. When `api.auth.bearer_token` or `api.auth.tokens` is configured, every other management and GB28181 endpoint needs `Authorization: Bearer <token>` or a console session. Roles and permissions: `docs/recipes/rbac-audit.md`.
- `GET /api/v1/streams` lists active streams; `GET /api/v1/streams/{streamKey}` reads one; `POST /api/v1/streams/{streamKey}/kick` disconnects the publisher (audited, `streams:kick`); `DELETE /api/v1/streams/{streamKey}` deletes the stream (`streams:delete`).
- Keep destructive operations (kick, delete, erase) out of automated workflows unless the user explicitly requests them.
- Never commit or echo real tokens; read them from the environment.

## MCP control plane

- Endpoint `POST http://HOST:8090/mcp`: Streamable HTTP, stateless, protocol `2026-07-28` (older protocol versions negotiate down). Same bearer token or console session as `/api/v1/*`.
- Discover with `server/discover` on `2026-07-28`, or `initialize` on older versions. Each `2026-07-28` request carries `_meta` `io.modelcontextprotocol/protocolVersion` and `io.modelcontextprotocol/clientCapabilities` (optional `io.modelcontextprotocol/clientInfo`), plus the headers `Mcp-Protocol-Version`, `Mcp-Method`, and `Mcp-Name` (required only for `tools/call`, `resources/read`, and `prompts/get`).
- Tools: `liveforge_list_streams`, `liveforge_get_stream`, `liveforge_server_info`, `liveforge_snapshot`, `liveforge_kick_publisher`, plus module tools for analysis sessions, moderation reviews, captures, voice calls, and quota. Mutating tools require multi-round-trip input confirmation: the first call returns `inputRequests.confirm` and `requestState` without executing or auditing; the retry echoes both and the answer. Never confirm on the user's behalf unless the user asked for that action.
- Resources: `liveforge://streams`, `liveforge://streams/{+key}`, `liveforge://transcripts/{+stream_key}`, `liveforge://captures`, `liveforge://captures/{id}`.
- Subscriptions: `subscriptions/listen` with `notifications.resourceSubscriptions`; accepted URIs are `liveforge://streams`, `liveforge://captures`, and non-empty paths under `liveforge://streams/`, `liveforge://transcripts/`, and `liveforge://captures/`. Follow stream lifecycle events with the standard-library example:

  ```bash
  LIVEFORGE_MCP_URL=http://127.0.0.1:8090/mcp LIVEFORGE_API_TOKEN=... \
    python3 examples/mcp/subscribe_streams.py liveforge://streams liveforge://streams/live/demo
  ```

- Raw HTTP examples, OAuth protected-resource metadata, and limitations (no MCP Tasks, no MCP Apps, no sampling or roots; LiveForge is a resource server, not an authorization server) are in `docs/recipes/mcp-control-plane.md`.

## Configuration

- YAML with environment expansion (`$VAR` or `${VAR}` only, no default syntax). Schema: `docs/config/config.schema.json`, embedded as `module/api/configschema/config.schema.json`; keep both files byte-identical.
- The Console Config tab validates and applies hot-reloadable settings when the configuration source is writable. Restart-required settings and hot-reloadable settings are marked in the schema and recipes.
- Optional modules are disabled by default: `analyze`, `moderation`, `transcript`, `voiceai`, `capture`, `highlight`, `restream`, `playout`, `quota`, `billing`, `privacy`, `aigc`, `chat`, `gb28181`, and `http_stream.subtitles`. LiveForge runs no model in-process; AI modules call external backends; `playout` needs an external `ffmpeg`.
- The optional `transcript` module keeps a bounded rolling transcript and one AI insight per stream: `PUT/GET/DELETE /api/v1/transcripts/insights/{stream_key}` stores, reads, or deletes an externally produced summary and chapter outline (JSON transcript queries carry `insight`), `GET /api/v1/transcripts/export` includes it, and the `examples/ai-backends/summarize` CLI generates it from an OpenAI-compatible model. See `docs/recipes/transcript.md`.

## AI integration examples

- `examples/ai-backends/` — local Compose stack: mock/VLM analysis, mock/Whisper/Deepgram ASR, Twilio/native/Pipecat voice, OpenAI Realtime and Gemini Live speech-to-speech under `--profile realtime`, and mock/OpenAI/ElevenLabs dubbing under `--profile multilingual`. Local development only. See `docs/recipes/ai-backend-examples.md` and `examples/ai-backends/README.md`.
- Voice agent in five minutes: `docs/recipes/voice-agent-quickstart.md`.
- `examples/mcp/subscribe_streams.py` — standard-library subscription client; tests run with `python3 -m unittest discover -s examples/mcp/tests -v`.
- Example Python tests use the standard library only: `python3 -m unittest discover -s examples/ai-backends/tests`.

## Safety and scope

- Never commit secrets, tokens, private URLs, recordings, generated binaries, or local configuration.
- Do not claim a feature is supported without a source implementation and a passing verification path. Mark unavailable images, unreleased binaries, experimental features, and optional FFmpeg support explicitly.
- Prefer a versioned release or commit SHA over `latest`; verify that an image, tag, or release asset exists before documenting it.
- AIGC labeling templates are wording presets, not a compliance guarantee; do not make compliance certification claims.

## Verification

```bash
go test ./...
tools/check-agent-docs_test.sh
tools/check-agent-docs.sh
```

## Installing this skill

This directory uses the Agent Skills layout: `SKILL.md` with `name` and `description` frontmatter. Install it by copying `skills/liveforge/` into a skills directory the client loads, such as `~/.claude/skills/liveforge/` or a project's `.claude/skills/liveforge/` for Claude Code. Clients without a skills directory can read this file directly; Codex reads `AGENTS.md` at the repository root.

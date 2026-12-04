# LiveForge Non-Simulcast Closure Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Close every actionable non-Simulcast optimization, capability, recording workflow, release verification, and documentation gap with source behavior, focused tests, and a repeatable verification path.

**Architecture:** Preserve the existing module boundaries. Recording admission remains pattern-based and generation-bound, performance work must reduce hot-path contention or add bounded evidence without weakening fail-closed behavior, and codec support is reported as a capability matrix rather than inferred from a successful signaling response. The final acceptance loop records environment-dependent skips explicitly and leaves only WebRTC Simulcast deferred.

**Tech Stack:** Go 1.26, existing core/EventBus/ring/transcode modules, SIP/GB28181/RTSP transports, embedded Console, JSON Schema/OpenAPI, shell verification, Go race detector, and optional FFmpeg-tagged builds.

**Spec:** `docs/superpowers/plans/2026-08-25-liveforge-completion-loop.md`, `docs/TECHNICAL-RISKS.md`, and `AGENTS.md`.

## Global Constraints

- WebRTC Simulcast layer selection and automatic pausing remain the only deferred runtime feature.
- Every production behavior change follows TDD: focused failing test, expected RED output, minimal implementation, GREEN and race verification.
- Preserve the user's uncommitted `configs/liveforge.yaml` change and all unrelated workspace files.
- Do not commit recordings, binaries, coverage output, secrets, or local smoke configuration.
- Every source/config/API behavior change updates the corresponding Agent/user documentation in the same change.
- Optional FFmpeg support remains conditional on `CGO_ENABLED=1`, `-tags audiocodec`, and FFmpeg development libraries.

### Task 1: Make recording configuration safe for GB28181 workflows

**Files:**
- Modify: `config/config.go`, `config/loader.go`, `module/record/storage.go` only if the failing test requires path normalization.
- Test: `config/config_test.go`, `module/record/storage_test.go`, `module/record/record_test.go`.
- Modify: `configs/liveforge.yaml` only with explicit user-owned config preservation; prefer documenting the recommended GB28181 pattern instead.
- Modify: `docs/recipes/recording-dvr-management.md`, `docs/config/config.schema.json`, `README.md`, `README.zh-CN.md`, `llms.txt`, `llms-full.txt`, `agent-manifest.json`, `docs/PROGRESS.md`, and `docs/TECHNICAL-RISKS.md`.

**Interfaces and invariants:** Normal GB28181 inbound streams use `{gb28181.stream_prefix}/{channel_id}` and must be recordable when the configured pattern matches. Leading `~` is either expanded consistently to the process user's home directory or rejected with a clear validation error; no silent literal `~/...` storage root is allowed. Active files remain `.partial` and become listable only after a matching publish-stop finalizes them.

- [x] Add a failing integration regression that starts a GB28181 publisher with the configured prefix, emits media, and proves Record creates an active session only when the pattern matches.
- [x] Add a failing path test for the chosen tilde policy and a status/diagnostic assertion for the resolved storage root.
- [x] Implement the minimal normalization/validation and operator-facing diagnostics.
- [x] Verify focused/race recording, GB28181, and config tests, then sync all docs and sample guidance.

### Task 2: Close measurable hot-path and capacity risks

**Files:**
- Modify: owning files under `core/`, `module/cluster/`, `module/sipgateway/`, `module/gb28181/`, and `config/runtime/` only where a RED benchmark or race test identifies a real regression.
- Test: add bounded multi-stream/multi-subscriber/transcode/relay/config benchmarks and stress tests beside the owning packages.
- Modify: `docs/TECHNICAL-RISKS.md`, `docs/PROGRESS.md`, `agent-manifest.json`, `llms-full.txt`, `README.md`, and `README.zh-CN.md` with exact commands and results.

**Interfaces and invariants:** Do not trade correctness for allocations. Reader ownership, generation checks, overwrite fail-closed behavior, bounded metric labels, serialized source I/O, and terminal ordering remain unchanged. A risk can be marked closed only when the implementation and a repeatable test/benchmark prove the claimed bound; otherwise record the precise residual as an explicit operational limit.

- [x] Add RED tests/benchmarks for `PERF-003`, `PERF-004`, `PERF-005`, `PERF-006`, and `PERF-008` using real ring/transcode/relay paths and bounded inputs.
- [x] Implement only improvements justified by those failures, keeping benchmark fixtures deterministic and excluding kernel/network timing from claims.
- [x] Run race stress and long-duration protocol soak where the environment supports it; record skips and limits rather than waiving them.
- [x] Reclassify each risk item from evidence, not optimism.

### Task 3: Complete codec capability and cross-protocol verification

**Files:**
- Modify: `module/api/handler.go`, protocol capability/status structures, and Console rendering only when tests identify a missing or misleading capability state.
- Test: `test/integration/`, `module/record/`, `module/dvr/`, `module/sipgateway/`, `module/gb28181/`, and `module/webrtc/` capability matrix tests.
- Modify: OpenAPI/schema and all synchronized docs listed in `AGENTS.md`.

**Interfaces and invariants:** AAC/H.265 and G.711/Opus/MP3 combinations explicitly report supported, FFmpeg-required, video-only fallback, or codec mismatch. Unsupported combinations fail before or at the documented admission boundary and never masquerade as successful playback/recording.

- [x] Add RED matrix cases for AAC/H.265, G.711/Opus/MP3, portable no-CGO fallback, and tagged FFmpeg paths.
- [x] Implement missing capability reporting or fail-closed status transitions.
- [x] Run the 60-second Chromium matrix when H.264-capable Chromium is available and the Pion matrix unconditionally; capture environment skips explicitly.
- [x] Synchronize FUNC-002 through FUNC-005 status and runnable recipes.

### Task 4: Release, smoke, documentation, and whole-branch acceptance loop

**Files:**
- Modify: `.github/workflows/ci.yml`, `.github/workflows/release.yml`, release/operations recipes, and status ledgers only when verification finds a mismatch.
- Create/update: ignored SDD evidence under `.superpowers/sdd/2026-09-03-liveforge-nonsimulcast-closure/`.

**Interfaces and invariants:** CI action majors remain Node 24-compatible, release claims name only artifacts the workflow can produce, authenticated smoke covers all documented management surfaces, and the complete docs checker passes after every source change.

- [x] Run focused suites, `go test ./...`, `go test -race ./...`, `go vet ./...`, portable cross-compiles, and FFmpeg-tagged build/race suites when available.
- [x] Run authenticated loopback smoke with recording/DVR and SIGHUP/SIGTERM lifecycle checks; do not expose credentials or store them in tracked files.
- [x] Run browser Console acceptance for all seven tabs and hostile identifiers when the browser runtime is available.
- [x] Audit every non-Simulcast item for source, tests, docs, and a runnable verification command; update ledgers and commit only verified changes.

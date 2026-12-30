# LiveForge Agent Contract

This file is the repository contract for coding agents, including Codex, Claude Code, and other automated contributors.

## Read before changing code

1. Read `agent-manifest.json` for the current machine-readable project facts.
2. Read `llms.txt` for the short navigation map.
3. Read `llms-full.txt` and the linked recipe when the task changes runtime behavior, build requirements, an API, or configuration.
4. Inspect the relevant source and tests. Do not infer support from names, stale plans, or an unverified README claim.

`skills/liveforge/SKILL.md` is the Agent Skill operating manual for clients that load Agent Skills; it summarizes build, run, API, MCP, configuration, and example workflows and points back to these canonical sources. Keep it in sync when those workflows change. Clients without skills support can read it directly; Codex reads this file.

## Documentation synchronization is mandatory

Every source change must include an explicit documentation impact check. A behavior, protocol, API, configuration, build, dependency, security, or release change must update the corresponding AI-facing documentation in the same change:

- Update `agent-manifest.json` when capabilities, prerequisites, ports, install methods, security posture, support status, or verification commands change.
- Update `llms-full.txt` when a user or agent needs new project facts or a new workflow.
- Update `llms.txt` when a top-level project description or discovery link changes.
- Update `README.md` for user-visible behavior and quick starts. Maintained Simplified Chinese documentation lives in `README.zh-CN.md` and `docs/zh-CN/`; update it with the English README and `docs/` when quick starts, the console, configuration, deployment, migration, or AI operations change.
- Update `docs/api/openapi.yaml` for REST or WebRTC HTTP contract changes.
- Update `docs/config/config.schema.json` and a recipe for configuration changes.
- Add or update a recipe under `docs/recipes/` for a new supported workflow.
- Update `AGENTS.md` when the build, test, review, or documentation contract changes.

Do not claim a feature is supported until there is a source implementation and a passing verification path. Mark unavailable Docker images, unreleased binaries, experimental features, and optional FFmpeg support explicitly.

## Language

- Maintain all checked-in source, comments, UI text, test fixtures, and documentation in English, except dedicated localization files: console dictionaries under `module/api/static/console-i18n.<locale>.js` and localized documentation such as `README.<locale>.md` or `docs/<locale>/`.
- Do not add non-English text to general source, comments, test fixtures, or documentation, and do not conceal it through Unicode escapes or HTML entities. Use non-CJK inputs when a test needs non-ASCII coverage, except tests that verify a localization file.
- Localization dictionaries map the English source strings to the target language; English remains the source language and fallback for every other file.
- Keep commit messages in English.

## Build and test rules

- The module requires Go 1.26 or newer, as declared by `go.mod`.
- The baseline build and test use the `audiocodec` build tag and require FFmpeg development libraries:
  `CGO_ENABLED=1 go build -tags audiocodec ./cmd/liveforge`
  `CGO_ENABLED=1 go test -tags audiocodec -race -coverprofile=coverage.out -covermode=atomic ./...`
- The no-native-dependency quick package check is `go test ./...`; it skips FFmpeg-tagged transcoding integration tests.
- A build without the `audiocodec` tag is valid for deployments that do not need audio transcoding. It must not be described as providing audio transcoding.
- Release binaries are built with the portable no-CGO profile; audio transcoding is available in source builds with FFmpeg or in the tagged Docker image.
- Run `tools/check-agent-docs_test.sh` after every change. Run `tools/check-agent-docs.sh` with `CHECK_AGENT_DOCS_DIFF=1` in CI or before opening a pull request.
- Run focused package tests for the changed module, then the tagged baseline suite when the environment has Go 1.26 and FFmpeg available.
- The source-only Loop Engineering executor is built with `CGO_ENABLED=0 go build -o bin/lf-loop ./tools/lf-loop`. Verify changes with `CGO_ENABLED=0 go test ./internal/loopexec ./tools/lf-loop -count=1`; see `docs/recipes/loop-executor.md`. Its portable profile does not replace tagged/race/browser gates. Tasks are trusted local argv, reports in ignored `.lf-loop/` are private, and a passed report proves only its declared checks. Do not edit source during a run; direct cluster test processes do not participate in its repository lock.
- After code changes, build the Linux/macOS verifier with `CGO_ENABLED=0 go build -o bin/lf-verify ./tools/lf-verify`, then run `bin/lf-verify run` for the serial feature and local performance gate; see `docs/recipes/project-verification.md`. It requires Go 1.26, FFmpeg development libraries and Chrome/H.264, builds a fresh tagged server, checks exact manifest feature anchors in the tagged race/coverage suite, runs `tools/check-review-regressions.sh`, and compares five benchmark samples only on the calibrated Apple M1 Pro/Go 1.26.0 host. An uncalibrated host cannot establish an excellent performance conclusion. Reports are private under ignored `.lf-loop/verify-runs/`. The verifier shares `lf-loop`'s repository lock and invalidates a result when its before/after source snapshots differ; direct test processes and edits outside those boundary observations remain outside the lock. Keep independent agent review after each development round; the tool does not perform that review.
- CI enables `LIVEFORGE_REQUIRE_BROWSER=1`: required Console and tagged media browser checks must fail, rather than skip, when Chrome/H.264 is unavailable or `-short` excludes them. Use `tools/check-review-regressions.sh` for the bounded concurrency, backpressure, fuzz, and browser soak gate. Do not run separate cluster test binaries concurrently because legacy fixtures share ports.
- Browser tests honor `CHROME_BIN`; CI sets `/usr/bin/google-chrome` and reports its version because chromedp otherwise prefers the runner's Chromium build without H.264. An unset value preserves local browser discovery; an invalid explicit path never falls back and must fail in required-browser mode.
- CI passes the just-built executable through `LF_BINARY` so the origin-edge subprocess test runs. For local full integration, set `LF_BINARY` to an absolute path to a current build; ordinary package checks may skip this external-process test when no binary is discoverable.
- GitHub Actions workflows must use action versions whose declared runtime is Node 24 or newer. Keep the current Node 24-compatible majors in `.github/workflows/ci.yml`, `.github/workflows/release.yml` and `.github/workflows/vulncheck.yml`; do not restore deprecated Node 20 action versions or add `ACTIONS_ALLOW_USE_UNSECURE_NODE_VERSION`.
- CI's agent-documentation and new-code lint gates diff against the revision printed by `tools/ci-baseline.sh`: the target branch for pull requests, and the branch tip before the push (`github.event.before`) for pushes, falling back to `HEAD^`. A push carrying several commits is therefore checked as a whole. Run `tools/ci-baseline_test.sh` after changing that script.
- `.github/workflows/vulncheck.yml` runs `govulncheck` v1.10.0 against the portable and `audiocodec` builds on pull requests, `main` pushes, a weekly schedule and manual dispatch; a vulnerability reachable from LiveForge code fails it. Before changing dependencies, run `go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...` and the same command with `-tags audiocodec`.

## Safety and review rules

- The sample configuration is for local development. It disables authentication and TLS and uses the development console credentials `admin/admin`; never recommend it for public exposure.
- When `api.auth.bearer_token` is configured, management and GB28181 API endpoints require a bearer token or console session; `GET /api/v1/server/health` remains public for probes.
- Never commit secrets, tokens, private URLs, recordings, generated binaries, or local configuration.
- Keep destructive API operations such as stream deletion and publisher kicking out of automated workflows unless the user explicitly requests them.
- Prefer a versioned release or a commit SHA over `latest`. Verify that an image, tag, or release asset exists before documenting it as available.
- Preserve the repository's existing module boundaries and add tests for behavior changes.

## Pull request checklist

- [ ] Source behavior and tests are updated.
- [ ] The relevant AI-facing documents are updated in the same change.
- [ ] `agent-manifest.json` is valid and agrees with `go.mod`.
- [ ] `tools/check-agent-docs_test.sh` passes.
- [ ] Build, focused tests, and baseline tests were run or their environment blocker is recorded.
- [ ] Security, optional dependencies, and release availability are stated accurately.

# Contributing to LiveForge

Thanks for helping improve LiveForge. This guide covers the workflow for
issues, pull requests, tests, and documentation. Coding agents should also read
[`AGENTS.md`](AGENTS.md), which is the repository contract for automated
contributors.

## Reporting issues

- Search existing issues before opening a new one.
- Use the issue templates for bug reports and feature requests.
- Include the LiveForge version (`liveforge version`), operating system,
  Go version if building from source, and the relevant configuration with
  secrets removed.
- For security problems, do not open a public issue; follow
  [`SECURITY.md`](SECURITY.md).

## Development setup

Requirements:

- Go 1.26 or newer (`go.mod`).
- FFmpeg development libraries (`libavcodec`, `libswresample`, `libavutil`) for
  the `audiocodec` build tag, or the vendored static libraries under
  `third_party/ffmpeg` on macOS.
- Chrome/Chromium for console browser tests (optional locally, required in CI
  through `CHROME_BIN`).

Baseline build and test:

```sh
CGO_ENABLED=1 go build -tags audiocodec ./cmd/liveforge
CGO_ENABLED=1 go test -tags audiocodec -race -coverprofile=coverage.out -covermode=atomic ./...
```

The no-native-dependency quick check is `go test ./...`; it skips
FFmpeg-tagged transcoding integration tests. A build without the `audiocodec`
tag does not include audio transcoding and must not be described as doing so.

## Making changes

1. Fork the repository and create a branch from `main` with a descriptive name
   such as `feat/...`, `fix/...`, or `docs/...`.
2. Keep changes focused. Preserve the existing module boundaries under
   `module/`, `core/`, `config/`, and `pkg/`.
3. Add or update tests for behavior changes. Bug fixes should include a test
   that fails without the fix.
4. Update documentation in the same change. Documentation synchronization is
   mandatory; see the next section.
5. Use English for source, comments, UI text, tests, documentation, and commit
   messages. Localized files are limited to console dictionaries under
   `module/api/static/console-i18n.<locale>.js`, `README.<locale>.md`, and
   `docs/<locale>/`.

## Documentation synchronization

Every source change must include an explicit documentation impact check. Update
the relevant files in the same pull request:

- `agent-manifest.json` when capabilities, prerequisites, ports, install
  methods, security posture, support status, or verification commands change.
- `llms-full.txt` for new project facts or workflows, and `llms.txt` for
  top-level descriptions or discovery links.
- `README.md` for user-visible behavior and quick starts.
- `docs/api/openapi.yaml` for REST or WebRTC HTTP contract changes.
- `docs/config/config.schema.json` and a recipe under `docs/recipes/` for
  configuration changes.
- `AGENTS.md` when the build, test, review, or documentation contract changes.

Run the documentation checks after every change and before opening a pull
request:

```sh
tools/check-agent-docs_test.sh
CHECK_AGENT_DOCS_DIFF=1 BASE_REF=$(git merge-base HEAD main) tools/check-agent-docs.sh
```

Do not document a feature, image, or binary as available until a source
implementation and a passing verification path exist. Prefer a versioned
release tag or commit SHA over `latest`, and verify that an image, tag, or
release asset exists before referencing it.

## Pull requests

- Fill in the pull request template, including the tests you ran and the
  documentation you updated.
- Keep pull requests small enough to review; split unrelated changes.
- CI runs the documentation checks, unit and browser tests, race detection,
  lint, and vulnerability scanning. Address failures before requesting review.
- Never commit secrets, tokens, private URLs, recordings, generated binaries,
  or local configuration.
- Keep destructive operations such as stream deletion and publisher kicking
  out of automated workflows unless explicitly requested.

## Commit messages

Use conventional prefixes with an English description:

```text
<type>: <description>

<optional body>
```

Common types: `feat`, `fix`, `refactor`, `docs`, `test`, `chore`, `perf`, `ci`.

## Code of conduct

Participation is governed by [`CODE_OF_CONDUCT.md`](CODE_OF_CONDUCT.md).

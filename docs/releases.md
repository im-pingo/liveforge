# Release Notes and Versioning

This page describes how LiveForge versions releases, where release notes are published, and how deprecations are handled. The curated history of every release is in [CHANGELOG.md](../CHANGELOG.md); artifact verification commands are in [Release Verification](recipes/release-verification.md).

## Versioning

- LiveForge uses [Semantic Versioning](https://semver.org/): tags are `vMAJOR.MINOR.PATCH`.
- The project is pre-1.0 (`v0.x`). Minor releases may include breaking changes; every breaking change is listed under `Changed` or `Removed` in [CHANGELOG.md](../CHANGELOG.md) and called out in the release notes. After 1.0, breaking changes follow normal Semantic Versioning.
- A release exists only when a `v*` tag completes the Release workflow: it builds and signs the container images and binaries, generates the SBOMs, and creates the GitHub Release. Until then, build from a checked-out commit.
- Pin a version or commit SHA rather than a floating tag. The project does not recommend `latest` for production.

## Release notes

- **GitHub Releases** are the release notes for a tag. GitHub generates the merged pull request and commit list since the previous tag, and the release attaches the Linux and macOS binaries, `SHA256SUMS`, cosign signature bundles, and SPDX SBOMs.
- **CHANGELOG.md** is the curated, human-written record. It follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) with the sections `Added`, `Changed`, `Deprecated`, `Removed`, `Fixed`, and `Security`. The `Unreleased` section collects changes between releases; when a release is cut, the section becomes the new version heading with its date.
- A release entry states what changed, upgrade notes for any breaking change, deprecations with their replacement, and verification pointers. Do not claim an artifact exists before the tagged workflow has completed; see [Release Verification](recipes/release-verification.md).

## Cadence and support

- There is no fixed calendar. A release is cut when a coherent set of verified changes is ready.
- Security fixes are provided for the latest tagged release on `main`; older releases are not maintained. See [SECURITY.md](../SECURITY.md).
- Tags are immutable. Never re-tag or reuse a failed tag; publish a new patch version after fixes.

## Deprecation policy

- A deprecation is announced in `CHANGELOG.md` under `Deprecated` and in the release notes, naming the replacement and the earliest release that may remove it.
- Deprecated configuration keys and API fields keep working during the announced window. The legacy `auth.api.bearer_token` location is migrated only when `api.auth.bearer_token` is empty, and the current path wins when both are set; see [docs/PROGRESS.md](PROGRESS.md).
- Removal happens only in a later release after the announced window and is listed under `Removed`.
- Protocol support follows the same rule: WHIP is RFC 9725; WHEP follows draft-ietf-wish-whep-05 and may change when a new draft or the RFC is published, as tracked in the Deferred Work table of [docs/PROGRESS.md](PROGRESS.md).

## Release checklist

Use [Release Verification](recipes/release-verification.md) (`docs/recipes/release-verification.md`) for the pre-release gates, artifact checks, and rollback steps. The AI-facing documentation gates (`tools/check-agent-docs_test.sh` and `CHECK_AGENT_DOCS_DIFF=1 tools/check-agent-docs.sh`) run before tagging, and the changelog entry must exist in `CHANGELOG.md` before the GitHub Release is created.

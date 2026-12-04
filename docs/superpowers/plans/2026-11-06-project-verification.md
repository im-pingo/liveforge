# Project Verification Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add a serial feature and local performance verification command with an honest, machine-readable conclusion.

**Architecture:** A Go CLI loads a checked-in feature matrix, executes existing repository gates serially, parses Go JSON test events and benchmark output, and writes private logs plus a summary. Pure parsers and evaluators have table tests; the actual run supplies final evidence.

**Tech Stack:** Go 1.26 standard library, existing Go tests and shell regression gate.

**Spec:** `docs/superpowers/specs/2026-11-06-project-verification-design.md`

## Global Constraints

- Keep checked-in text in English and reports under ignored `.lf-loop/` or outside the repository.
- Use `CGO_ENABLED=1` and `audiocodec` for the baseline, with Go race and required Chrome/H.264 browser checks.
- Run cluster-related test binaries serially; pass the freshly built binary via `LF_BINARY`.
- Synchronize `AGENTS.md`, manifest, `llms-full.txt`, README, and a verification recipe.

## Review Focus

- A manifest area added without a matrix entry must fail parity validation.
- A required test that skips, disappears, or never finishes must not pass.
- A benchmark with missing samples or malformed units must not pass.
- A slower local median must fail the performance gate; a different host must be uncalibrated.
- An interrupted command must leave a nonpassing report with its logs.

---

### Task 1: Evidence evaluators and matrix

**Files:** Create `tools/lf-verify/verify.go`, `tools/lf-verify/matrix.json`, `tools/lf-verify/verify_test.go`.

**Interfaces:** `validateMatrix(manifest, matrix) error`, `evaluateTests(events, matrix)`, and `evaluateBenchmarks(output, host)` produce explicit area and performance statuses.

- [ ] Write failing tests for parity, skip/missing/unfinished tests, malformed and slow benchmarks, and uncalibrated hosts.
- [ ] Run `go test ./tools/lf-verify -count=1` and confirm the intended failures.
- [ ] Implement the smallest parser/evaluator and checked-in matrix that passes those tests.
- [ ] Run focused tests and request an independent agent review and test.

### Task 2: Serial runner and report

**Files:** Create `tools/lf-verify/main.go` and runner tests in `tools/lf-verify/main_test.go`.

**Interfaces:** `runCLI(ctx, args, stdout, stderr) int` orchestrates build, full tagged race/coverage suite, review regressions, benchmarks, and report persistence.

- [ ] Write failing tests for command planning, failure classification, and private report output.
- [ ] Implement serial execution and bounded logs; do not run commands concurrently.
- [ ] Run focused tests and request an independent agent review and test.

### Task 3: Documentation and live gate

**Files:** Modify `AGENTS.md`, `agent-manifest.json`, `llms-full.txt`, `README.md`; create `docs/recipes/project-verification.md`.

- [ ] Document exact command, host budget, conclusion semantics, and limitations.
- [ ] Run documentation checks and the new full gate on the current machine; fix any real failure and rerun.
- [ ] Run the repository build and focused tests; request an independent final review and test.

# Project Verification Design

## Intent

Give contributors one repeatable, evidence-backed answer to two questions after each code change: whether the declared features work, and whether selected media hot paths meet a local development-machine budget. The report must identify what ran, what failed or skipped, and what remains outside the evidence.

## Scope and constraints

- Preserve the existing Go test suite, browser matrix, review regression gate, and tagged FFmpeg build as the sources of functional evidence.
- Cover every capability and operation key currently declared in `agent-manifest.json` with at least one exact passing test. The matrix is a minimum feature map, not a claim that every branch or Go function is exercised.
- Run checks serially because legacy cluster fixtures share ports. Build the server first and pass its absolute path through `LF_BINARY`; require browser checks rather than accepting a browser skip.
- Record a coverage profile and its total statement percentage. A package without test files is still compiled by the build; it is not represented as covered.
- Run selected existing benchmarks five times at 200 ms per sample. Compare the median `ns/op` and `allocs/op` with checked-in budgets only on Darwin/arm64, Apple M1 Pro, Go 1.26.0. Other machines get an explicit uncalibrated result. A passing local budget means no selected hot-path regression; it does not establish production capacity or end-to-end latency.
- Store JSON evidence and command logs privately under ignored `.lf-loop/`. Do not print secrets or commit reports.
- Share the Git-common-directory lock with `lf-loop` and compare before/after source snapshots. A changed snapshot invalidates the run; direct test processes and changes restored between observations remain outside this evidence boundary.
- A failed, skipped, missing, malformed, or unfinished required test prevents a positive functional conclusion. A failed regression command or failed build does likewise. Environment errors are reported distinctly and never marked passing.

## Interface

Build the Linux/macOS verifier with `CGO_ENABLED=0 go build -o bin/lf-verify ./tools/lf-verify`, then run `bin/lf-verify run` for the full serial gate and a JSON report. `-out` chooses an external or ignored output directory. The report lists each command, its status and log path, every matrix area and required test, coverage, benchmarks and samples, and separate functional and performance conclusions. Exit zero means required functional evidence passed and the calibrated local performance budget passed; an uncalibrated host exits zero only if functional evidence passed while explicitly reporting that performance cannot be judged. Failed verification exits one; command or environment inability exits two.

## Boundaries

The feature map covers the current manifest keys and is checked for parity on every run. Full-suite and browser regression commands catch failures beyond the named anchors. Reported coverage is statement coverage, not proof of all possible behavior. Benchmarks use in-process or loopback fixtures and cannot certify multi-host throughput, subscriber scale, or user-visible latency.

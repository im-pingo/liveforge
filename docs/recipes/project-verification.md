# Project Verification

Run the full serial gate after each development round from the Linux/macOS repository checkout:

```bash
go test ./tools/lf-verify -count=1
CGO_ENABLED=0 go build -o bin/lf-verify ./tools/lf-verify
bin/lf-verify run
```

The machine needs Go 1.26 or newer, the FFmpeg development libraries for the `audiocodec` build, and Chrome with H.264 support. Set `CHROME_BIN` to an executable path if automatic discovery selects the wrong browser. An invalid explicit path or recognized missing native build library is an environment block. The command builds a fresh tagged server, passes its absolute path as `LF_BINARY`, discovers packages with test files, and runs the tagged race/coverage suite with required browser mode. It then runs `tools/check-review-regressions.sh` and the benchmarks, all serially because cluster fixtures share ports. It uses the same Git-common-directory lock as `lf-loop` and rejects a report when before/after source snapshots differ. This lock does not control direct test processes or source edits; do not edit source while it runs or start another cluster test process concurrently. Changes restored between the two snapshots are not detectable.

Each run writes `report.json`, command stdout/stderr logs, the current server binary, and `coverage.out` in a new private directory under ignored `.lf-loop/verify-runs/`. `-out /external/directory` chooses another private parent. Do not commit or publish these logs without reviewing them for sensitive output. The built binary exits 0 for passing required functional checks and either passing calibrated performance or an explicitly uncalibrated host; 1 for failed checks; 2 when execution is blocked. `go run` wraps nonzero program exits as shell exit 1, so automation should invoke the built binary. Read both conclusions in the report: exit 0 on an uncalibrated host does **not** mean performance is excellent.

The checked-in [feature matrix](../../tools/lf-verify/matrix.json) must match every capability and operation ID in `agent-manifest.json`. Every named test must run and pass, and each owning package must finish. Missing, skipped, failed, or unfinished anchors are nonpassing. Direct `internal/rtspwire` tests cover the shared RTSP framing reader so every tagged source package has test files. The `internal/localfs` tests now exercise the normal recording-file lifecycle and verify that pinned directories do not follow replacement or child symlinks. GB28181 management read tests verify device, channel, and session responses and are required operation anchors. The full suite and review regression gate must also exit successfully. The report includes every skipped test and the measured statement coverage percentage. Named anchors, passing packages, and coverage percentage do not establish 100% branch or function coverage; all claimed feature areas are tied to a passing path, while other branches require their own tests when changed.

## Local performance budget

On **Apple M1 Pro, macOS arm64, Go 1.26.0**, the command takes five samples per benchmark at `-benchtime=200ms`, records `ns/op`, `B/op`, and `allocs/op`, and compares the median time and allocation count below. A missing or malformed sample fails. A different CPU, OS, architecture, or Go version is `uncalibrated` even if the benchmarks run.

| Hot path | Maximum median ns/op | Maximum median allocs/op |
| --- | ---: | ---: |
| Stable Stream ingress | 150 | 0 |
| Bitrate-limited Stream ingress | 200 | 0 |
| Shared transcode reader admission | 10,000 | 40 |
| RTMP H.264 relay | 350 | 4 |
| RTMP AAC relay | 180 | 4 |
| RTSP single-NAL relay | 3,500 | 12 |
| RTSP FU-A relay | 8,500 | 30 |
| SIP outbound RTP | 12,000 | 5 |
| GB28181 outbound RTP | 16,000 | 9 |

The budgets are conservative ceilings above the current M1 Pro measurements. `excellent_local` means these selected paths met this machine's budgets; it does not prove production concurrent-stream capacity, subscriber scale, cross-host throughput, or end-to-end latency. The Stream and RTMP/RTSP fixtures use in-process writers, while SIP/GB28181 use local UDP. For deployment sizing, repeat realistic multi-client load tests on the target hardware and network.

The verifier complements `lf-loop`: both use the same repository lock and source-bound evidence, while this command runs the full feature and local performance gate. Independent code review remains a separate required step.

// lf-verify runs the declared feature and local performance gates serially.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/im-pingo/liveforge/internal/loopexec"
)

//go:embed matrix.json
var matrixBytes []byte

type Command struct {
	ID      string
	Args    []string
	Env     []string
	Timeout time.Duration
}

type CommandResult struct {
	ID       string   `json:"id"`
	Args     []string `json:"args"`
	Status   string   `json:"status"`
	ExitCode int      `json:"exit_code"`
	Stdout   string   `json:"stdout"`
	Stderr   string   `json:"stderr"`
	Error    string   `json:"error,omitempty"`
}

type Report struct {
	SchemaVersion   int               `json:"schema_version"`
	Started         time.Time         `json:"started"`
	Finished        time.Time         `json:"finished"`
	Root            string            `json:"root"`
	Directory       string            `json:"directory"`
	Status          string            `json:"status"`
	Functional      string            `json:"functional"`
	Performance     string            `json:"performance"`
	CoveragePercent float64           `json:"statement_coverage_percent,omitempty"`
	Tests           TestResult        `json:"tests"`
	Benchmarks      PerfResult        `json:"benchmarks"`
	Commands        []CommandResult   `json:"commands"`
	Reason          string            `json:"reason,omitempty"`
	SourceBefore    loopexec.Snapshot `json:"source_before"`
	SourceAfter     loopexec.Snapshot `json:"source_after"`
	SourceStable    string            `json:"source_stable"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := runCLI(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func runCLI(ctx context.Context, args []string, stdout, stderr io.Writer) (code int) {
	const usage = "Usage: bin/lf-verify run [-out DIRECTORY]"
	if len(args) == 1 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
		_, _ = fmt.Fprintln(stdout, usage)
		return 0
	}
	if len(args) == 0 || args[0] != "run" {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	flags := flag.NewFlagSet("lf-verify run", flag.ContinueOnError)
	flags.SetOutput(stderr)
	out := flags.String("out", "", "external or ignored report parent directory")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	rootBytes, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "repository root:", err)
		return 2
	}
	root := strings.TrimSpace(string(rootBytes))
	var matrix Matrix
	if err := json.Unmarshal(matrixBytes, &matrix); err != nil {
		_, _ = fmt.Fprintln(stderr, "verification matrix:", err)
		return 2
	}
	manifest, err := os.ReadFile(filepath.Join(root, "agent-manifest.json"))
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "agent manifest:", err)
		return 2
	}
	if err := validateMatrix(manifest, matrix); err != nil {
		_, _ = fmt.Fprintln(stderr, "verification matrix:", err)
		return 1
	}
	parent := *out
	if parent == "" {
		parent = filepath.Join(root, ".lf-loop", "verify-runs")
	}
	parent, err = filepath.Abs(parent)
	if err != nil || !safeReportParent(root, parent) {
		_, _ = fmt.Fprintln(stderr, "report parent must be outside the repository or under .lf-loop")
		return 2
	}
	dir, err := makeReportDir(parent)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "report directory:", err)
		return 2
	}
	report := Report{SchemaVersion: 1, Started: time.Now().UTC(), Root: root, Directory: dir, Functional: "not_run", Performance: "not_run"}
	defer func() {
		report.Finished = time.Now().UTC()
		code = emitReport(report, stdout, stderr)
	}()
	release, err := acquireRepositoryLock(ctx, root)
	if err != nil {
		report.Functional, report.Reason = "blocked", "repository lock: "+err.Error()
		return 2
	}
	defer release()
	before, err := loopexec.CaptureSnapshot(ctx, root, nil)
	if err != nil {
		report.Functional, report.Reason = "blocked", "source snapshot: "+err.Error()
		return 2
	}
	report.SourceBefore = before
	defer func() {
		finalCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		after, err := loopexec.CaptureSnapshot(finalCtx, root, nil)
		cancel()
		applySourceBoundary(&report, before, after, err)
	}()
	chrome, err := findChrome()
	if err != nil {
		report.Functional = "blocked"
		report.Reason = err.Error()
		return 2
	}
	steps := planCommands(filepath.Join(dir, "liveforge"), filepath.Join(dir, "coverage.out"), nil, chrome)
	build := runCommand(ctx, root, dir, steps[0])
	report.Commands = append(report.Commands, build)
	if build.Status != "passed" {
		report.Functional = classifyBuildFailure(build)
		report.Reason = "tagged server build did not complete"
		return exitFor(report.Functional)
	}
	list := runCommand(ctx, root, dir, Command{ID: "packages", Args: []string{"go", "list", "-tags", "audiocodec", "-f", "{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}", "./..."}, Env: []string{"CGO_ENABLED=1"}, Timeout: 3 * time.Minute})
	report.Commands = append(report.Commands, list)
	if list.Status != "passed" {
		report.Functional = failureClass(list)
		report.Reason = "test package discovery did not complete"
		return exitFor(report.Functional)
	}
	packageBytes, err := os.ReadFile(list.Stdout)
	if err != nil || len(strings.Fields(string(packageBytes))) == 0 {
		report.Functional, report.Reason = "failed", "test package discovery returned no packages"
		return 1
	}
	steps = planCommands(filepath.Join(dir, "liveforge"), filepath.Join(dir, "coverage.out"), strings.Fields(string(packageBytes)), chrome)
	suite := runCommand(ctx, root, dir, steps[1])
	report.Commands = append(report.Commands, suite)
	file, openErr := os.Open(suite.Stdout)
	if openErr == nil {
		report.Tests, err = evaluateTests(file, matrix)
		_ = file.Close()
	} else {
		err = openErr
	}
	switch {
	case suite.Status != "passed":
		report.Functional = failureClass(suite)
		report.Reason = "full tagged race suite did not complete"
	case err != nil:
		report.Functional, report.Reason = "failed", "invalid full-suite JSON evidence: "+err.Error()
	case report.Tests.Status != "passed":
		report.Functional, report.Reason = "failed", "one or more declared feature anchors did not pass"
	default:
		report.Functional = "passed"
		report.CoveragePercent, err = coveragePercent(filepath.Join(dir, "coverage.out"))
		if err != nil {
			report.Functional, report.Reason = "failed", "coverage evidence: "+err.Error()
		}
	}
	if report.Functional != "passed" {
		return exitFor(report.Functional)
	}
	regressions := runCommand(ctx, root, dir, steps[2])
	report.Commands = append(report.Commands, regressions)
	if regressions.Status != "passed" {
		report.Functional = failureClass(regressions)
		report.Reason = "review regression gate did not pass"
		return exitFor(report.Functional)
	}
	benchmarks := runCommand(ctx, root, dir, steps[3])
	report.Commands = append(report.Commands, benchmarks)
	if benchmarks.Status == "passed" {
		file, openErr := os.Open(benchmarks.Stdout)
		if openErr == nil {
			report.Benchmarks, err = evaluateBenchmarks(file, matrix, currentHost())
			_ = file.Close()
		} else {
			err = openErr
		}
		if err != nil {
			report.Performance = "failed"
			report.Reason = "invalid benchmark evidence: " + err.Error()
		} else {
			switch report.Benchmarks.Status {
			case "passed_local":
				report.Performance = "excellent_local"
			case "uncalibrated":
				report.Performance = "uncalibrated"
			default:
				report.Performance = "failed"
			}
		}
	} else {
		report.Performance = failureClass(benchmarks)
		report.Reason = "benchmark command did not complete"
	}
	report.Status = conclude(report.Functional, report.Performance)
	return exitFor(report.Status)
}

func planCommands(binary, coverage string, packages []string, chrome string) []Command {
	baseEnv := []string{"CGO_ENABLED=1", "LIVEFORGE_REQUIRE_BROWSER=1", "LF_BINARY=" + binary, "CHROME_BIN=" + chrome}
	suiteArgs := append([]string{"go", "test", "-tags", "audiocodec", "-race", "-json", "-p=1", "-count=1", "-coverprofile=" + coverage, "-covermode=atomic", "-timeout=20m"}, packages...)
	benchmarkRegex := "BenchmarkStreamIngressProductionStablePublisher|BenchmarkStreamIngressWithBitrateLimit|BenchmarkTranscodeReaderFanoutAdmission|BenchmarkRTMPRelaySendMediaFrameProduction|BenchmarkRTSPRelaySendFrameProduction|BenchmarkSIPOutboundSendFrame|BenchmarkGBOutboundSendFrame"
	return []Command{
		{ID: "build", Args: []string{"go", "build", "-tags", "audiocodec", "-o", binary, "./cmd/liveforge"}, Env: []string{"CGO_ENABLED=1"}, Timeout: 5 * time.Minute},
		{ID: "suite", Args: suiteArgs, Env: baseEnv, Timeout: 25 * time.Minute},
		{ID: "review_regressions", Args: []string{"bash", "tools/check-review-regressions.sh"}, Env: append(slices.Clone(baseEnv), "GOFLAGS=-p=1"), Timeout: 30 * time.Minute},
		{ID: "benchmarks", Args: []string{"go", "test", "-tags", "audiocodec", "-p=1", "-run", "^$", "-bench", benchmarkRegex, "-benchtime=200ms", "-count=5", "-benchmem", "./core", "./module/cluster", "./module/sipgateway", "./module/gb28181"}, Env: []string{"CGO_ENABLED=1"}, Timeout: 10 * time.Minute},
	}
}

func runCommand(ctx context.Context, root, dir string, command Command) CommandResult {
	result := CommandResult{ID: command.ID, Args: command.Args, Status: "blocked", ExitCode: -1, Stdout: filepath.Join(dir, command.ID+".stdout.log"), Stderr: filepath.Join(dir, command.ID+".stderr.log")}
	stdout, err := os.OpenFile(result.Stdout, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		result.Error = err.Error()
		return result
	}
	defer stdout.Close()
	stderr, err := os.OpenFile(result.Stderr, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		result.Error = err.Error()
		return result
	}
	defer stderr.Close()
	commandCtx, cancel := context.WithTimeout(ctx, command.Timeout)
	defer cancel()
	cmd := exec.CommandContext(commandCtx, command.Args[0], command.Args[1:]...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), command.Env...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	err = cmd.Run()
	switch {
	case err == nil:
		result.Status, result.ExitCode = "passed", 0
	case errors.Is(commandCtx.Err(), context.DeadlineExceeded), errors.Is(commandCtx.Err(), context.Canceled):
		result.Status, result.Error = "blocked", commandCtx.Err().Error()
	case errors.As(err, new(*exec.ExitError)):
		result.Status, result.ExitCode, result.Error = "failed", cmd.ProcessState.ExitCode(), err.Error()
	default:
		result.Error = err.Error()
	}
	return result
}

func makeReportDir(parent string) (string, error) {
	if err := os.MkdirAll(parent, 0700); err != nil {
		return "", err
	}
	return os.MkdirTemp(parent, "run-")
}

func acquireRepositoryLock(ctx context.Context, root string) (func(), error) {
	cmd := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	output, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return acquireFileLock(ctx, strings.TrimSpace(string(output)))
}

func acquireFileLock(ctx context.Context, common string) (func(), error) {
	file, err := os.OpenFile(filepath.Join(common, "lf-loop.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			_ = file.Close()
			return nil, err
		}
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			var once sync.Once
			return func() { once.Do(func() { _ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN); _ = file.Close() }) }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = file.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			_ = file.Close()
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

func applySourceBoundary(report *Report, before, after loopexec.Snapshot, snapshotErr error) {
	report.SourceAfter = after
	switch {
	case snapshotErr != nil:
		report.SourceStable = "unavailable"
		if report.Functional != "failed" {
			report.Functional = "blocked"
		}
		report.Reason = "final source snapshot: " + snapshotErr.Error()
	case before.Head != after.Head || before.Digest != after.Digest:
		report.SourceStable = "changed"
		report.Functional = "failed"
		report.Reason = "source changed during verification"
	default:
		report.SourceStable = "stable"
	}
}

func classifyBuildFailure(result CommandResult) string {
	if result.Status != "failed" {
		return failureClass(result)
	}
	stdout, _ := os.ReadFile(result.Stdout)
	stderr, _ := os.ReadFile(result.Stderr)
	diagnostic := strings.ToLower(string(stdout) + "\n" + string(stderr))
	for _, needle := range []string{
		"you have not agreed to the xcode license",
		"cannot find -lavcodec", "cannot find -lswresample", "cannot find -lavutil",
		"library not found for -lavcodec", "library not found for -lswresample", "library not found for -lavutil",
		"package libavcodec was not found", "package libswresample was not found", "package libavutil was not found",
		"'libavcodec/avcodec.h' file not found", "'libswresample/swresample.h' file not found", "'libavutil/avutil.h' file not found",
		"libavcodec/avcodec.h: no such file", "libswresample/swresample.h: no such file", "libavutil/avutil.h: no such file",
	} {
		if strings.Contains(diagnostic, needle) {
			return "blocked"
		}
	}
	return "failed"
}

func emitReport(report Report, stdout, stderr io.Writer) int {
	report.Status = conclude(report.Functional, report.Performance)
	path := filepath.Join(report.Directory, "report.json")
	if err := writeReport(path, report); err != nil {
		_, _ = fmt.Fprintln(stderr, "write report:", err)
		_, _ = fmt.Fprintf(stdout, "Functional: %s; performance: %s; overall: blocked (report unavailable)\n", report.Functional, report.Performance)
		return 2
	}
	_, _ = fmt.Fprintf(stdout, "Functional: %s; performance: %s; overall: %s\n", report.Functional, report.Performance, report.Status)
	if report.Reason != "" {
		_, _ = fmt.Fprintln(stdout, report.Reason)
	}
	_, _ = fmt.Fprintln(stdout, "Report:", path)
	return exitFor(report.Status)
}

func safeReportParent(root, parent string) bool {
	root, err := resolvedPath(root)
	if err != nil {
		return false
	}
	parent, err = resolvedPath(parent)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(root, parent)
	if err != nil {
		return false
	}
	if rel == "." {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return true
	}
	return rel == ".lf-loop" || strings.HasPrefix(rel, ".lf-loop"+string(os.PathSeparator))
}

func resolvedPath(path string) (string, error) {
	path = filepath.Clean(path)
	var missing []string
	for {
		resolved, err := filepath.EvalSymlinks(path)
		if err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return filepath.Clean(resolved), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(path)
		if parent == path {
			return "", err
		}
		missing = append(missing, filepath.Base(path))
		path = parent
	}
}

func writeReport(path string, report Report) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	encoder := json.NewEncoder(file)
	encoder.SetIndent("", "  ")
	return encoder.Encode(report)
}

func findChrome() (string, error) {
	value := os.Getenv("CHROME_BIN")
	if value == "" && runtime.GOOS == "darwin" {
		value = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
	}
	if value == "" {
		value = "google-chrome"
	}
	path, err := exec.LookPath(value)
	if err != nil {
		return "", fmt.Errorf("required Chrome executable %q is unavailable: %w", value, err)
	}
	return path, nil
}

func currentHost() Host {
	host := Host{OS: runtime.GOOS, Arch: runtime.GOARCH, Go: runtime.Version(), CPU: "unknown"}
	if host.OS == "darwin" {
		if output, err := exec.Command("sysctl", "-n", "machdep.cpu.brand_string").Output(); err == nil {
			host.CPU = strings.TrimSpace(string(output))
		}
	}
	return host
}

func coveragePercent(path string) (float64, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		return 0, err
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) < 2 || !strings.HasPrefix(lines[0], "mode: ") {
		return 0, fmt.Errorf("empty or malformed coverage profile")
	}
	var total, covered int64
	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return 0, fmt.Errorf("malformed coverage line")
		}
		statements, errS := strconv.ParseInt(fields[1], 10, 64)
		count, errC := strconv.ParseInt(fields[2], 10, 64)
		if errS != nil || errC != nil || statements < 0 || count < 0 {
			return 0, fmt.Errorf("invalid coverage line")
		}
		total += statements
		if count > 0 {
			covered += statements
		}
	}
	if total == 0 {
		return 0, fmt.Errorf("coverage profile has no statements")
	}
	return 100 * float64(covered) / float64(total), nil
}

func failureClass(result CommandResult) string {
	if result.Status == "blocked" {
		return "blocked"
	}
	return "failed"
}

func conclude(functional, performance string) string {
	if functional == "failed" || performance == "failed" {
		return "failed"
	}
	if functional == "blocked" || performance == "blocked" {
		return "blocked"
	}
	if functional != "passed" || (performance != "excellent_local" && performance != "uncalibrated") {
		return "failed"
	}
	return "passed"
}

func exitFor(status string) int {
	if status == "passed" {
		return 0
	}
	if status == "blocked" {
		return 2
	}
	return 1
}

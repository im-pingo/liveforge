package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/internal/loopexec"
)

func TestCLIHelpNamesBuiltBinary(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := runCLI(context.Background(), []string{"help"}, &stdout, &stderr); code != 0 {
		t.Fatalf("help exit code = %d", code)
	}
	if !strings.Contains(stdout.String(), "bin/lf-verify run") {
		t.Fatalf("help does not name the built binary: %q", stdout.String())
	}
}

func TestPlanUsesTaggedRaceBrowserAndFreshBinary(t *testing.T) {
	steps := planCommands("/private/liveforge", "/private/coverage.out", []string{"example/a", "example/b"}, "/chrome")
	if len(steps) != 4 {
		t.Fatalf("got %d steps, want build, suite, regressions, benchmarks", len(steps))
	}
	if steps[0].ID != "build" || !hasArg(steps[0].Args, "audiocodec") || !hasArg(steps[0].Args, "/private/liveforge") {
		t.Fatalf("build does not use the tagged output: %+v", steps[0])
	}
	suite := steps[1]
	for _, arg := range []string{"-tags", "audiocodec", "-race", "-json", "-covermode=atomic", "example/a", "example/b"} {
		if !hasArg(suite.Args, arg) {
			t.Errorf("suite missing %q: %v", arg, suite.Args)
		}
	}
	if !hasArg(suite.Args, "-p=1") {
		t.Fatalf("suite may run package test binaries concurrently: %v", suite.Args)
	}
	for _, env := range []string{"CGO_ENABLED=1", "LIVEFORGE_REQUIRE_BROWSER=1", "LF_BINARY=/private/liveforge", "CHROME_BIN=/chrome"} {
		if !hasArg(suite.Env, env) {
			t.Errorf("suite missing %q: %v", env, suite.Env)
		}
	}
	if steps[2].ID != "review_regressions" || steps[3].ID != "benchmarks" || !hasArg(steps[3].Args, "-count=5") {
		t.Fatalf("regression or benchmark command missing: %+v", steps)
	}
	if !hasArg(steps[2].Env, "GOFLAGS=-p=1") {
		t.Fatalf("regression script may run package test binaries concurrently: %v", steps[2].Env)
	}
}

func TestRunCommandWritesPrivateLogsAndFailureStatus(t *testing.T) {
	dir := t.TempDir()
	result := runCommand(context.Background(), dir, dir, Command{ID: "probe", Args: []string{"sh", "-c", "printf hello; printf bad >&2; exit 7"}, Timeout: 5 * time.Second})
	if result.Status != "failed" || result.ExitCode != 7 {
		t.Fatalf("nonzero exit accepted: %+v", result)
	}
	for _, path := range []string{result.Stdout, result.Stderr} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Errorf("log %s mode %o", path, info.Mode().Perm())
		}
	}
	data, err := os.ReadFile(result.Stdout)
	if err != nil || string(data) != "hello" {
		t.Fatalf("stdout lost: %q, %v", data, err)
	}
}

func TestReportDirectoryIsPrivate(t *testing.T) {
	parent := t.TempDir()
	dir, err := makeReportDir(filepath.Join(parent, "runs"))
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0700 {
		t.Fatalf("report mode %o", info.Mode().Perm())
	}
	if !strings.HasPrefix(dir, parent) {
		t.Fatalf("unexpected report directory %q", dir)
	}
}

func TestReportParentRejectsSymlinkIntoTrackedTree(t *testing.T) {
	root := t.TempDir()
	tracked := filepath.Join(root, "docs")
	if err := os.Mkdir(tracked, 0700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	link := filepath.Join(outside, "alias")
	if err := os.Symlink(tracked, link); err != nil {
		t.Fatal(err)
	}
	if safeReportParent(root, filepath.Join(link, "runs")) {
		t.Fatal("symlink into tracked repository tree accepted")
	}
}

func TestCanceledCommandKillsDescendant(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "survived")
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	command := Command{ID: "descendant", Args: []string{"sh", "-c", "(sleep 0.5; touch \"$CHILD_MARKER\") & wait"}, Env: []string{"CHILD_MARKER=" + marker}, Timeout: 5 * time.Second}
	result := runCommand(ctx, dir, dir, command)
	if result.Status != "blocked" {
		t.Fatalf("canceled command passed: %+v", result)
	}
	time.Sleep(600 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("descendant survived command cancellation")
	}
}

func TestConclusionDistinguishesFailureAndUncalibrated(t *testing.T) {
	if got := conclude("passed", "excellent_local"); got != "passed" {
		t.Fatalf("local pass: %s", got)
	}
	if got := conclude("passed", "uncalibrated"); got != "passed" {
		t.Fatalf("uncalibrated host should retain functional pass: %s", got)
	}
	if got := conclude("passed", "failed"); got != "failed" {
		t.Fatalf("slow benchmark accepted: %s", got)
	}
	if got := conclude("blocked", "not_run"); got != "blocked" {
		t.Fatalf("environment block accepted: %s", got)
	}
}

func TestSourceDriftInvalidatesPassedReport(t *testing.T) {
	report := Report{Functional: "passed", Performance: "excellent_local"}
	before := loopexec.Snapshot{Head: "a", Digest: "first"}
	after := loopexec.Snapshot{Head: "a", Digest: "second"}
	applySourceBoundary(&report, before, after, nil)
	if report.Functional != "failed" || report.SourceStable != "changed" || conclude(report.Functional, report.Performance) != "failed" {
		t.Fatalf("source drift accepted: %+v", report)
	}
	applySourceBoundary(&report, before, before, nil)
	if report.SourceStable != "stable" {
		t.Fatalf("matching snapshot rejected: %+v", report)
	}
}

func TestMissingNativeBuildDependencyIsBlocked(t *testing.T) {
	dir := t.TempDir()
	stderr := filepath.Join(dir, "build.stderr.log")
	result := CommandResult{Status: "failed", Stderr: stderr}
	for _, diagnostic := range []string{
		"Package libavcodec was not found in the pkg-config search path",
		"Package libavutil was not found in the pkg-config search path",
		"ld: library not found for -lavutil",
	} {
		if err := os.WriteFile(stderr, []byte(diagnostic), 0600); err != nil {
			t.Fatal(err)
		}
		if got := classifyBuildFailure(result); got != "blocked" {
			t.Fatalf("missing FFmpeg classified as %s: %s", got, diagnostic)
		}
	}
	if err := os.WriteFile(stderr, []byte("undefined: missingFunction"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := classifyBuildFailure(result); got != "failed" {
		t.Fatalf("source compile error classified as %s", got)
	}
}

func TestReportWriteFailureCannotPrintPassingHeadline(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "report.json"), []byte("occupied"), 0600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	report := Report{Directory: dir, Functional: "passed", Performance: "excellent_local"}
	if code := emitReport(report, &stdout, &stderr); code != 2 {
		t.Fatalf("report write failure exit = %d", code)
	}
	if strings.Contains(stdout.String(), "overall: passed") || !strings.Contains(stdout.String(), "overall: blocked") {
		t.Fatalf("misleading success headline: %q", stdout.String())
	}
}

func TestRepositoryLockRejectsSecondOwnerUntilRelease(t *testing.T) {
	common := t.TempDir()
	release, err := acquireFileLock(context.Background(), common)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if second, err := acquireFileLock(ctx, common); err == nil {
		second()
		t.Fatal("second owner acquired repository lock")
	}
	release()
	third, err := acquireFileLock(context.Background(), common)
	if err != nil {
		t.Fatalf("lock not released: %v", err)
	}
	third()
}

func hasArg(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

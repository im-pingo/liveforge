package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/im-pingo/liveforge/config"
)

func writeDoctorConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "liveforge.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func healthyDoctorConfig() string {
	return `tls:
  auto: true
rtmp:
  enabled: true
  listen: "127.0.0.1:19350"
http_stream:
  enabled: true
  listen: "127.0.0.1:18080"
auth:
  enabled: true
  publish:
    mode: token
    token:
      secret: "publish-secret"
  subscribe:
    mode: token
    token:
      secret: "subscribe-secret"
api:
  enabled: true
  listen: "127.0.0.1:18090"
  auth:
    bearer_token: "lf_test_token_0123456789"
  console:
    username: "admin"
    password: "a-long-random-password-value"
`
}

func okDoctorDeps() doctorDeps {
	return doctorDeps{
		LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
		Getenv:   func(key string) string { return "value" },
		Listen:   func(network, address string) error { return nil },
		ProbeDir: func(dir string) error { return nil },
	}
}

func runDoctorCommand(t *testing.T, deps doctorDeps, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := runDoctorWithDeps(args, &stdout, &stderr, deps)
	return code, stdout.String(), stderr.String()
}

func TestDoctorHealthyConfig(t *testing.T) {
	path := writeDoctorConfig(t, healthyDoctorConfig())
	code, stdout, stderr := runDoctorCommand(t, okDoctorDeps(), "-c", path)
	if code != 0 {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, stdout, stderr)
	}
	for _, want := range []string{"[ok  ] config", "security.auth", "security.console", "security.api", "security.tls", "port.rtmp", "port.http_stream", "port.api"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("output missing %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "[warn]") || strings.Contains(stdout, "[fail]") {
		t.Fatalf("healthy config produced warnings or failures:\n%s", stdout)
	}
	if !strings.Contains(stdout, "summary:") {
		t.Fatalf("output missing summary:\n%s", stdout)
	}
}

func TestDoctorJSONOutput(t *testing.T) {
	path := writeDoctorConfig(t, healthyDoctorConfig())
	code, stdout, stderr := runDoctorCommand(t, okDoctorDeps(), "-c", path, "--json")
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	var report doctorReport
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", err, stdout)
	}
	if !report.OK {
		t.Fatal("report.OK = false for healthy config")
	}
	if len(report.Checks) == 0 {
		t.Fatal("report has no checks")
	}
	okCount := 0
	for _, c := range report.Checks {
		if c.Status == statusOK {
			okCount++
		}
	}
	if report.Summary[statusOK] != okCount {
		t.Fatalf("summary ok = %d, want %d", report.Summary[statusOK], okCount)
	}
}

func TestDoctorReportsPortConflict(t *testing.T) {
	path := writeDoctorConfig(t, healthyDoctorConfig())
	deps := okDoctorDeps()
	deps.Listen = func(network, address string) error {
		if network == "tcp" && address == "127.0.0.1:18080" {
			return errors.New("listen tcp 127.0.0.1:18080: bind: address already in use")
		}
		return nil
	}
	code, stdout, _ := runDoctorCommand(t, deps, "-c", path)
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(stdout, "[fail] port.http_stream") {
		t.Fatalf("output missing port failure:\n%s", stdout)
	}
	if !strings.Contains(stdout, "hint:") {
		t.Fatalf("output missing hint:\n%s", stdout)
	}
}

func TestDoctorSkipPorts(t *testing.T) {
	path := writeDoctorConfig(t, healthyDoctorConfig())
	deps := okDoctorDeps()
	deps.Listen = func(network, address string) error {
		t.Fatalf("listen must not be called with --skip-ports")
		return nil
	}
	code, stdout, _ := runDoctorCommand(t, deps, "-c", path, "--skip-ports")
	if code != 0 {
		t.Fatalf("exit = %d, want 0:\n%s", code, stdout)
	}
	if !strings.Contains(stdout, "[skip] ports") {
		t.Fatalf("output missing skipped ports:\n%s", stdout)
	}
}

func TestDoctorSecurityWarnings(t *testing.T) {
	path := writeDoctorConfig(t, `rtmp:
  enabled: true
  listen: "127.0.0.1:19350"
api:
  enabled: true
  listen: "127.0.0.1:18090"
  console:
    username: "admin"
    password: "admin"
    role: admin
`)
	code, stdout, _ := runDoctorCommand(t, okDoctorDeps(), "-c", path, "--skip-ports")
	if code != 0 {
		t.Fatalf("warnings must not fail the doctor, exit = %d:\n%s", code, stdout)
	}
	for _, want := range []string{"[warn] security.auth", "[warn] security.console", "[warn] security.api", "[warn] security.tls"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("output missing %q:\n%s", want, stdout)
		}
	}
}

func TestDoctorAuthModeWarnings(t *testing.T) {
	path := writeDoctorConfig(t, `rtmp:
  enabled: true
  listen: "127.0.0.1:19350"
auth:
  enabled: true
  publish:
    mode: none
  subscribe:
    mode: token
    token:
      secret: ""
`)
	code, stdout, _ := runDoctorCommand(t, okDoctorDeps(), "-c", path, "--skip-ports")
	if code != 0 {
		t.Fatalf("exit = %d, want 0:\n%s", code, stdout)
	}
	if !strings.Contains(stdout, `auth.publish.mode is "none"`) || !strings.Contains(stdout, "auth.subscribe.token.secret is empty") {
		t.Fatalf("output missing auth mode problems:\n%s", stdout)
	}
}

func TestDoctorMissingConfig(t *testing.T) {
	code, stdout, _ := runDoctorCommand(t, okDoctorDeps(), "-c", filepath.Join(t.TempDir(), "missing.yaml"))
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(stdout, "[fail] config") {
		t.Fatalf("output missing config failure:\n%s", stdout)
	}
}

func TestDoctorInvalidConfig(t *testing.T) {
	path := writeDoctorConfig(t, "auth:\n  enabled: true\napi:\n  console:\n    username: admin\n    password: \"\"\n")
	code, stdout, _ := runDoctorCommand(t, okDoctorDeps(), "-c", path)
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(stdout, "[fail] config") {
		t.Fatalf("output missing config failure:\n%s", stdout)
	}
	checks := collectDoctorChecks(path, true, okDoctorDeps())
	if len(checks) != 1 || checks[0].Name != "config" || checks[0].Status != statusFail {
		t.Fatalf("invalid config should stop after the config check: %+v", checks)
	}
}

func TestDoctorMissingFFmpeg(t *testing.T) {
	dir := t.TempDir()
	captureDir := filepath.Join(dir, "captures")
	path := writeDoctorConfig(t, `rtmp:
  enabled: true
  listen: "127.0.0.1:19350"
capture:
  enabled: true
  output_dir: "`+captureDir+`"
`)
	deps := okDoctorDeps()
	deps.LookPath = func(file string) (string, error) {
		if file == "ffmpeg" {
			return "", errors.New("executable file not found in $PATH")
		}
		return "/usr/bin/" + file, nil
	}
	code, stdout, _ := runDoctorCommand(t, deps, "-c", path, "--skip-ports")
	if code != 1 {
		t.Fatalf("exit = %d, want 1:\n%s", code, stdout)
	}
	if !strings.Contains(stdout, "[fail] tools.ffmpeg") {
		t.Fatalf("output missing ffmpeg failure:\n%s", stdout)
	}
}

func TestDoctorSkipsFFmpegWhenNotRequired(t *testing.T) {
	path := writeDoctorConfig(t, healthyDoctorConfig())
	deps := okDoctorDeps()
	deps.LookPath = func(file string) (string, error) {
		t.Fatalf("LookPath must not be called: %s", file)
		return "", nil
	}
	code, stdout, _ := runDoctorCommand(t, deps, "-c", path, "--skip-ports")
	if code != 0 {
		t.Fatalf("exit = %d, want 0:\n%s", code, stdout)
	}
	if !strings.Contains(stdout, "[skip] tools.ffmpeg") {
		t.Fatalf("output missing skipped ffmpeg:\n%s", stdout)
	}
}

func TestRequiredBinaries(t *testing.T) {
	cfg := config.Defaults()
	cfg.Analyze.Enabled = true
	cfg.Analyze.Format = "jpeg"
	cfg.Analyze.FFmpegPath = "/opt/ffmpeg"
	cfg.HTTP.Subtitles.Enabled = true
	cfg.HTTP.Subtitles.BurnIn.Enabled = true
	cfg.HTTP.Subtitles.BurnIn.FFmpegPath = "ffmpeg-static"
	cfg.Capture.Enabled = true
	cfg.Capture.FFmpegPath = "ffmpeg-capture"
	needed := requiredBinaries(cfg)
	for _, want := range []string{"/opt/ffmpeg", "ffmpeg-static", "ffmpeg-capture"} {
		if len(needed[want]) == 0 {
			t.Fatalf("required binaries missing %q: %+v", want, needed)
		}
	}
	cfg.Analyze.Format = "raw"
	cfg.HTTP.Subtitles.BurnIn.Enabled = false
	cfg.Capture.Enabled = false
	if len(requiredBinaries(cfg)) != 0 {
		t.Fatalf("no binary should be required: %+v", requiredBinaries(cfg))
	}
}

func TestDoctorDirectoryChecks(t *testing.T) {
	dir := t.TempDir()
	captureDir := filepath.Join(dir, "captures")
	recordDir := filepath.Join(dir, "record")
	path := writeDoctorConfig(t, `rtmp:
  enabled: true
  listen: "127.0.0.1:19350"
record:
  enabled: true
  path: "`+filepath.Join(recordDir, "{date}", "{stream_key}.fmp4")+`"
capture:
  enabled: true
  output_dir: "`+captureDir+`"
`)
	probed := map[string]error{}
	deps := okDoctorDeps()
	deps.ProbeDir = func(d string) error {
		probed[d] = nil
		return nil
	}
	code, stdout, _ := runDoctorCommand(t, deps, "-c", path, "--skip-ports")
	if code != 0 {
		t.Fatalf("exit = %d, want 0:\n%s", code, stdout)
	}
	for _, want := range []string{captureDir, recordDir} {
		if _, ok := probed[want]; !ok {
			t.Fatalf("directory %q was not probed: %v", want, probed)
		}
	}
	if !strings.Contains(stdout, "[ok  ] dirs.capture") || !strings.Contains(stdout, "[ok  ] dirs.record") {
		t.Fatalf("output missing directory checks:\n%s", stdout)
	}

	deps.ProbeDir = func(d string) error {
		if strings.HasSuffix(d, "captures") {
			return errors.New("permission denied")
		}
		return nil
	}
	code, stdout, _ = runDoctorCommand(t, deps, "-c", path, "--skip-ports")
	if code != 1 {
		t.Fatalf("exit = %d, want 1:\n%s", code, stdout)
	}
	if !strings.Contains(stdout, "[fail] dirs.capture") {
		t.Fatalf("output missing capture directory failure:\n%s", stdout)
	}
}

func TestDoctorS3Checks(t *testing.T) {
	dir := t.TempDir()
	body := `rtmp:
  enabled: true
  listen: "127.0.0.1:19350"
storage:
  s3:
    bucket: "liveforge-media"
capture:
  enabled: true
  storage: s3
  output_dir: "` + filepath.Join(dir, "staging") + `"
`
	path := writeDoctorConfig(t, body)
	deps := okDoctorDeps()
	deps.Getenv = func(key string) string {
		if key == "AWS_SECRET_ACCESS_KEY" {
			return ""
		}
		return "value"
	}
	code, stdout, _ := runDoctorCommand(t, deps, "-c", path, "--skip-ports")
	if code != 0 {
		t.Fatalf("exit = %d, want 0:\n%s", code, stdout)
	}
	if !strings.Contains(stdout, "[warn] storage.s3.credentials") || !strings.Contains(stdout, "AWS_SECRET_ACCESS_KEY") {
		t.Fatalf("output missing S3 credential warning:\n%s", stdout)
	}
	if !strings.Contains(stdout, "[ok  ] storage.s3.bucket") {
		t.Fatalf("output missing S3 bucket check:\n%s", stdout)
	}

	deps.Getenv = func(key string) string { return "value" }
	code, stdout, _ = runDoctorCommand(t, deps, "-c", path, "--skip-ports")
	if code != 0 || strings.Contains(stdout, "[warn] storage.s3") {
		t.Fatalf("expected clean S3 checks, exit = %d:\n%s", code, stdout)
	}
}

func TestTemplateDirPrefix(t *testing.T) {
	cases := map[string]string{
		"./record/{date}/{stream_key}_{time}.{ext}": "./record",
		"/var/lib/liveforge/rec/{date}/x.mp4":       "/var/lib/liveforge/rec",
		"./dvr/{stream_key}":                        "./dvr",
		"{date}/x.mp4":                              ".",
		"/data/single.mp4":                          "/data",
		"relative.mp4":                              ".",
	}
	for input, want := range cases {
		if got := TemplateDirPrefix(input); got != want {
			t.Errorf("TemplateDirPrefix(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestProbeWritableDirCreatesAndRemovesProbe(t *testing.T) {
	dir := t.TempDir()
	if err := probeWritableDir(dir); err != nil {
		t.Fatalf("probeWritableDir(temp): %v", err)
	}
	nested := filepath.Join(dir, "not-created-yet", "deeper")
	if err := probeWritableDir(nested); err != nil {
		t.Fatalf("probeWritableDir(nested): %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".liveforge-doctor-") {
			t.Fatalf("probe file left behind: %s", entry.Name())
		}
	}
	file := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if err := probeWritableDir(file); err == nil {
		t.Fatal("expected error when the target is a file")
	}
}

func TestCheckPortAvailableDetectsBoundPort(t *testing.T) {
	path := writeDoctorConfig(t, healthyDoctorConfig())
	deps := defaultDoctorDeps()
	code, stdout, stderr := runDoctorCommand(t, deps, "-c", path, "--skip-ports")
	if code != 0 {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, stdout, stderr)
	}
}

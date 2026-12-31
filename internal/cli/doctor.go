package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/im-pingo/liveforge/config"
)

const (
	statusOK   = "ok"
	statusWarn = "warn"
	statusFail = "fail"
	statusSkip = "skip"
)

type doctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
	Hint   string `json:"hint,omitempty"`
}

type doctorReport struct {
	OK      bool           `json:"ok"`
	Checks  []doctorCheck  `json:"checks"`
	Summary map[string]int `json:"summary"`
}

type doctorDeps struct {
	LookPath func(file string) (string, error)
	Getenv   func(key string) string
	Listen   func(network, address string) error
	ProbeDir func(dir string) error
}

func defaultDoctorDeps() doctorDeps {
	return doctorDeps{
		LookPath: exec.LookPath,
		Getenv:   os.Getenv,
		Listen:   checkPortAvailable,
		ProbeDir: probeWritableDir,
	}
}

func checkPortAvailable(network, address string) error {
	if network == "udp" {
		pc, err := net.ListenPacket("udp", address)
		if err != nil {
			return err
		}
		return pc.Close()
	}
	ln, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	return ln.Close()
}

// probeWritableDir checks that dir, or the nearest existing ancestor when the
// directory does not exist yet, accepts new files.
func probeWritableDir(dir string) error {
	target := dir
	for {
		info, err := os.Stat(target)
		if err == nil {
			if !info.IsDir() {
				return fmt.Errorf("%s is not a directory", target)
			}
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		parent := filepath.Dir(target)
		if parent == target {
			return err
		}
		target = parent
	}
	f, err := os.CreateTemp(target, ".liveforge-doctor-*")
	if err != nil {
		return err
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return nil
}

func runDoctor(args []string, stdout, stderr io.Writer) int {
	return runDoctorWithDeps(args, stdout, stderr, defaultDoctorDeps())
}

func runDoctorWithDeps(args []string, stdout, stderr io.Writer, deps doctorDeps) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("c", "configs/liveforge.yaml", "config file path")
	skipPorts := fs.Bool("skip-ports", false, "skip listener port availability checks")
	jsonOut := fs.Bool("json", false, "print the report as JSON")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: liveforge doctor [-c configs/liveforge.yaml] [--skip-ports] [--json]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "liveforge doctor: unexpected argument %q\n", fs.Arg(0))
		return 2
	}

	checks := collectDoctorChecks(*configPath, *skipPorts, deps)
	report := doctorReport{OK: true, Checks: checks, Summary: map[string]int{}}
	for _, c := range checks {
		report.Summary[c.Status]++
		if c.Status == statusFail {
			report.OK = false
		}
	}

	if *jsonOut {
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			fmt.Fprintf(stderr, "liveforge doctor: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, string(data))
	} else {
		writeDoctorReport(stdout, report)
	}
	if !report.OK {
		return 1
	}
	return 0
}

func writeDoctorReport(w io.Writer, report doctorReport) {
	width := 0
	for _, c := range report.Checks {
		if len(c.Name) > width {
			width = len(c.Name)
		}
	}
	for _, c := range report.Checks {
		fmt.Fprintf(w, "[%-4s] %-*s  %s\n", c.Status, width, c.Name, c.Detail)
		if c.Hint != "" {
			fmt.Fprintf(w, "       %-*s  hint: %s\n", width, "", c.Hint)
		}
	}
	order := []string{statusOK, statusWarn, statusFail, statusSkip}
	parts := make([]string, 0, len(order))
	for _, s := range order {
		parts = append(parts, fmt.Sprintf("%d %s", report.Summary[s], s))
	}
	fmt.Fprintf(w, "summary: %s\n", strings.Join(parts, ", "))
}

func collectDoctorChecks(configPath string, skipPorts bool, deps doctorDeps) []doctorCheck {
	cfg, err := config.Load(configPath)
	if err != nil {
		return []doctorCheck{{
			Name:   "config",
			Status: statusFail,
			Detail: fmt.Sprintf("%s: %v", configPath, err),
			Hint:   "fix the configuration error or generate a starter file with \"liveforge init\"",
		}}
	}
	groups := [][]doctorCheck{
		securityChecks(cfg),
		portChecks(cfg, skipPorts, deps),
		ffmpegChecks(cfg, deps),
		storageChecks(cfg, deps),
		directoryChecks(cfg, deps),
	}
	total := 1
	for _, group := range groups {
		total += len(group)
	}
	checks := make([]doctorCheck, 0, total)
	checks = append(checks, doctorCheck{Name: "config", Status: statusOK, Detail: "loaded " + configPath})
	for _, group := range groups {
		checks = append(checks, group...)
	}
	return checks
}

func securityChecks(cfg *config.Config) []doctorCheck {
	checks := []doctorCheck{authCheck(cfg)}
	if cfg.API.Enabled {
		checks = append(checks, consoleCheck(cfg), apiAuthCheck(cfg))
	} else {
		checks = append(checks, doctorCheck{Name: "security.console", Status: statusSkip, Detail: "api module is disabled"})
		checks = append(checks, doctorCheck{Name: "security.api", Status: statusSkip, Detail: "api module is disabled"})
	}
	checks = append(checks, tlsCheck(cfg))
	return checks
}

func normalizeAuthMode(mode string) string {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		return "none"
	}
	return mode
}

func authCheck(cfg *config.Config) doctorCheck {
	if !cfg.Auth.Enabled {
		return doctorCheck{
			Name:   "security.auth",
			Status: statusWarn,
			Detail: "auth is disabled; anyone who can reach the server can publish and subscribe",
			Hint:   "set auth.enabled: true and configure publish and subscribe rules",
		}
	}
	problems := make([]string, 0, 2)
	describeMode := func(name, mode, secret string) string {
		normalized := normalizeAuthMode(mode)
		switch normalized {
		case "none":
			problems = append(problems, fmt.Sprintf("auth.%s.mode is \"none\"", name))
		case "token", "token+callback":
			if strings.TrimSpace(secret) == "" {
				problems = append(problems, fmt.Sprintf("auth.%s.token.secret is empty", name))
			}
		case "callback":
		default:
			problems = append(problems, fmt.Sprintf("auth.%s.mode %q is unknown", name, mode))
		}
		return normalized
	}
	publish := describeMode("publish", cfg.Auth.Publish.Mode, cfg.Auth.Publish.Token.Secret)
	subscribe := describeMode("subscribe", cfg.Auth.Subscribe.Mode, cfg.Auth.Subscribe.Token.Secret)
	if len(problems) > 0 {
		return doctorCheck{
			Name:   "security.auth",
			Status: statusWarn,
			Detail: strings.Join(problems, "; "),
			Hint:   "use token or callback mode for both publish and subscribe rules",
		}
	}
	return doctorCheck{
		Name:   "security.auth",
		Status: statusOK,
		Detail: fmt.Sprintf("publish: %s, subscribe: %s", publish, subscribe),
	}
}

func consoleCheck(cfg *config.Config) doctorCheck {
	username := strings.TrimSpace(cfg.API.Console.Username)
	password := strings.TrimSpace(cfg.API.Console.Password)
	if username == "" || password == "" {
		return doctorCheck{
			Name:   "security.console",
			Status: statusWarn,
			Detail: "console login is not configured; the console opens without signing in",
			Hint:   "set api.console.username and api.console.password",
		}
	}
	if password == "admin" || password == username || len(password) < 12 {
		return doctorCheck{
			Name:   "security.console",
			Status: statusWarn,
			Detail: fmt.Sprintf("console credentials for %q are weak", username),
			Hint:   "choose a unique password of at least 12 characters in api.console.password",
		}
	}
	return doctorCheck{Name: "security.console", Status: statusOK, Detail: fmt.Sprintf("console login configured for %q", username)}
}

func apiAuthCheck(cfg *config.Config) doctorCheck {
	if strings.TrimSpace(cfg.API.Auth.BearerToken) == "" && len(cfg.API.Auth.Tokens) == 0 {
		return doctorCheck{
			Name:   "security.api",
			Status: statusWarn,
			Detail: "management API accepts unauthenticated requests with administrator access",
			Hint:   "set api.auth.bearer_token or api.auth.tokens",
		}
	}
	detail := fmt.Sprintf("%d named token(s) configured", len(cfg.API.Auth.Tokens))
	if strings.TrimSpace(cfg.API.Auth.BearerToken) != "" {
		detail = "bearer token and " + detail
	}
	return doctorCheck{Name: "security.api", Status: statusOK, Detail: "authenticated (" + detail + ")"}
}

func tlsCheck(cfg *config.Config) doctorCheck {
	cert := strings.TrimSpace(cfg.TLS.CertFile)
	key := strings.TrimSpace(cfg.TLS.KeyFile)
	if cert == "" && key == "" && !cfg.TLS.Auto {
		return doctorCheck{
			Name:   "security.tls",
			Status: statusWarn,
			Detail: "TLS is not configured; API tokens, console passwords, and media travel in plaintext",
			Hint:   "set tls.cert_file and tls.key_file, set tls.auto: true, or terminate TLS in a reverse proxy",
		}
	}
	if cfg.TLS.Auto {
		return doctorCheck{Name: "security.tls", Status: statusOK, Detail: "self-signed TLS enabled (tls.auto)"}
	}
	if cert == "" || key == "" {
		return doctorCheck{
			Name:   "security.tls",
			Status: statusFail,
			Detail: "tls.cert_file and tls.key_file must be set together",
			Hint:   "configure both files, or set tls.auto: true",
		}
	}
	return doctorCheck{Name: "security.tls", Status: statusOK, Detail: fmt.Sprintf("certificate %s", cert)}
}

type listenerCheck struct {
	name    string
	network string
	addr    string
}

func listenerChecks(cfg *config.Config) []listenerCheck {
	var out []listenerCheck
	add := func(name, network, addr string) {
		if strings.TrimSpace(addr) == "" {
			return
		}
		out = append(out, listenerCheck{name: name, network: network, addr: addr})
	}
	if cfg.RTMP.Enabled {
		add("rtmp", "tcp", cfg.RTMP.Listen)
	}
	if cfg.RTSP.Enabled {
		add("rtsp", "tcp", cfg.RTSP.Listen)
	}
	if cfg.HTTP.Enabled {
		add("http_stream", "tcp", cfg.HTTP.Listen)
	}
	if cfg.WebRTC.Enabled {
		add("webrtc", "tcp", cfg.WebRTC.Listen)
	}
	if cfg.SRT.Enabled {
		add("srt", "udp", cfg.SRT.Listen)
	}
	if cfg.SIP.Enabled {
		transports := cfg.SIP.Transport
		if len(transports) == 0 {
			transports = []string{"udp", "tcp"}
		}
		for _, transport := range transports {
			network := "tcp"
			if strings.EqualFold(strings.TrimSpace(transport), "udp") {
				network = "udp"
			}
			add("sip."+strings.ToLower(strings.TrimSpace(transport)), network, cfg.SIP.Listen)
		}
	}
	if cfg.API.Enabled {
		add("api", "tcp", cfg.API.Listen)
	}
	if cfg.Metrics.Enabled {
		add("metrics", "tcp", cfg.Metrics.Listen)
	}
	if cfg.DVR.Enabled {
		add("dvr", "tcp", cfg.DVR.Listen)
	}
	return out
}

func portChecks(cfg *config.Config, skip bool, deps doctorDeps) []doctorCheck {
	if skip {
		return []doctorCheck{{Name: "ports", Status: statusSkip, Detail: "port checks skipped (--skip-ports)"}}
	}
	listeners := listenerChecks(cfg)
	if len(listeners) == 0 {
		return []doctorCheck{{Name: "ports", Status: statusSkip, Detail: "no enabled listener binds a port"}}
	}
	checks := make([]doctorCheck, 0, len(listeners))
	for _, l := range listeners {
		name := "port." + l.name
		if err := deps.Listen(l.network, l.addr); err != nil {
			checks = append(checks, doctorCheck{
				Name:   name,
				Status: statusFail,
				Detail: fmt.Sprintf("%s %s is not available: %v", l.network, l.addr, err),
				Hint:   "stop the process using this port, change the listen address, or pass --skip-ports",
			})
			continue
		}
		checks = append(checks, doctorCheck{Name: name, Status: statusOK, Detail: fmt.Sprintf("%s %s is available", l.network, l.addr)})
	}
	return checks
}

func requiredBinaries(cfg *config.Config) map[string][]string {
	needed := map[string][]string{}
	add := func(binary, reason string) {
		binary = strings.TrimSpace(binary)
		if binary == "" {
			return
		}
		needed[binary] = append(needed[binary], reason)
	}
	if cfg.Capture.Enabled {
		add(cfg.Capture.FFmpegPath, "capture")
	}
	if cfg.Analyze.Enabled && strings.EqualFold(strings.TrimSpace(cfg.Analyze.Format), config.AnalyzeFormatJPEG) {
		add(cfg.Analyze.FFmpegPath, "analyze jpeg frames")
	}
	if cfg.HTTP.Subtitles.Enabled && cfg.HTTP.Subtitles.BurnIn.Enabled {
		add(cfg.HTTP.Subtitles.BurnIn.FFmpegPath, "subtitle burn-in")
	}
	return needed
}

func ffmpegChecks(cfg *config.Config, deps doctorDeps) []doctorCheck {
	needed := requiredBinaries(cfg)
	if len(needed) == 0 {
		return []doctorCheck{{Name: "tools.ffmpeg", Status: statusSkip, Detail: "ffmpeg is not required by enabled features"}}
	}
	names := make([]string, 0, len(needed))
	for name := range needed {
		names = append(names, name)
	}
	sort.Strings(names)
	checks := make([]doctorCheck, 0, len(names))
	for _, binary := range names {
		reasons := strings.Join(needed[binary], ", ")
		checkName := "tools." + filepath.Base(binary)
		path, err := deps.LookPath(binary)
		if err != nil {
			checks = append(checks, doctorCheck{
				Name:   checkName,
				Status: statusFail,
				Detail: fmt.Sprintf("%s not found (needed by %s)", binary, reasons),
				Hint:   "install ffmpeg or point the module's ffmpeg_path at the binary",
			})
			continue
		}
		checks = append(checks, doctorCheck{Name: checkName, Status: statusOK, Detail: fmt.Sprintf("%s found at %s (needed by %s)", binary, path, reasons)})
	}
	return checks
}

func s3Consumers(cfg *config.Config) []string {
	var reasons []string
	if cfg.Capture.Enabled && strings.EqualFold(strings.TrimSpace(cfg.Capture.Storage), "s3") {
		reasons = append(reasons, "capture")
	}
	if cfg.VoiceAI.Enabled && strings.EqualFold(strings.TrimSpace(cfg.VoiceAI.Recording.Storage), "s3") {
		reasons = append(reasons, "voiceai.recording")
	}
	persist := []struct {
		name string
		cfg  config.PersistConfig
	}{
		{"moderation.persist", cfg.Moderation.Persist},
		{"transcript.persist", cfg.Transcript.Persist},
		{"privacy.consent.persist", cfg.Privacy.Consent.Persist},
	}
	for _, p := range persist {
		if p.cfg.Enabled && config.PersistStorageName(p.cfg) == "s3" {
			reasons = append(reasons, p.name)
		}
	}
	sort.Strings(reasons)
	return reasons
}

func storageChecks(cfg *config.Config, deps doctorDeps) []doctorCheck {
	consumers := s3Consumers(cfg)
	if len(consumers) == 0 {
		return []doctorCheck{{Name: "storage.s3", Status: statusSkip, Detail: "no enabled feature uses S3"}}
	}
	s3 := config.NormalizeS3Config(cfg.Storage.S3)
	checks := make([]doctorCheck, 0, 3)
	if s3.Bucket == "" {
		checks = append(checks, doctorCheck{
			Name:   "storage.s3.bucket",
			Status: statusFail,
			Detail: fmt.Sprintf("storage.s3.bucket is empty (used by %s)", strings.Join(consumers, ", ")),
			Hint:   "set storage.s3.bucket to the target bucket",
		})
	} else {
		checks = append(checks, doctorCheck{Name: "storage.s3.bucket", Status: statusOK, Detail: fmt.Sprintf("%s (used by %s)", s3.Bucket, strings.Join(consumers, ", "))})
	}
	missing := make([]string, 0, 2)
	if strings.TrimSpace(deps.Getenv(s3.AccessKeyEnv)) == "" {
		missing = append(missing, s3.AccessKeyEnv)
	}
	if strings.TrimSpace(deps.Getenv(s3.SecretKeyEnv)) == "" {
		missing = append(missing, s3.SecretKeyEnv)
	}
	if len(missing) > 0 {
		checks = append(checks, doctorCheck{
			Name:   "storage.s3.credentials",
			Status: statusWarn,
			Detail: fmt.Sprintf("environment variable(s) not set: %s", strings.Join(missing, ", ")),
			Hint:   "export the credential variables named by storage.s3.access_key_env and secret_key_env",
		})
	} else {
		checks = append(checks, doctorCheck{Name: "storage.s3.credentials", Status: statusOK, Detail: fmt.Sprintf("%s and %s are set", s3.AccessKeyEnv, s3.SecretKeyEnv)})
	}
	return checks
}

// TemplateDirPrefix returns the literal directory prefix of a path template
// such as "./record/{date}/{stream_key}.fmp4", cutting at the first template
// placeholder. Paths without placeholders use filepath.Dir.
func TemplateDirPrefix(path string) string {
	if idx := strings.Index(path, "{"); idx >= 0 {
		prefix := path[:idx]
		prefix = strings.TrimRightFunc(prefix, func(r rune) bool { return r == '/' || r == filepath.Separator })
		if prefix == "" {
			prefix = "."
		}
		return prefix
	}
	return filepath.Dir(path)
}

func directoryChecks(cfg *config.Config, deps doctorDeps) []doctorCheck {
	type dirRequirement struct {
		name   string
		reason string
		dir    string
	}
	var reqs []dirRequirement
	if cfg.Capture.Enabled && !strings.EqualFold(strings.TrimSpace(cfg.Capture.Storage), "s3") {
		reqs = append(reqs, dirRequirement{"dirs.capture", "capture artifacts", cfg.Capture.OutputDir})
	}
	if cfg.Record.Enabled && strings.TrimSpace(cfg.Record.Path) != "" {
		reqs = append(reqs, dirRequirement{"dirs.record", "recordings", TemplateDirPrefix(cfg.Record.Path)})
	}
	if cfg.DVR.Enabled && strings.TrimSpace(cfg.DVR.Path) != "" {
		reqs = append(reqs, dirRequirement{"dirs.dvr", "DVR segments", TemplateDirPrefix(cfg.DVR.Path)})
	}
	if cfg.VoiceAI.Enabled && !strings.EqualFold(strings.TrimSpace(cfg.VoiceAI.Recording.Storage), "s3") && strings.TrimSpace(cfg.VoiceAI.Recording.Dir) != "" {
		reqs = append(reqs, dirRequirement{"dirs.voiceai", "voice AI recordings", cfg.VoiceAI.Recording.Dir})
	}
	if cfg.API.Enabled && strings.TrimSpace(cfg.API.Audit.Path) != "" {
		reqs = append(reqs, dirRequirement{"dirs.audit", "audit log", filepath.Dir(cfg.API.Audit.Path)})
	}
	persist := []struct {
		name string
		cfg  config.PersistConfig
	}{
		{"moderation.persist", cfg.Moderation.Persist},
		{"transcript.persist", cfg.Transcript.Persist},
		{"privacy.consent.persist", cfg.Privacy.Consent.Persist},
	}
	for _, p := range persist {
		if p.cfg.Enabled && config.PersistStorageName(p.cfg) == "file" && strings.TrimSpace(p.cfg.Path) != "" {
			reqs = append(reqs, dirRequirement{"dirs." + p.name, "persisted records", p.cfg.Path})
		}
	}
	if len(reqs) == 0 {
		return []doctorCheck{{Name: "dirs", Status: statusSkip, Detail: "no enabled feature writes local files"}}
	}
	checks := make([]doctorCheck, 0, len(reqs))
	for _, req := range reqs {
		raw := strings.TrimSpace(req.dir)
		resolved, err := config.ResolveUserPath(raw)
		if err != nil {
			checks = append(checks, doctorCheck{
				Name:   req.name,
				Status: statusFail,
				Detail: fmt.Sprintf("cannot resolve %q for %s: %v", raw, req.reason, err),
				Hint:   "use an absolute path or a ~/... path",
			})
			continue
		}
		if err := deps.ProbeDir(resolved); err != nil {
			checks = append(checks, doctorCheck{
				Name:   req.name,
				Status: statusFail,
				Detail: fmt.Sprintf("%s for %s is not writable: %v", resolved, req.reason, err),
				Hint:   "create the directory or change the configured path",
			})
			continue
		}
		checks = append(checks, doctorCheck{Name: req.name, Status: statusOK, Detail: fmt.Sprintf("%s is writable (%s)", resolved, req.reason)})
	}
	return checks
}

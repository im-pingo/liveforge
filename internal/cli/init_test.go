package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/im-pingo/liveforge/config"
)

func runInitCommand(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code, handled := Main(args, "test", &stdout, &stderr)
	if !handled {
		t.Fatalf("init command was not dispatched: %v", args)
	}
	return code, stdout.String(), stderr.String()
}

func assertSecureDefaults(t *testing.T, cfg *config.Config) {
	t.Helper()
	if !cfg.Auth.Enabled {
		t.Fatal("auth must be enabled by default")
	}
	if cfg.Auth.Publish.Mode != "token" || strings.TrimSpace(cfg.Auth.Publish.Token.Secret) == "" {
		t.Fatalf("publish token auth is not configured: %+v", cfg.Auth.Publish)
	}
	if cfg.Auth.Subscribe.Mode != "token" || strings.TrimSpace(cfg.Auth.Subscribe.Token.Secret) == "" {
		t.Fatalf("subscribe token auth is not configured: %+v", cfg.Auth.Subscribe)
	}
	if cfg.Auth.Publish.Token.Secret == cfg.Auth.Subscribe.Token.Secret {
		t.Fatal("publish and subscribe secrets must differ")
	}
	if strings.TrimSpace(cfg.API.Auth.BearerToken) == "" {
		t.Fatal("api bearer token must be generated")
	}
	if cfg.API.Console.Username != "admin" {
		t.Fatalf("console username = %q, want admin", cfg.API.Console.Username)
	}
	if cfg.API.Console.Password == "admin" || len(cfg.API.Console.Password) < 20 {
		t.Fatalf("console password is not a strong generated secret: %q", cfg.API.Console.Password)
	}
	if cfg.API.Console.Role != "admin" {
		t.Fatalf("console role = %q, want admin", cfg.API.Console.Role)
	}
}

func TestInitProfilesGenerateLoadableConfigs(t *testing.T) {
	cases := []struct {
		profile string
		check   func(t *testing.T, cfg *config.Config)
	}{
		{ProfileMinimal, func(t *testing.T, cfg *config.Config) {
			if !cfg.RTMP.Enabled || !cfg.HTTP.Enabled || !cfg.API.Enabled || !cfg.Metrics.Enabled {
				t.Fatal("minimal profile must enable rtmp, http_stream, api and metrics")
			}
			if cfg.WebRTC.Enabled || cfg.Analyze.Enabled || cfg.Record.Enabled || cfg.SIP.Enabled || cfg.GB28181.Enabled || cfg.Capture.Enabled {
				t.Fatal("minimal profile must not enable optional modules")
			}
		}},
		{ProfileAI, func(t *testing.T, cfg *config.Config) {
			if !cfg.WebRTC.Enabled || !cfg.Analyze.Enabled || !cfg.Moderation.Enabled || !cfg.Transcript.Enabled || !cfg.Capture.Enabled || !cfg.AIGC.Enabled {
				t.Fatal("ai profile must enable webrtc, analyze, moderation, transcript, capture and aigc")
			}
			if !cfg.HTTP.Subtitles.Enabled || !cfg.HTTP.Subtitles.Bridge.Enabled || !cfg.HTTP.Metadata.Enabled || !cfg.HTTP.Metadata.Bridge.Enabled {
				t.Fatal("ai profile must enable subtitle and metadata bridges")
			}
			if cfg.Record.Enabled || cfg.SIP.Enabled {
				t.Fatal("ai profile must not enable record or sip")
			}
		}},
		{ProfileLiveCommerce, func(t *testing.T, cfg *config.Config) {
			if !cfg.SRT.Enabled || !cfg.Record.Enabled || !cfg.DVR.Enabled || !cfg.WebRTC.Enabled || !cfg.Analyze.Enabled {
				t.Fatal("live-commerce profile must enable srt, record, dvr, webrtc and analyze")
			}
			if !cfg.HTTP.Dubs.Enabled || !cfg.HTTP.Subtitles.Enabled || !cfg.HTTP.Metadata.Enabled {
				t.Fatal("live-commerce profile must enable dubs, subtitles and metadata")
			}
		}},
		{ProfileSurveillance, func(t *testing.T, cfg *config.Config) {
			if !cfg.SIP.Enabled || !cfg.GB28181.Enabled || !cfg.AlarmEnrich.Enabled || !cfg.Capture.Enabled || !cfg.Record.Enabled || !cfg.Analyze.Enabled {
				t.Fatal("surveillance profile must enable sip, gb28181, alarm_enrich, capture, record and analyze")
			}
			if !cfg.SIP.Auth.Enabled || strings.TrimSpace(cfg.SIP.Auth.Password) == "" {
				t.Fatal("surveillance profile must enable sip auth with a generated password")
			}
			if cfg.WebRTC.Enabled || cfg.DVR.Enabled {
				t.Fatal("surveillance profile must not enable webrtc or dvr")
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.profile, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "liveforge.yaml")
			code, stdout, stderr := runInitCommand(t, "init", "--profile", tc.profile, "-o", path)
			if code != 0 {
				t.Fatalf("init exit = %d, stderr = %s", code, stderr)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatalf("stat config: %v", err)
			}
			if perm := info.Mode().Perm(); perm != 0o600 {
				t.Fatalf("config mode = %o, want 600", perm)
			}
			cfg, err := config.Load(path)
			if err != nil {
				t.Fatalf("generated config is not loadable: %v", err)
			}
			assertSecureDefaults(t, cfg)
			tc.check(t, cfg)
			if !strings.Contains(stdout, cfg.API.Console.Password) {
				t.Fatal("init output must print the generated console password")
			}
			if !strings.Contains(stdout, cfg.API.Auth.BearerToken) {
				t.Fatal("init output must print the generated API token")
			}
			if strings.Contains(stdout, "admin/admin") {
				t.Fatal("init output must not advertise admin/admin")
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read config: %v", err)
			}
			if strings.Contains(string(raw), "password: admin") || strings.Contains(string(raw), "password: \"admin\"") {
				t.Fatal("generated config must not contain a default admin password")
			}
		})
	}
}

func TestInitSecretsAreUniquePerRun(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "first.yaml")
	second := filepath.Join(dir, "second.yaml")
	if code, _, stderr := runInitCommand(t, "init", "-o", first); code != 0 {
		t.Fatalf("first init failed: %s", stderr)
	}
	if code, _, stderr := runInitCommand(t, "init", "-o", second); code != 0 {
		t.Fatalf("second init failed: %s", stderr)
	}
	a, err := config.Load(first)
	if err != nil {
		t.Fatalf("load first: %v", err)
	}
	b, err := config.Load(second)
	if err != nil {
		t.Fatalf("load second: %v", err)
	}
	values := [][2]string{
		{a.API.Console.Password, b.API.Console.Password},
		{a.API.Auth.BearerToken, b.API.Auth.BearerToken},
		{a.Auth.Publish.Token.Secret, b.Auth.Publish.Token.Secret},
		{a.Auth.Subscribe.Token.Secret, b.Auth.Subscribe.Token.Secret},
	}
	for i, pair := range values {
		if pair[0] == pair[1] {
			t.Fatalf("secret %d is identical across runs", i)
		}
	}
}

func TestInitRefusesToOverwriteWithoutForce(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "liveforge.yaml")
	if code, _, stderr := runInitCommand(t, "init", "-o", path); code != 0 {
		t.Fatalf("first init failed: %s", stderr)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	code, _, stderr := runInitCommand(t, "init", "-o", path)
	if code == 0 {
		t.Fatal("second init without --force must fail")
	}
	if !strings.Contains(stderr, "--force") {
		t.Fatalf("error must mention --force, got %q", stderr)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if string(before) != string(after) {
		t.Fatal("existing config was modified without --force")
	}
	code, _, stderr = runInitCommand(t, "init", "-o", path, "--force")
	if code != 0 {
		t.Fatalf("init --force failed: %s", stderr)
	}
	overwritten, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if string(before) == string(overwritten) {
		t.Fatal("--force did not regenerate the config")
	}
}

func TestInitRejectsUnknownProfile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "liveforge.yaml")
	code, _, stderr := runInitCommand(t, "init", "--profile", "nope", "-o", path)
	if code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
	if !strings.Contains(stderr, "unknown profile") || !strings.Contains(stderr, "surveillance") {
		t.Fatalf("stderr = %q, want unknown profile with available list", stderr)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("failed init must not leave a config file behind")
	}
}

func TestInitRejectsInvalidAdminUser(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "liveforge.yaml")
	if code, _, _ := runInitCommand(t, "init", "--admin-user", "  ", "-o", path); code != 2 {
		t.Fatalf("blank admin user exit = %d, want 2", code)
	}
	if code, _, _ := runInitCommand(t, "init", "--admin-user", "bad user", "-o", path); code != 2 {
		t.Fatalf("admin user with whitespace exit = %d, want 2", code)
	}
}

func TestInitCustomAdminUser(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "liveforge.yaml")
	if code, _, stderr := runInitCommand(t, "init", "--admin-user", "ops", "-o", path); code != 0 {
		t.Fatalf("init failed: %s", stderr)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.API.Console.Username != "ops" {
		t.Fatalf("username = %q, want ops", cfg.API.Console.Username)
	}
}

func TestInitInstallsIntoNestedDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "dir", "liveforge.yaml")
	if code, _, stderr := runInitCommand(t, "init", "-o", path); code != 0 {
		t.Fatalf("init failed: %s", stderr)
	}
	if _, err := config.Load(path); err != nil {
		t.Fatalf("nested config is not loadable: %v", err)
	}
}

func TestInstallConfigRejectsInvalidYAMLWithoutLeavingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.yaml")
	err := installConfig(path, []byte("rtmp: [unterminated"), false)
	if err == nil {
		t.Fatal("expected validation error for malformed config")
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatal("invalid config must not be installed")
	}
	entries, readErr := os.ReadDir(dir)
	if readErr != nil {
		t.Fatalf("read dir: %v", readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("temporary files left behind: %v", entries)
	}
}

func TestRandomAlphabetSkipsOutOfRangeBytes(t *testing.T) {
	// 0xFF is rejected for a 10-character alphabet (limit 250); 0 and 1 map
	// to alphabet[0] and alphabet[1].
	got, err := randomAlphabet(bytes.NewReader([]byte{0xFF, 0xFF, 0x00, 0x01}), "abcdefghij", 2)
	if err != nil {
		t.Fatalf("randomAlphabet: %v", err)
	}
	if got != "ab" {
		t.Fatalf("randomAlphabet = %q, want ab", got)
	}
	if _, err := randomAlphabet(bytes.NewReader(nil), "abcdefghij", 2); err == nil {
		t.Fatal("expected error when the random source is exhausted")
	}
}

func TestInitUsageHelp(t *testing.T) {
	code, _, stderr := runInitCommand(t, "init", "-h")
	if code != 0 {
		t.Fatalf("init -h exit = %d, want 0", code)
	}
	if !strings.Contains(stderr, "--profile") {
		t.Fatalf("usage output missing --profile: %q", stderr)
	}
}

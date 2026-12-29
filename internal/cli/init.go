package cli

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/template"

	"github.com/im-pingo/liveforge/config"
)

// Profile names accepted by `liveforge init --profile`.
const (
	ProfileMinimal      = "minimal"
	ProfileAI           = "ai"
	ProfileLiveCommerce = "live-commerce"
	ProfileSurveillance = "surveillance"
)

// InitProfiles lists the profiles accepted by `liveforge init --profile`.
var InitProfiles = []string{ProfileMinimal, ProfileAI, ProfileLiveCommerce, ProfileSurveillance}

// passwordAlphabet omits visually ambiguous characters (I, l, O, 0).
const passwordAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"

type initTemplateData struct {
	Profile         string
	Output          string
	AdminUser       string
	AdminPassword   string
	APIToken        string
	PublishSecret   string
	SubscribeSecret string
	SIPPassword     string
	AnalyzeEndpoint string

	Bridges     bool
	Dubs        bool
	WebRTC      bool
	SRT         bool
	SIP         bool
	Record      bool
	Capture     bool
	Analyze     bool
	Moderation  bool
	Transcript  bool
	AlarmEnrich bool
	AIGC        bool
	DVR         bool
}

type initSecrets struct {
	AdminPassword   string
	APIToken        string
	PublishSecret   string
	SubscribeSecret string
	SIPPassword     string
}

type initOptions struct {
	profile   string
	output    string
	force     bool
	adminUser string
}

func profileTemplateData(profile string) (initTemplateData, error) {
	switch profile {
	case ProfileMinimal:
		return initTemplateData{}, nil
	case ProfileAI:
		return initTemplateData{
			Bridges:         true,
			WebRTC:          true,
			Capture:         true,
			Analyze:         true,
			Moderation:      true,
			Transcript:      true,
			AIGC:            true,
			AnalyzeEndpoint: "http://127.0.0.1:9000/analyze",
		}, nil
	case ProfileLiveCommerce:
		return initTemplateData{
			Bridges:         true,
			Dubs:            true,
			WebRTC:          true,
			SRT:             true,
			Record:          true,
			Capture:         true,
			Analyze:         true,
			Moderation:      true,
			Transcript:      true,
			AIGC:            true,
			DVR:             true,
			AnalyzeEndpoint: "http://127.0.0.1:9000/analyze",
		}, nil
	case ProfileSurveillance:
		return initTemplateData{
			SIP:             true,
			Record:          true,
			Capture:         true,
			Analyze:         true,
			Moderation:      true,
			AlarmEnrich:     true,
			AIGC:            true,
			AnalyzeEndpoint: "http://127.0.0.1:9000/analyze",
		}, nil
	}
	return initTemplateData{}, fmt.Errorf("unknown profile %q (available: %s)", profile, strings.Join(InitProfiles, ", "))
}

func randomAlphabet(r io.Reader, alphabet string, n int) (string, error) {
	if n <= 0 || len(alphabet) == 0 || len(alphabet) > 256 {
		return "", fmt.Errorf("invalid random alphabet request")
	}
	limit := 256 - 256%len(alphabet)
	out := make([]byte, 0, n)
	buf := make([]byte, n*2)
	for len(out) < n {
		if _, err := io.ReadFull(r, buf); err != nil {
			return "", fmt.Errorf("generate random secret: %w", err)
		}
		for _, b := range buf {
			if int(b) >= limit {
				continue
			}
			out = append(out, alphabet[int(b)%len(alphabet)])
			if len(out) == n {
				break
			}
		}
	}
	return string(out), nil
}

func randomHex(r io.Reader, nBytes int) (string, error) {
	buf := make([]byte, nBytes)
	if _, err := io.ReadFull(r, buf); err != nil {
		return "", fmt.Errorf("generate random secret: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

func newInitSecrets(r io.Reader) (initSecrets, error) {
	var s initSecrets
	var err error
	if s.AdminPassword, err = randomAlphabet(r, passwordAlphabet, 24); err != nil {
		return initSecrets{}, err
	}
	if s.APIToken, err = randomHex(r, 24); err != nil {
		return initSecrets{}, err
	}
	s.APIToken = "lf_" + s.APIToken
	if s.PublishSecret, err = randomHex(r, 32); err != nil {
		return initSecrets{}, err
	}
	if s.SubscribeSecret, err = randomHex(r, 32); err != nil {
		return initSecrets{}, err
	}
	if s.SIPPassword, err = randomAlphabet(r, passwordAlphabet, 20); err != nil {
		return initSecrets{}, err
	}
	return s, nil
}

func renderInitConfig(opts initOptions, r io.Reader) ([]byte, initSecrets, error) {
	data, err := profileTemplateData(opts.profile)
	if err != nil {
		return nil, initSecrets{}, err
	}
	secrets, err := newInitSecrets(r)
	if err != nil {
		return nil, initSecrets{}, err
	}
	data.Profile = opts.profile
	data.Output = opts.output
	data.AdminUser = strconv.Quote(opts.adminUser)
	data.AdminPassword = strconv.Quote(secrets.AdminPassword)
	data.APIToken = strconv.Quote(secrets.APIToken)
	data.PublishSecret = strconv.Quote(secrets.PublishSecret)
	data.SubscribeSecret = strconv.Quote(secrets.SubscribeSecret)
	data.SIPPassword = strconv.Quote(secrets.SIPPassword)

	var buf strings.Builder
	if err := initTemplate.Execute(&buf, data); err != nil {
		return nil, initSecrets{}, fmt.Errorf("render configuration: %w", err)
	}
	return []byte(buf.String()), secrets, nil
}

// installConfig validates the rendered configuration in a temporary file
// before installing it at path so a failed render never leaves a broken
// config behind and never clobbers an existing file.
func installConfig(path string, data []byte, force bool) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	if !force {
		if _, err := os.Lstat(path); err == nil {
			return fmt.Errorf("%s already exists; pass --force to overwrite", path)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}

	tmp, err := os.CreateTemp(dir, ".liveforge-init-*.yaml")
	if err != nil {
		return fmt.Errorf("create temporary config: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write temporary config: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("set config permissions: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("close temporary config: %w", err)
	}
	if _, err := config.Load(tmpPath); err != nil {
		cleanup()
		return fmt.Errorf("generated configuration failed validation: %w", err)
	}

	if !force {
		// O_EXCL keeps a concurrent creation from being overwritten.
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			cleanup()
			if errors.Is(err, os.ErrExist) {
				return fmt.Errorf("%s already exists; pass --force to overwrite", path)
			}
			return err
		}
		if _, err := f.Write(data); err != nil {
			_ = f.Close()
			_ = os.Remove(path)
			cleanup()
			return fmt.Errorf("write config: %w", err)
		}
		if err := f.Close(); err != nil {
			_ = os.Remove(path)
			cleanup()
			return fmt.Errorf("close config: %w", err)
		}
		cleanup()
		return nil
	}
	if err := os.Rename(tmpPath, path); err != nil {
		cleanup()
		return fmt.Errorf("install config: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("set config permissions: %w", err)
	}
	return nil
}

func runInit(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	profile := fs.String("profile", ProfileMinimal, "configuration profile: "+strings.Join(InitProfiles, ", "))
	output := fs.String("o", "liveforge.yaml", "output configuration path")
	force := fs.Bool("force", false, "overwrite an existing configuration file")
	adminUser := fs.String("admin-user", "admin", "console administrator username")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: liveforge init [--profile minimal|ai|live-commerce|surveillance] [-o liveforge.yaml] [--force] [--admin-user admin]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "liveforge init: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	user := strings.TrimSpace(*adminUser)
	if user == "" {
		fmt.Fprintln(stderr, "liveforge init: --admin-user must not be blank")
		return 2
	}
	if strings.ContainsAny(user, " \t\r\n\"'\\") {
		fmt.Fprintln(stderr, "liveforge init: --admin-user must not contain whitespace or quote characters")
		return 2
	}
	if strings.TrimSpace(*output) == "" {
		fmt.Fprintln(stderr, "liveforge init: output path must not be blank")
		return 2
	}

	opts := initOptions{profile: *profile, output: *output, force: *force, adminUser: user}
	data, secrets, err := renderInitConfig(opts, rand.Reader)
	if err != nil {
		fmt.Fprintf(stderr, "liveforge init: %v\n", err)
		return 2
	}
	if err := installConfig(opts.output, data, opts.force); err != nil {
		fmt.Fprintf(stderr, "liveforge init: %v\n", err)
		return 1
	}

	abs, err := filepath.Abs(opts.output)
	if err != nil {
		abs = opts.output
	}
	fmt.Fprintf(stdout, "wrote %s (profile: %s)\n", opts.output, opts.profile)
	fmt.Fprintf(stdout, "console:  http://localhost:8080/console\n")
	fmt.Fprintf(stdout, "username: %s\n", user)
	fmt.Fprintf(stdout, "password: %s\n", secrets.AdminPassword)
	fmt.Fprintf(stdout, "api token: %s\n", secrets.APIToken)
	fmt.Fprintf(stdout, "next:\n")
	fmt.Fprintf(stdout, "  liveforge doctor -c %s\n", opts.output)
	fmt.Fprintf(stdout, "  liveforge -c %s\n", opts.output)
	fmt.Fprintf(stdout, "  liveforge token -c %s --action publish --stream live/demo\n", opts.output)
	fmt.Fprintf(stdout, "config:   %s\n", abs)
	return 0
}

var initTemplate = template.Must(template.New("liveforge-init").Parse(`# LiveForge configuration generated by "liveforge init --profile {{.Profile}}".
#
# The secrets in this file are unique to this installation. Keep it private
# (file mode 0600) and never commit it to version control.
#
# Start the server:   liveforge -c {{.Output}}
# Open the console:   http://localhost:8080/console
# Check this config:  liveforge doctor -c {{.Output}}

server:
  name: liveforge
  log_level: info

# TLS is off for local development. Before exposing this server publicly,
# set tls.cert_file and tls.key_file, or tls.auto: true for a self-signed
# certificate.
tls:
  auto: false

rtmp:
  enabled: true
  listen: ":1935"

http_stream:
  enabled: true
  listen: ":8080"
  cors: true
  llhls:
    enabled: true
{{- if .Bridges}}
  # AI subtitle and timed-metadata tracks are exposed as WebVTT and metadata
  # playlists next to the stream.
  subtitles:
    enabled: true
    bridge:
      enabled: true
      stream_pattern: "*"
  metadata:
    enabled: true
    bridge:
      enabled: true
      stream_pattern: "*"
{{- end}}
{{- if .Dubs}}
  # Dubbed companion audio renditions appear as extra HLS audio tracks.
  dubs:
    enabled: true
{{- end}}

websocket:
  enabled: true
{{- if .WebRTC}}

webrtc:
  enabled: true
  listen: ":8443"
  gcc:
    enabled: true
{{- end}}
{{- if .SRT}}

srt:
  enabled: true
  listen: ":6000"
{{- end}}
{{- if .SIP}}

sip:
  enabled: true
  listen: ":5060"
  server_id: "34020000002000000001"
  domain: "3402000000"
  auth:
    enabled: true
    password: {{.SIPPassword}}
  gateway:
    enabled: true

gb28181:
  enabled: true
{{- end}}

auth:
  enabled: true
  publish:
    mode: token
    token:
      secret: {{.PublishSecret}}
  subscribe:
    mode: token
    token:
      secret: {{.SubscribeSecret}}
{{- if .Record}}

record:
  enabled: true
  stream_pattern: "*"
  format: fmp4
  path: "./record/{date}/{stream_key}_{time}.{ext}"
  segment:
    mode: duration
    duration: 30m
{{- end}}
{{- if .Capture}}

capture:
  enabled: true
  output_dir: "./captures"
{{- end}}
{{- if .Analyze}}

# Point endpoint at an analysis backend. The examples/ai-backends stack ships a
# mock backend that listens on this address.
analyze:
  enabled: true
  stream_pattern: "*"
  endpoint: "{{.AnalyzeEndpoint}}"
{{- end}}
{{- if .Moderation}}

moderation:
  enabled: true
  stream_pattern: "*"
  rules:
    - type: moderation
      label: nsfw
      min_score: 0.8
      action: event
{{- end}}
{{- if .Transcript}}

transcript:
  enabled: true
  stream_pattern: "*"
  from_analysis: true
{{- end}}
{{- if .AlarmEnrich}}

alarm_enrich:
  enabled: true
  stream_pattern: "*"
  snapshot: true
  clip: true
{{- end}}
{{- if .AIGC}}

aigc:
  enabled: true
  stream_pattern: "*"
{{- end}}
{{- if .DVR}}

dvr:
  enabled: true
  listen: ":8070"
  stream_pattern: "*"
  path: "./dvr/{stream_key}"
{{- end}}

api:
  enabled: true
  listen: ":8090"
  auth:
    bearer_token: {{.APIToken}}
  console:
    username: {{.AdminUser}}
    password: {{.AdminPassword}}
    role: admin
  audit:
    max_entries: 1000

metrics:
  enabled: true
  listen: ":9090"
`))

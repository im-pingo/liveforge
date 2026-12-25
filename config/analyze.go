package config

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultAnalyzeBackend is the implicit backend built from top-level settings.
	DefaultAnalyzeBackend = "default"

	AnalyzeSamplingAll       = "all"
	AnalyzeSamplingKeyframes = "keyframes"
	AnalyzeSamplingFPS       = "fps"

	AnalyzeFormatRaw  = "raw"
	AnalyzeFormatJPEG = "jpeg"

	AnalyzeAudioFormatRaw    = "raw"
	AnalyzeAudioFormatPCM16K = "pcm16k"

	DefaultAnalyzeMaxSessionsPerStream = 4
	DefaultAnalyzeFFmpegPath           = "ffmpeg"
	DefaultAnalyzeVADThresholdDB       = -45.0
	DefaultAnalyzeTriggerDuration      = 30 * time.Second
	DefaultAnalyzeTriggerCooldown      = 30 * time.Second
)

var analyzeBackendNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,31}$`)

// AnalyzePolicy is the sampling, packaging, and VAD subset of an analysis
// configuration. Session requests may override these fields per session.
type AnalyzePolicy struct {
	Video          bool
	Audio          bool
	Sampling       string
	Format         string
	AudioFormat    string
	VAD            bool
	VADThresholdDB float64
	FFmpegPath     string
}

// Policy returns the sampling policy of cfg.
func (cfg AnalyzeConfig) Policy() AnalyzePolicy {
	return AnalyzePolicy{
		Video:          cfg.Video,
		Audio:          cfg.Audio,
		Sampling:       cfg.Sampling,
		Format:         cfg.Format,
		AudioFormat:    cfg.AudioFormat,
		VAD:            cfg.VAD,
		VADThresholdDB: cfg.VADThresholdDB,
		FFmpegPath:     cfg.FFmpegPath,
	}
}

// EffectiveMaxSessionsPerStream returns the per-stream session cap, applying
// the default when the configured value is zero.
func (cfg AnalyzeConfig) EffectiveMaxSessionsPerStream() int {
	if cfg.MaxSessionsPerStream <= 0 {
		return DefaultAnalyzeMaxSessionsPerStream
	}
	return cfg.MaxSessionsPerStream
}

// EffectiveFFmpegPath returns the ffmpeg executable path, applying the default
// when blank.
func (cfg AnalyzeConfig) EffectiveFFmpegPath() string {
	if path := strings.TrimSpace(cfg.FFmpegPath); path != "" {
		return path
	}
	return DefaultAnalyzeFFmpegPath
}

// ParseAnalyzeSampling parses an analyze sampling policy. Empty selects all
// frames, "keyframes" keeps only keyframes, and "fps:N" samples at most N
// video frames per second (0.1 to 30).
func ParseAnalyzeSampling(raw string) (kind string, fps float64, err error) {
	value := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case value == "", value == AnalyzeSamplingAll:
		return AnalyzeSamplingAll, 0, nil
	case value == AnalyzeSamplingKeyframes:
		return AnalyzeSamplingKeyframes, 0, nil
	case strings.HasPrefix(value, "fps:"):
		rate, parseErr := strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(value, "fps:")), 64)
		if parseErr != nil || math.IsNaN(rate) || math.IsInf(rate, 0) || rate < 0.1 || rate > 30 {
			return "", 0, errors.New("must be all, keyframes, or fps:N with a rate between 0.1 and 30")
		}
		return AnalyzeSamplingFPS, rate, nil
	default:
		return "", 0, errors.New("must be all, keyframes, or fps:N with a rate between 0.1 and 30")
	}
}

// AnalyzeSamplingLabel returns the canonical sampling label: "all",
// "keyframes", or "fps:N".
func AnalyzeSamplingLabel(kind string, fps float64) string {
	switch kind {
	case AnalyzeSamplingKeyframes:
		return AnalyzeSamplingKeyframes
	case AnalyzeSamplingFPS:
		return "fps:" + strconv.FormatFloat(fps, 'f', -1, 64)
	default:
		return AnalyzeSamplingAll
	}
}

// NormalizeAnalyzeFormat validates the job media format.
func NormalizeAnalyzeFormat(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", AnalyzeFormatRaw:
		return AnalyzeFormatRaw, nil
	case AnalyzeFormatJPEG:
		return AnalyzeFormatJPEG, nil
	default:
		return "", errors.New("must be raw or jpeg")
	}
}

// NormalizeAnalyzeAudioFormat validates the audio packaging format.
func NormalizeAnalyzeAudioFormat(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", AnalyzeAudioFormatRaw:
		return AnalyzeAudioFormatRaw, nil
	case AnalyzeAudioFormatPCM16K:
		return AnalyzeAudioFormatPCM16K, nil
	default:
		return "", errors.New("must be raw or pcm16k")
	}
}

// ValidateAnalyzePolicy checks sampling, format, audio_format, and VAD
// combinations. prefix is the config field prefix used in error messages.
func ValidateAnalyzePolicy(policy AnalyzePolicy, prefix string) error {
	kind, _, err := ParseAnalyzeSampling(policy.Sampling)
	if err != nil {
		return fmt.Errorf("%s.sampling %s", prefix, err.Error())
	}
	format, err := NormalizeAnalyzeFormat(policy.Format)
	if err != nil {
		return fmt.Errorf("%s.format %s", prefix, err.Error())
	}
	audioFormat, err := NormalizeAnalyzeAudioFormat(policy.AudioFormat)
	if err != nil {
		return fmt.Errorf("%s.audio_format %s", prefix, err.Error())
	}
	if !policy.Video && !policy.Audio {
		return fmt.Errorf("%s.video or %s.audio must be enabled", prefix, prefix)
	}
	if format == AnalyzeFormatJPEG {
		if kind == AnalyzeSamplingAll {
			return fmt.Errorf("%s.format jpeg requires %s.sampling keyframes or fps:N", prefix, prefix)
		}
		if !policy.Video {
			return fmt.Errorf("%s.format jpeg requires %s.video to be enabled", prefix, prefix)
		}
		if strings.TrimSpace(policy.FFmpegPath) == "" {
			return fmt.Errorf("%s.ffmpeg_path must not be blank when %s.format is jpeg", prefix, prefix)
		}
	}
	if audioFormat == AnalyzeAudioFormatPCM16K && !policy.Audio {
		return fmt.Errorf("%s.audio_format pcm16k requires %s.audio to be enabled", prefix, prefix)
	}
	if policy.VAD {
		if audioFormat != AnalyzeAudioFormatPCM16K {
			return fmt.Errorf("%s.vad requires %s.audio_format pcm16k", prefix, prefix)
		}
		if policy.Video {
			return fmt.Errorf("%s.vad requires %s.video to be disabled", prefix, prefix)
		}
		if !policy.Audio {
			return fmt.Errorf("%s.vad requires %s.audio to be enabled", prefix, prefix)
		}
		if policy.VADThresholdDB < -90 || policy.VADThresholdDB > 0 {
			return fmt.Errorf("%s.vad_threshold_db must be between -90 and 0", prefix)
		}
	}
	return nil
}

// ResolvedAnalyzeBackend is one named backend with top-level settings merged in.
type ResolvedAnalyzeBackend struct {
	Name   string
	Config AnalyzeConfig
}

// ResolveAnalyzeBackends returns the implicit "default" backend followed by
// each configured named backend with inherited settings resolved.
func ResolveAnalyzeBackends(cfg AnalyzeConfig) []ResolvedAnalyzeBackend {
	base := cfg
	base.Backends = nil
	base.Triggers = AnalyzeTriggerConfig{}
	out := make([]ResolvedAnalyzeBackend, 0, len(cfg.Backends)+1)
	out = append(out, ResolvedAnalyzeBackend{Name: DefaultAnalyzeBackend, Config: base})
	for _, backend := range cfg.Backends {
		out = append(out, ResolvedAnalyzeBackend{Name: backend.Name, Config: mergeAnalyzeBackend(base, backend)})
	}
	return out
}

// ResolveAnalyzeBackend resolves one named backend. An empty name selects the
// default backend.
func ResolveAnalyzeBackend(cfg AnalyzeConfig, name string) (ResolvedAnalyzeBackend, bool) {
	want := strings.TrimSpace(name)
	if want == "" {
		want = DefaultAnalyzeBackend
	}
	for _, backend := range ResolveAnalyzeBackends(cfg) {
		if strings.EqualFold(backend.Name, want) {
			return backend, true
		}
	}
	return ResolvedAnalyzeBackend{}, false
}

// ResolveAnalyzeTrigger returns the backend an event-triggered session uses,
// with trigger-level overrides applied. ok is false when triggers are disabled
// or the configured backend does not exist.
func ResolveAnalyzeTrigger(cfg AnalyzeConfig) (ResolvedAnalyzeBackend, bool) {
	if !cfg.Triggers.Enabled {
		return ResolvedAnalyzeBackend{}, false
	}
	backend, ok := ResolveAnalyzeBackend(cfg, cfg.Triggers.Backend)
	if !ok {
		return ResolvedAnalyzeBackend{}, false
	}
	if cfg.Triggers.Sampling != "" {
		backend.Config.Sampling = cfg.Triggers.Sampling
	}
	if cfg.Triggers.Format != "" {
		backend.Config.Format = cfg.Triggers.Format
	}
	if cfg.Triggers.AudioFormat != "" {
		backend.Config.AudioFormat = cfg.Triggers.AudioFormat
	}
	if cfg.Triggers.Interval > 0 {
		backend.Config.Interval = cfg.Triggers.Interval
	}
	return backend, true
}

func mergeAnalyzeBackend(base AnalyzeConfig, backend AnalyzeBackendConfig) AnalyzeConfig {
	out := base
	if backend.Mode != "" {
		out.Mode = backend.Mode
	}
	if backend.Endpoint != "" {
		out.Endpoint = backend.Endpoint
		if backend.StreamEndpoint == "" {
			out.StreamEndpoint = ""
		}
	}
	if backend.StreamEndpoint != "" {
		out.StreamEndpoint = backend.StreamEndpoint
	}
	if backend.StreamPattern != "" {
		out.StreamPattern = backend.StreamPattern
	}
	if backend.Interval != 0 {
		out.Interval = backend.Interval
	}
	if backend.Headers != nil {
		out.Headers = backend.Headers
	}
	if backend.Sampling != "" {
		out.Sampling = backend.Sampling
	}
	if backend.Format != "" {
		out.Format = backend.Format
	}
	if backend.AudioFormat != "" {
		out.AudioFormat = backend.AudioFormat
	}
	if backend.VAD != nil {
		out.VAD = *backend.VAD
	}
	if backend.Video != nil {
		out.Video = *backend.Video
	}
	if backend.Audio != nil {
		out.Audio = *backend.Audio
	}
	return out
}

// ValidateAnalyzeConfig checks the optional out-of-process analysis pipeline.
// Disabled analysis accepts any values so a staged configuration remains
// loadable; enabling it requires a usable HTTP backend and bounded jobs.
func ValidateAnalyzeConfig(cfg AnalyzeConfig) error {
	if !cfg.Enabled {
		return nil
	}
	if err := validateAnalyzeTransport(cfg, "analyze"); err != nil {
		return err
	}
	if err := ValidateAnalyzePolicy(cfg.Policy(), "analyze"); err != nil {
		return err
	}
	if cfg.MaxSessionsPerStream < 0 || cfg.MaxSessionsPerStream > 64 {
		return fmt.Errorf("analyze.max_sessions_per_stream must be between 0 and 64")
	}
	if err := validateAnalyzeHeaders(cfg.Headers, "analyze.headers"); err != nil {
		return err
	}
	seen := make(map[string]struct{}, len(cfg.Backends))
	for i, backend := range cfg.Backends {
		prefix := fmt.Sprintf("analyze.backends[%d]", i)
		name := strings.TrimSpace(backend.Name)
		if name == "" || !analyzeBackendNamePattern.MatchString(name) {
			return fmt.Errorf("%s.name must match [A-Za-z0-9][A-Za-z0-9_.-]{0,31}", prefix)
		}
		lower := strings.ToLower(name)
		if lower == DefaultAnalyzeBackend {
			return fmt.Errorf("%s.name must not be %q", prefix, DefaultAnalyzeBackend)
		}
		if _, dup := seen[lower]; dup {
			return fmt.Errorf("%s.name %q is duplicated", prefix, name)
		}
		seen[lower] = struct{}{}
		merged := mergeAnalyzeBackend(cfg, backend)
		if err := validateAnalyzeTransport(merged, prefix); err != nil {
			return err
		}
		if err := ValidateAnalyzePolicy(merged.Policy(), prefix); err != nil {
			return err
		}
		if backend.Headers != nil {
			if err := validateAnalyzeHeaders(backend.Headers, prefix+".headers"); err != nil {
				return err
			}
		}
	}
	return validateAnalyzeTriggers(cfg)
}

func validateAnalyzeTransport(cfg AnalyzeConfig, prefix string) error {
	mode := strings.ToLower(strings.TrimSpace(cfg.Mode))
	if mode == "" {
		mode = "jobs"
	}
	switch mode {
	case "jobs":
		rawEndpoint := strings.TrimSpace(cfg.Endpoint)
		if rawEndpoint == "" {
			return fmt.Errorf("%s.endpoint must be configured when analyze is enabled", prefix)
		}
		parsed, err := url.Parse(rawEndpoint)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return fmt.Errorf("%s.endpoint must be an absolute http or https URL", prefix)
		}
	case "stream":
		rawEndpoint := strings.TrimSpace(cfg.StreamEndpoint)
		field := prefix + ".stream_endpoint"
		if rawEndpoint == "" {
			rawEndpoint = strings.TrimSpace(cfg.Endpoint)
			field = prefix + ".endpoint"
		}
		if rawEndpoint == "" {
			return fmt.Errorf("%s.stream_endpoint must be configured when analyze.mode is stream", prefix)
		}
		parsed, err := url.Parse(rawEndpoint)
		if err != nil || parsed.Host == "" ||
			(parsed.Scheme != "ws" && parsed.Scheme != "wss" && parsed.Scheme != "http" && parsed.Scheme != "https") {
			return fmt.Errorf("%s must be an absolute ws, wss, http, or https URL", field)
		}
	default:
		return fmt.Errorf("%s.mode must be jobs or stream", prefix)
	}
	if strings.TrimSpace(cfg.StreamPattern) == "" {
		return fmt.Errorf("%s.stream_pattern must not be blank", prefix)
	}
	if cfg.Interval <= 0 {
		return fmt.Errorf("%s.interval must be greater than zero", prefix)
	}
	if cfg.Timeout <= 0 {
		return fmt.Errorf("%s.timeout must be greater than zero", prefix)
	}
	if cfg.QueueSize <= 0 {
		return fmt.Errorf("%s.queue_size must be greater than zero", prefix)
	}
	if cfg.Workers <= 0 {
		return fmt.Errorf("%s.workers must be greater than zero", prefix)
	}
	if cfg.MaxJobBytes < 1024 || cfg.MaxJobBytes > 64<<20 {
		return fmt.Errorf("%s.max_job_bytes must be between 1024 and 67108864", prefix)
	}
	if cfg.MaxFrames <= 0 || cfg.MaxFrames > 100000 {
		return fmt.Errorf("%s.max_frames must be between 1 and 100000", prefix)
	}
	return nil
}

func validateAnalyzeHeaders(headers map[string]string, prefix string) error {
	for name, value := range headers {
		if strings.TrimSpace(name) == "" || strings.ContainsAny(name, "\r\n") {
			return fmt.Errorf("%s contains an invalid header name", prefix)
		}
		if strings.ContainsAny(value, "\r\n") {
			return fmt.Errorf("%s[%s] contains a newline", prefix, name)
		}
	}
	return nil
}

func validateAnalyzeTriggers(cfg AnalyzeConfig) error {
	triggers := cfg.Triggers
	if !triggers.Enabled {
		return nil
	}
	if len(triggers.Events) == 0 {
		return fmt.Errorf("analyze.triggers.events must not be empty when analyze.triggers.enabled")
	}
	seen := make(map[string]struct{}, len(triggers.Events))
	for _, raw := range triggers.Events {
		name := strings.ToLower(strings.TrimSpace(raw))
		if name != "alarm" && name != "moderation" {
			return fmt.Errorf("analyze.triggers.events supports alarm and moderation")
		}
		if _, dup := seen[name]; dup {
			return fmt.Errorf("analyze.triggers.events contains duplicate %q", name)
		}
		seen[name] = struct{}{}
	}
	backend, ok := ResolveAnalyzeTrigger(cfg)
	if !ok {
		return fmt.Errorf("analyze.triggers.backend %q does not match a configured backend", strings.TrimSpace(triggers.Backend))
	}
	if err := ValidateAnalyzePolicy(backend.Config.Policy(), "analyze.triggers"); err != nil {
		return err
	}
	if triggers.Interval != 0 && (triggers.Interval < 100*time.Millisecond || triggers.Interval > 600*time.Second) {
		return fmt.Errorf("analyze.triggers.interval must be between 100ms and 600s")
	}
	if triggers.Duration < time.Second || triggers.Duration > time.Hour {
		return fmt.Errorf("analyze.triggers.duration must be between 1s and 1h")
	}
	if triggers.Cooldown < 0 || triggers.Cooldown > time.Hour {
		return fmt.Errorf("analyze.triggers.cooldown must be between 0 and 1h")
	}
	if triggers.StreamPattern != "" {
		if _, err := path.Match(triggers.StreamPattern, "x"); err != nil {
			return fmt.Errorf("analyze.triggers.stream_pattern is not a valid glob")
		}
	}
	return nil
}

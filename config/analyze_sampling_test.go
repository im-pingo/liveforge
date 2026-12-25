package config

import (
	"strings"
	"testing"
	"time"
)

func analyzeBool(v bool) *bool { return &v }

func validEnabledAnalyze() AnalyzeConfig {
	cfg := Defaults().Analyze
	cfg.Enabled = true
	cfg.Endpoint = "http://127.0.0.1:9000/analyze"
	return cfg
}

func TestAnalyzeConfigSamplingDefaults(t *testing.T) {
	cfg := Defaults().Analyze
	if cfg.Sampling != AnalyzeSamplingAll || cfg.Format != AnalyzeFormatRaw || cfg.AudioFormat != AnalyzeAudioFormatRaw {
		t.Fatalf("unexpected sampling defaults: %+v", cfg)
	}
	if cfg.VAD || cfg.VADThresholdDB != DefaultAnalyzeVADThresholdDB {
		t.Fatalf("unexpected VAD defaults: %+v", cfg)
	}
	if cfg.FFmpegPath != DefaultAnalyzeFFmpegPath || cfg.MaxSessionsPerStream != DefaultAnalyzeMaxSessionsPerStream {
		t.Fatalf("unexpected path or session defaults: %+v", cfg)
	}
	if cfg.Triggers.Enabled || cfg.Triggers.Backend != DefaultAnalyzeBackend ||
		cfg.Triggers.Duration != DefaultAnalyzeTriggerDuration || cfg.Triggers.Cooldown != DefaultAnalyzeTriggerCooldown {
		t.Fatalf("unexpected trigger defaults: %+v", cfg.Triggers)
	}
	if len(cfg.Triggers.Events) != 2 || cfg.Triggers.Events[0] != "alarm" || cfg.Triggers.Events[1] != "moderation" {
		t.Fatalf("unexpected trigger events: %v", cfg.Triggers.Events)
	}
}

func TestParseAnalyzeSampling(t *testing.T) {
	valid := []struct {
		raw  string
		kind string
		fps  float64
	}{
		{"", AnalyzeSamplingAll, 0},
		{"all", AnalyzeSamplingAll, 0},
		{" ALL ", AnalyzeSamplingAll, 0},
		{"keyframes", AnalyzeSamplingKeyframes, 0},
		{" KeyFrames ", AnalyzeSamplingKeyframes, 0},
		{"fps:1", AnalyzeSamplingFPS, 1},
		{"FPS:2.5", AnalyzeSamplingFPS, 2.5},
		{"fps:0.1", AnalyzeSamplingFPS, 0.1},
		{"fps:30", AnalyzeSamplingFPS, 30},
	}
	for _, tc := range valid {
		kind, fps, err := ParseAnalyzeSampling(tc.raw)
		if err != nil {
			t.Errorf("ParseAnalyzeSampling(%q) error = %v", tc.raw, err)
			continue
		}
		if kind != tc.kind || fps != tc.fps {
			t.Errorf("ParseAnalyzeSampling(%q) = (%q, %v), want (%q, %v)", tc.raw, kind, fps, tc.kind, tc.fps)
		}
	}
	for _, raw := range []string{"keyframe", "fps:", "fps:0", "fps:-1", "fps:31", "fps:abc", "fps:NaN", "fps:+Inf", "every"} {
		if _, _, err := ParseAnalyzeSampling(raw); err == nil {
			t.Errorf("ParseAnalyzeSampling(%q) succeeded, want error", raw)
		}
	}
	if got := AnalyzeSamplingLabel(AnalyzeSamplingFPS, 2.5); got != "fps:2.5" {
		t.Errorf("AnalyzeSamplingLabel(fps, 2.5) = %q", got)
	}
	if got := AnalyzeSamplingLabel(AnalyzeSamplingFPS, 1); got != "fps:1" {
		t.Errorf("AnalyzeSamplingLabel(fps, 1) = %q", got)
	}
	if got := AnalyzeSamplingLabel(AnalyzeSamplingKeyframes, 0); got != AnalyzeSamplingKeyframes {
		t.Errorf("AnalyzeSamplingLabel(keyframes) = %q", got)
	}
	if got := AnalyzeSamplingLabel("", 0); got != AnalyzeSamplingAll {
		t.Errorf("AnalyzeSamplingLabel(empty) = %q", got)
	}
}

func TestNormalizeAnalyzeFormats(t *testing.T) {
	formats := map[string]string{"": AnalyzeFormatRaw, "raw": AnalyzeFormatRaw, " RAW ": AnalyzeFormatRaw, "jpeg": AnalyzeFormatJPEG, "JPEG": AnalyzeFormatJPEG}
	for raw, want := range formats {
		got, err := NormalizeAnalyzeFormat(raw)
		if err != nil || got != want {
			t.Errorf("NormalizeAnalyzeFormat(%q) = (%q, %v), want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"png", "jpg", "h264"} {
		if _, err := NormalizeAnalyzeFormat(raw); err == nil {
			t.Errorf("NormalizeAnalyzeFormat(%q) succeeded, want error", raw)
		}
	}
	audioFormats := map[string]string{"": AnalyzeAudioFormatRaw, "raw": AnalyzeAudioFormatRaw, "pcm16k": AnalyzeAudioFormatPCM16K, " PCM16K ": AnalyzeAudioFormatPCM16K}
	for raw, want := range audioFormats {
		got, err := NormalizeAnalyzeAudioFormat(raw)
		if err != nil || got != want {
			t.Errorf("NormalizeAnalyzeAudioFormat(%q) = (%q, %v), want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"pcm8k", "pcm48k", "wav"} {
		if _, err := NormalizeAnalyzeAudioFormat(raw); err == nil {
			t.Errorf("NormalizeAnalyzeAudioFormat(%q) succeeded, want error", raw)
		}
	}
}

func TestValidateAnalyzeConfigSamplingPolicy(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*AnalyzeConfig)
		want   string // empty means valid
	}{
		{"keyframes", func(c *AnalyzeConfig) { c.Sampling = "keyframes" }, ""},
		{"fps", func(c *AnalyzeConfig) { c.Sampling = "fps:2.5" }, ""},
		{"fps upper", func(c *AnalyzeConfig) { c.Sampling = "fps:30" }, ""},
		{"fps lower", func(c *AnalyzeConfig) { c.Sampling = "fps:0.1" }, ""},
		{"bad sampling", func(c *AnalyzeConfig) { c.Sampling = "keyframe" }, "analyze.sampling"},
		{"zero fps", func(c *AnalyzeConfig) { c.Sampling = "fps:0" }, "analyze.sampling"},
		{"too fast fps", func(c *AnalyzeConfig) { c.Sampling = "fps:30.1" }, "analyze.sampling"},
		{"nan fps", func(c *AnalyzeConfig) { c.Sampling = "fps:nan" }, "analyze.sampling"},
		{"bad format", func(c *AnalyzeConfig) { c.Format = "png" }, "analyze.format"},
		{"jpeg needs sampling", func(c *AnalyzeConfig) { c.Format = "jpeg" }, "analyze.format jpeg requires"},
		{"jpeg keyframes", func(c *AnalyzeConfig) { c.Format = "jpeg"; c.Sampling = "keyframes" }, ""},
		{"jpeg fps", func(c *AnalyzeConfig) { c.Format = "jpeg"; c.Sampling = "fps:1" }, ""},
		{"jpeg needs ffmpeg", func(c *AnalyzeConfig) { c.Format = "jpeg"; c.Sampling = "keyframes"; c.FFmpegPath = "  " }, "analyze.ffmpeg_path"},
		{"jpeg needs video", func(c *AnalyzeConfig) { c.Format = "jpeg"; c.Sampling = "keyframes"; c.Video = false }, "analyze.format jpeg requires analyze.video"},
		{"bad audio format", func(c *AnalyzeConfig) { c.AudioFormat = "pcm48k" }, "analyze.audio_format"},
		{"pcm16k needs audio", func(c *AnalyzeConfig) { c.AudioFormat = "pcm16k"; c.Audio = false }, "analyze.audio_format pcm16k requires"},
		{"pcm16k valid", func(c *AnalyzeConfig) { c.AudioFormat = "pcm16k" }, ""},
		{"vad needs pcm16k", func(c *AnalyzeConfig) { c.VAD = true }, "analyze.vad requires analyze.audio_format pcm16k"},
		{"vad needs audio only", func(c *AnalyzeConfig) { c.VAD = true; c.AudioFormat = "pcm16k" }, "analyze.vad requires analyze.video to be disabled"},
		{"vad valid", func(c *AnalyzeConfig) { c.VAD = true; c.AudioFormat = "pcm16k"; c.Video = false }, ""},
		{"vad threshold high", func(c *AnalyzeConfig) { c.VAD = true; c.AudioFormat = "pcm16k"; c.Video = false; c.VADThresholdDB = 1 }, "analyze.vad_threshold_db"},
		{"vad threshold low", func(c *AnalyzeConfig) {
			c.VAD = true
			c.AudioFormat = "pcm16k"
			c.Video = false
			c.VADThresholdDB = -91
		}, "analyze.vad_threshold_db"},
		{"max sessions negative", func(c *AnalyzeConfig) { c.MaxSessionsPerStream = -1 }, "analyze.max_sessions_per_stream"},
		{"max sessions high", func(c *AnalyzeConfig) { c.MaxSessionsPerStream = 65 }, "analyze.max_sessions_per_stream"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validEnabledAnalyze()
			tc.mutate(&cfg)
			err := ValidateAnalyzeConfig(cfg)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("ValidateAnalyzeConfig() error = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ValidateAnalyzeConfig() error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestValidateAnalyzeConfigBackends(t *testing.T) {
	valid := validEnabledAnalyze()
	valid.Backends = []AnalyzeBackendConfig{
		{
			Name:     "vlm",
			Mode:     "stream",
			Endpoint: "ws://127.0.0.1:9001/analyze",
			Sampling: "fps:1",
			Format:   "jpeg",
			Video:    analyzeBool(true),
			Audio:    analyzeBool(false),
		},
		{
			Name:          "asr",
			AudioFormat:   "pcm16k",
			Video:         analyzeBool(false),
			Audio:         analyzeBool(true),
			StreamPattern: "live/*",
		},
	}
	if err := ValidateAnalyzeConfig(valid); err != nil {
		t.Fatalf("valid backends rejected: %v", err)
	}

	cases := []struct {
		name     string
		backends []AnalyzeBackendConfig
		want     string
	}{
		{"missing name", []AnalyzeBackendConfig{{Endpoint: "http://b/x"}}, "analyze.backends[0].name"},
		{"bad name", []AnalyzeBackendConfig{{Name: "bad name!"}}, "analyze.backends[0].name"},
		{"reserved name", []AnalyzeBackendConfig{{Name: "Default"}}, `analyze.backends[0].name must not be "default"`},
		{"duplicate name", []AnalyzeBackendConfig{{Name: "VLM"}, {Name: "vlm"}}, `analyze.backends[1].name "vlm" is duplicated`},
		{"bad endpoint", []AnalyzeBackendConfig{{Name: "bad", Endpoint: "ftp://example.com/x"}}, "analyze.backends[0].endpoint must be an absolute http or https URL"},
		{"bad stream endpoint", []AnalyzeBackendConfig{{Name: "bad", Mode: "stream", StreamEndpoint: "ftp://example.com/x"}}, "analyze.backends[0].stream_endpoint must be an absolute ws, wss, http, or https URL"},
		{"blank pattern", []AnalyzeBackendConfig{{Name: "pat", StreamPattern: " "}}, "analyze.backends[0].stream_pattern"},
		{"bad mode", []AnalyzeBackendConfig{{Name: "mode", Mode: "batch"}}, "analyze.backends[0].mode must be jobs or stream"},
		{"jpeg without sampling", []AnalyzeBackendConfig{{Name: "img", Format: "jpeg"}}, "analyze.backends[0].format jpeg requires"},
		{"vad without pcm16k", []AnalyzeBackendConfig{{Name: "vad", VAD: analyzeBool(true)}}, "analyze.backends[0].vad requires"},
		{"bad header", []AnalyzeBackendConfig{{Name: "hdr", Headers: map[string]string{"X-A": "a\r\nb"}}}, "analyze.backends[0].headers[X-A] contains a newline"},
		{"blank header name", []AnalyzeBackendConfig{{Name: "hdr", Headers: map[string]string{"": "x"}}}, "analyze.backends[0].headers contains an invalid header name"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validEnabledAnalyze()
			cfg.Backends = tc.backends
			err := ValidateAnalyzeConfig(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ValidateAnalyzeConfig() error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestValidateAnalyzeConfigTriggers(t *testing.T) {
	valid := validEnabledAnalyze()
	valid.Triggers.Enabled = true
	valid.Backends = []AnalyzeBackendConfig{{Name: "vlm", Sampling: "fps:1", Format: "jpeg"}}
	if err := ValidateAnalyzeConfig(valid); err != nil {
		t.Fatalf("valid triggers rejected: %v", err)
	}

	disabled := validEnabledAnalyze()
	disabled.Triggers = AnalyzeTriggerConfig{Enabled: false, Events: []string{"bogus"}, Duration: -time.Second}
	if err := ValidateAnalyzeConfig(disabled); err != nil {
		t.Fatalf("disabled triggers should ignore staged values: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*AnalyzeConfig)
		want   string
	}{
		{"empty events", func(c *AnalyzeConfig) { c.Triggers.Events = nil }, "analyze.triggers.events"},
		{"unknown event", func(c *AnalyzeConfig) { c.Triggers.Events = []string{"subscribe"} }, "analyze.triggers.events supports alarm and moderation"},
		{"duplicate event", func(c *AnalyzeConfig) { c.Triggers.Events = []string{"alarm", "ALARM"} }, `analyze.triggers.events contains duplicate "alarm"`},
		{"unknown backend", func(c *AnalyzeConfig) { c.Triggers.Backend = "missing" }, "analyze.triggers.backend"},
		{"zero duration", func(c *AnalyzeConfig) { c.Triggers.Duration = 0 }, "analyze.triggers.duration"},
		{"long duration", func(c *AnalyzeConfig) { c.Triggers.Duration = 2 * time.Hour }, "analyze.triggers.duration"},
		{"negative cooldown", func(c *AnalyzeConfig) { c.Triggers.Cooldown = -time.Second }, "analyze.triggers.cooldown"},
		{"long cooldown", func(c *AnalyzeConfig) { c.Triggers.Cooldown = 2 * time.Hour }, "analyze.triggers.cooldown"},
		{"short interval", func(c *AnalyzeConfig) { c.Triggers.Interval = 50 * time.Millisecond }, "analyze.triggers.interval"},
		{"jpeg without sampling", func(c *AnalyzeConfig) { c.Triggers.Format = "jpeg" }, "analyze.triggers.format jpeg requires"},
		{"bad sampling", func(c *AnalyzeConfig) { c.Triggers.Sampling = "fps:0" }, "analyze.triggers.sampling"},
		{"bad glob", func(c *AnalyzeConfig) { c.Triggers.StreamPattern = "[" }, "analyze.triggers.stream_pattern"},
		{"named backend", func(c *AnalyzeConfig) { c.Triggers.Backend = "VLM" }, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validEnabledAnalyze()
			cfg.Triggers.Enabled = true
			cfg.Backends = []AnalyzeBackendConfig{{Name: "vlm", Sampling: "fps:1", Format: "jpeg"}}
			tc.mutate(&cfg)
			err := ValidateAnalyzeConfig(cfg)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("ValidateAnalyzeConfig() error = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ValidateAnalyzeConfig() error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestResolveAnalyzeBackends(t *testing.T) {
	cfg := Defaults().Analyze
	cfg.Endpoint = "http://top/analyze"
	cfg.StreamEndpoint = "ws://top/stream"
	cfg.Headers = map[string]string{"X-Top": "1"}
	cfg.Backends = []AnalyzeBackendConfig{
		{
			Name:     "vlm",
			Mode:     "stream",
			Endpoint: "ws://vlm/analyze",
			Sampling: "fps:1",
			Format:   "jpeg",
			Video:    analyzeBool(true),
			Audio:    analyzeBool(false),
			Interval: 5 * time.Second,
			Headers:  map[string]string{"X-VLM": "1"},
		},
		{
			Name:          "asr",
			AudioFormat:   "pcm16k",
			Video:         analyzeBool(false),
			Audio:         analyzeBool(true),
			StreamPattern: "live/*",
		},
	}
	resolved := ResolveAnalyzeBackends(cfg)
	if len(resolved) != 3 {
		t.Fatalf("resolved backends = %d, want 3", len(resolved))
	}
	if resolved[0].Name != DefaultAnalyzeBackend || resolved[0].Config.Endpoint != "http://top/analyze" || resolved[0].Config.StreamEndpoint != "ws://top/stream" {
		t.Fatalf("unexpected default backend: %+v", resolved[0])
	}
	if len(resolved[0].Config.Backends) != 0 {
		t.Fatalf("resolved config should not retain raw backends: %+v", resolved[0].Config.Backends)
	}
	vlm := resolved[1]
	if vlm.Name != "vlm" || vlm.Config.Mode != "stream" || vlm.Config.Endpoint != "ws://vlm/analyze" || vlm.Config.StreamEndpoint != "" {
		t.Fatalf("unexpected vlm transport: %+v", vlm)
	}
	if vlm.Config.Sampling != "fps:1" || vlm.Config.Format != "jpeg" || vlm.Config.AudioFormat != AnalyzeAudioFormatRaw {
		t.Fatalf("unexpected vlm policy: %+v", vlm.Config)
	}
	if vlm.Config.Interval != 5*time.Second || vlm.Config.Timeout != cfg.Timeout || vlm.Config.QueueSize != cfg.QueueSize {
		t.Fatalf("unexpected vlm bounds: %+v", vlm.Config)
	}
	if len(vlm.Config.Headers) != 1 || vlm.Config.Headers["X-VLM"] != "1" {
		t.Fatalf("unexpected vlm headers: %+v", vlm.Config.Headers)
	}
	if !vlm.Config.Video || vlm.Config.Audio || vlm.Config.StreamPattern != "*" {
		t.Fatalf("unexpected vlm tracks/pattern: %+v", vlm.Config)
	}
	asr := resolved[2]
	if asr.Name != "asr" || asr.Config.StreamPattern != "live/*" || asr.Config.AudioFormat != "pcm16k" || asr.Config.Video || !asr.Config.Audio {
		t.Fatalf("unexpected asr backend: %+v", asr)
	}
	if asr.Config.Endpoint != "http://top/analyze" || asr.Config.StreamEndpoint != "ws://top/stream" || asr.Config.Headers["X-Top"] != "1" {
		t.Fatalf("asr did not inherit top-level settings: %+v", asr.Config)
	}

	if got, ok := ResolveAnalyzeBackend(cfg, ""); !ok || got.Name != DefaultAnalyzeBackend {
		t.Fatalf("empty backend name = %+v, ok=%v", got, ok)
	}
	if got, ok := ResolveAnalyzeBackend(cfg, "VLM"); !ok || got.Name != "vlm" {
		t.Fatalf("case-insensitive lookup = %+v, ok=%v", got, ok)
	}
	if _, ok := ResolveAnalyzeBackend(cfg, "missing"); ok {
		t.Fatal("unknown backend resolved")
	}
}

func TestResolveAnalyzeTrigger(t *testing.T) {
	cfg := Defaults().Analyze
	if _, ok := ResolveAnalyzeTrigger(cfg); ok {
		t.Fatal("disabled triggers should not resolve")
	}
	cfg.Triggers.Enabled = true
	cfg.Backends = []AnalyzeBackendConfig{{Name: "vlm", Sampling: "fps:2", Format: "jpeg", Video: analyzeBool(true), Audio: analyzeBool(false)}}
	cfg.Triggers.Backend = "vlm"
	cfg.Triggers.Sampling = "keyframes"
	cfg.Triggers.Interval = 500 * time.Millisecond
	backend, ok := ResolveAnalyzeTrigger(cfg)
	if !ok || backend.Name != "vlm" {
		t.Fatalf("trigger backend = %+v, ok=%v", backend, ok)
	}
	if backend.Config.Sampling != "keyframes" || backend.Config.Format != "jpeg" || backend.Config.Interval != 500*time.Millisecond {
		t.Fatalf("trigger overrides were not applied: %+v", backend.Config)
	}
	cfg.Triggers.Backend = "missing"
	if _, ok := ResolveAnalyzeTrigger(cfg); ok {
		t.Fatal("unknown trigger backend resolved")
	}
}

func TestSampleConfigLoadsAnalyzeSamplingDefaults(t *testing.T) {
	cfg, err := Load("../configs/liveforge.yaml")
	if err != nil {
		t.Fatalf("load sample config: %v", err)
	}
	if cfg.Analyze.Sampling != AnalyzeSamplingAll || cfg.Analyze.Format != AnalyzeFormatRaw || cfg.Analyze.AudioFormat != AnalyzeAudioFormatRaw {
		t.Fatalf("sample analyze sampling defaults were not applied: %+v", cfg.Analyze)
	}
	if cfg.Analyze.FFmpegPath != DefaultAnalyzeFFmpegPath || cfg.Analyze.MaxSessionsPerStream != DefaultAnalyzeMaxSessionsPerStream {
		t.Fatalf("sample analyze path/session defaults were not applied: %+v", cfg.Analyze)
	}
	if cfg.Analyze.Triggers.Enabled || cfg.Analyze.Triggers.Duration != DefaultAnalyzeTriggerDuration {
		t.Fatalf("sample analyze trigger defaults were not applied: %+v", cfg.Analyze.Triggers)
	}
}

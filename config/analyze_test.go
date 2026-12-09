package config

import (
	"strings"
	"testing"
	"time"
)

func TestValidateAnalyzeConfigDisabledAllowsZeroValues(t *testing.T) {
	if err := ValidateAnalyzeConfig(AnalyzeConfig{}); err != nil {
		t.Fatalf("disabled analysis should accept zero values: %v", err)
	}
}

func TestValidateAnalyzeConfigAcceptsEnabledDefaults(t *testing.T) {
	cfg := Defaults().Analyze
	cfg.Enabled = true
	cfg.Endpoint = "http://127.0.0.1:9000/analyze"
	if err := ValidateAnalyzeConfig(cfg); err != nil {
		t.Fatalf("enabled defaults should be valid: %v", err)
	}
}

func TestValidateAnalyzeConfigAcceptsStreamMode(t *testing.T) {
	cfg := Defaults().Analyze
	cfg.Enabled = true
	cfg.Mode = "stream"
	cfg.Endpoint = ""
	cfg.StreamEndpoint = "ws://127.0.0.1:9000/analyze"
	if err := ValidateAnalyzeConfig(cfg); err != nil {
		t.Fatalf("stream mode should accept a ws endpoint: %v", err)
	}
	cfg.StreamEndpoint = ""
	cfg.Endpoint = "https://example.com/analyze"
	if err := ValidateAnalyzeConfig(cfg); err != nil {
		t.Fatalf("stream mode should fall back to an http endpoint: %v", err)
	}
}

func TestValidateAnalyzeConfigRejectsInvalidValues(t *testing.T) {
	valid := AnalyzeConfig{
		Enabled:       true,
		Endpoint:      "https://example.com/analyze",
		StreamPattern: "*",
		Interval:      time.Second,
		Timeout:       time.Second,
		QueueSize:     1,
		Workers:       1,
		MaxJobBytes:   1024,
		MaxFrames:     1,
		Video:         true,
		Audio:         true,
	}
	cases := []struct {
		name   string
		mutate func(*AnalyzeConfig)
		want   string
	}{
		{"missing endpoint", func(c *AnalyzeConfig) { c.Endpoint = "" }, "analyze.endpoint"},
		{"bad scheme", func(c *AnalyzeConfig) { c.Endpoint = "ftp://example.com/x" }, "http or https"},
		{"missing host", func(c *AnalyzeConfig) { c.Endpoint = "http:///x" }, "http or https"},
		{"bad mode", func(c *AnalyzeConfig) { c.Mode = "batch" }, "analyze.mode"},
		{"stream missing endpoint", func(c *AnalyzeConfig) { c.Mode = "stream"; c.Endpoint = ""; c.StreamEndpoint = "" }, "analyze.stream_endpoint"},
		{"stream bad scheme", func(c *AnalyzeConfig) { c.Mode = "stream"; c.StreamEndpoint = "ftp://example.com/x" }, "ws, wss"},
		{"blank pattern", func(c *AnalyzeConfig) { c.StreamPattern = "  " }, "analyze.stream_pattern"},
		{"zero interval", func(c *AnalyzeConfig) { c.Interval = 0 }, "analyze.interval"},
		{"zero timeout", func(c *AnalyzeConfig) { c.Timeout = 0 }, "analyze.timeout"},
		{"zero queue", func(c *AnalyzeConfig) { c.QueueSize = 0 }, "analyze.queue_size"},
		{"zero workers", func(c *AnalyzeConfig) { c.Workers = 0 }, "analyze.workers"},
		{"small job bound", func(c *AnalyzeConfig) { c.MaxJobBytes = 1 }, "analyze.max_job_bytes"},
		{"large job bound", func(c *AnalyzeConfig) { c.MaxJobBytes = 64<<20 + 1 }, "analyze.max_job_bytes"},
		{"zero frames", func(c *AnalyzeConfig) { c.MaxFrames = 0 }, "analyze.max_frames"},
		{"no tracks", func(c *AnalyzeConfig) { c.Video = false; c.Audio = false }, "analyze.video or analyze.audio"},
		{"bad header name", func(c *AnalyzeConfig) { c.Headers = map[string]string{"": "x"} }, "invalid header name"},
		{"header newline", func(c *AnalyzeConfig) { c.Headers = map[string]string{"X-Token": "a\r\nb"} }, "newline"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid
			tc.mutate(&cfg)
			err := ValidateAnalyzeConfig(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ValidateAnalyzeConfig() error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestAnalyzeConfigDefaults(t *testing.T) {
	cfg := Defaults().Analyze
	if cfg.StreamPattern != "*" || cfg.Interval != 2*time.Second || cfg.Timeout != 10*time.Second {
		t.Fatalf("unexpected analyze defaults: %+v", cfg)
	}
	if cfg.QueueSize != 8 || cfg.Workers != 2 || cfg.MaxJobBytes != 4<<20 || cfg.MaxFrames != 600 {
		t.Fatalf("unexpected analyze bounds: %+v", cfg)
	}
	if cfg.Mode != "jobs" {
		t.Fatalf("analyze.mode default = %q, want jobs", cfg.Mode)
	}
	if !cfg.Video || !cfg.Audio || cfg.Enabled {
		t.Fatalf("unexpected analyze track defaults: %+v", cfg)
	}
}

func TestSampleConfigLoadsWithDisabledAnalyze(t *testing.T) {
	cfg, err := Load("../configs/liveforge.yaml")
	if err != nil {
		t.Fatalf("load sample config: %v", err)
	}
	if cfg.Analyze.Enabled {
		t.Fatal("sample analysis should be disabled")
	}
	if cfg.Analyze.Interval != 2*time.Second || cfg.Analyze.MaxJobBytes != 4<<20 {
		t.Fatalf("sample analysis defaults were not applied: %+v", cfg.Analyze)
	}
}

package config

import (
	"strings"
	"testing"
	"time"
)

func enabledHighlightConfig() HighlightConfig {
	return HighlightConfig{
		Enabled:       true,
		StreamPattern: "*",
		Events:        []string{"analysis", "moderation", "alarm"},
		PreRoll:       5 * time.Second,
		PostRoll:      5 * time.Second,
		Duration:      10 * time.Second,
		MaxClip:       60 * time.Second,
		Rewind:        true,
		Cooldown:      30 * time.Second,
		Workers:       2,
		QueueSize:     16,
		Timeout:       2 * time.Minute,
		MaxHighlights: 256,
		Retention:     24 * time.Hour,
	}
}

func TestValidateHighlightConfigDisabledAllowsZeroValues(t *testing.T) {
	if err := ValidateHighlightConfig(HighlightConfig{}); err != nil {
		t.Fatalf("disabled highlight config should be valid: %v", err)
	}
}

func TestValidateHighlightConfigAcceptsDefaults(t *testing.T) {
	cfg := Defaults().Highlight
	if cfg.Enabled {
		t.Fatal("defaults should keep highlight disabled")
	}
	cfg.Enabled = true
	if err := ValidateHighlightConfig(cfg); err != nil {
		t.Fatalf("default highlight config rejected: %v", err)
	}
}

func TestValidateHighlightConfigRejectsInvalidValues(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*HighlightConfig)
		want   string
	}{
		{"blank pattern", func(c *HighlightConfig) { c.StreamPattern = "  " }, "highlight.stream_pattern"},
		{"too many events", func(c *HighlightConfig) { c.Events = make([]string, 9) }, "highlight.events must not exceed"},
		{"unknown event", func(c *HighlightConfig) { c.Events = []string{"analysis", "bogus"} }, "highlight.events[1]"},
		{"too many analysis types", func(c *HighlightConfig) { c.AnalysisTypes = make([]string, 33) }, "highlight.analysis_types must not exceed"},
		{"blank analysis type", func(c *HighlightConfig) { c.AnalysisTypes = []string{"object", " "} }, "highlight.analysis_types[1]"},
		{"long analysis type", func(c *HighlightConfig) { c.AnalysisTypes = []string{strings.Repeat("a", 65)} }, "highlight.analysis_types[0]"},
		{"too many labels", func(c *HighlightConfig) { c.Labels = make([]string, 65) }, "highlight.labels must not exceed"},
		{"blank label", func(c *HighlightConfig) { c.Labels = []string{""} }, "highlight.labels[0]"},
		{"long label", func(c *HighlightConfig) { c.Labels = []string{strings.Repeat("a", 129)} }, "highlight.labels[0]"},
		{"negative confidence", func(c *HighlightConfig) { c.MinConfidence = -0.1 }, "highlight.min_confidence"},
		{"confidence above one", func(c *HighlightConfig) { c.MinConfidence = 1.1 }, "highlight.min_confidence"},
		{"negative pre roll", func(c *HighlightConfig) { c.PreRoll = -time.Second }, "highlight.pre_roll"},
		{"long pre roll", func(c *HighlightConfig) { c.PreRoll = 2 * time.Minute }, "highlight.pre_roll"},
		{"long post roll", func(c *HighlightConfig) { c.PostRoll = 2 * time.Minute }, "highlight.post_roll"},
		{"short max clip", func(c *HighlightConfig) { c.MaxClip = time.Millisecond }, "highlight.max_clip"},
		{"long max clip", func(c *HighlightConfig) { c.MaxClip = 11 * time.Minute }, "highlight.max_clip"},
		{"zero duration", func(c *HighlightConfig) { c.Duration = 0 }, "highlight.duration"},
		{"duration over max clip", func(c *HighlightConfig) { c.Duration = 2 * time.Minute }, "highlight.duration"},
		{"negative cooldown", func(c *HighlightConfig) { c.Cooldown = -time.Second }, "highlight.cooldown"},
		{"long cooldown", func(c *HighlightConfig) { c.Cooldown = 2 * time.Hour }, "highlight.cooldown"},
		{"zero workers", func(c *HighlightConfig) { c.Workers = 0 }, "highlight.workers"},
		{"too many workers", func(c *HighlightConfig) { c.Workers = 17 }, "highlight.workers"},
		{"zero queue", func(c *HighlightConfig) { c.QueueSize = 0 }, "highlight.queue_size"},
		{"too large queue", func(c *HighlightConfig) { c.QueueSize = 1025 }, "highlight.queue_size"},
		{"short timeout", func(c *HighlightConfig) { c.Timeout = 0 }, "highlight.timeout"},
		{"long timeout", func(c *HighlightConfig) { c.Timeout = 11 * time.Minute }, "highlight.timeout"},
		{"timeout not above duration", func(c *HighlightConfig) { c.Timeout = c.Duration }, "highlight.timeout must exceed highlight.duration"},
		{"zero max highlights", func(c *HighlightConfig) { c.MaxHighlights = 0 }, "highlight.max_highlights"},
		{"too many highlights", func(c *HighlightConfig) { c.MaxHighlights = 10001 }, "highlight.max_highlights"},
		{"short retention", func(c *HighlightConfig) { c.Retention = 0 }, "highlight.retention"},
		{"long retention", func(c *HighlightConfig) { c.Retention = 721 * time.Hour }, "highlight.retention"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := enabledHighlightConfig()
			tt.mutate(&cfg)
			err := ValidateHighlightConfig(cfg)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want contains %q", err, tt.want)
			}
		})
	}
}

func TestValidateHighlightRequiresCapture(t *testing.T) {
	cfg := Defaults()
	cfg.Highlight.Enabled = true
	if cfg.Capture.Enabled {
		t.Fatal("defaults should keep capture disabled")
	}
	err := Validate(cfg)
	if err == nil || !strings.Contains(err.Error(), "highlight requires capture to be enabled") {
		t.Fatalf("error = %v", err)
	}
	cfg.Capture.Enabled = true
	cfg.Capture.OutputDir = t.TempDir()
	if err := Validate(cfg); err != nil {
		t.Fatalf("valid highlight config rejected: %v", err)
	}
}

func TestValidateHighlightMaxClipWithinCaptureLimit(t *testing.T) {
	cfg := Defaults()
	cfg.Highlight.Enabled = true
	cfg.Capture.Enabled = true
	cfg.Capture.OutputDir = t.TempDir()
	cfg.Capture.MaxClipDuration = 30 * time.Second
	cfg.Capture.DefaultClipDuration = 10 * time.Second
	cfg.Highlight.MaxClip = 45 * time.Second
	err := Validate(cfg)
	if err == nil || !strings.Contains(err.Error(), "highlight.max_clip must not exceed capture.max_clip_duration") {
		t.Fatalf("error = %v", err)
	}
	cfg.Highlight.MaxClip = 30 * time.Second
	if err := Validate(cfg); err != nil {
		t.Fatalf("max_clip equal to capture limit rejected: %v", err)
	}
}

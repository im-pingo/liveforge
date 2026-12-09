package config

import (
	"path/filepath"
	"testing"
	"time"
)

func enabledCaptureConfig(dir string) CaptureConfig {
	return CaptureConfig{
		Enabled:             true,
		StreamPattern:       "*",
		FFmpegPath:          "ffmpeg",
		OutputDir:           filepath.Join(dir, "captures"),
		SnapshotTimeout:     10 * time.Second,
		ClipTimeout:         2 * time.Minute,
		DefaultClipDuration: 10 * time.Second,
		MaxClipDuration:     time.Minute,
		MaxConcurrent:       2,
		QueueSize:           4,
		MaxArtifacts:        256,
		Retention:           24 * time.Hour,
		MaxArtifactBytes:    256 << 20,
	}
}

func TestValidateCaptureConfigDisabledAllowsZeroValues(t *testing.T) {
	if err := ValidateCaptureConfig(CaptureConfig{}); err != nil {
		t.Fatalf("disabled capture config should be valid: %v", err)
	}
}

func TestValidateCaptureConfigAcceptsEnabledDefaults(t *testing.T) {
	cfg := enabledCaptureConfig(t.TempDir())
	if err := ValidateCaptureConfig(cfg); err != nil {
		t.Fatalf("valid capture config rejected: %v", err)
	}
}

func TestValidateCaptureConfigRejectsInvalidValues(t *testing.T) {
	dir := t.TempDir()
	tests := []struct {
		name   string
		mutate func(*CaptureConfig)
		want   string
	}{
		{"blank pattern", func(c *CaptureConfig) { c.StreamPattern = "  " }, "capture.stream_pattern"},
		{"blank ffmpeg", func(c *CaptureConfig) { c.FFmpegPath = "" }, "capture.ffmpeg_path"},
		{"blank output", func(c *CaptureConfig) { c.OutputDir = "" }, "capture.output_dir"},
		{"current output", func(c *CaptureConfig) { c.OutputDir = "." }, "capture.output_dir"},
		{"zero snapshot timeout", func(c *CaptureConfig) { c.SnapshotTimeout = 0 }, "capture.snapshot_timeout"},
		{"zero clip timeout", func(c *CaptureConfig) { c.ClipTimeout = 0 }, "capture.clip_timeout"},
		{"default over max", func(c *CaptureConfig) { c.DefaultClipDuration = 2 * time.Minute }, "capture.default_clip_duration"},
		{"max clip too large", func(c *CaptureConfig) { c.MaxClipDuration = 11 * time.Minute }, "capture.max_clip_duration"},
		{"zero concurrency", func(c *CaptureConfig) { c.MaxConcurrent = 0 }, "capture.max_concurrent"},
		{"negative queue", func(c *CaptureConfig) { c.QueueSize = -1 }, "capture.queue_size"},
		{"zero artifacts", func(c *CaptureConfig) { c.MaxArtifacts = 0 }, "capture.max_artifacts"},
		{"zero retention", func(c *CaptureConfig) { c.Retention = 0 }, "capture.retention"},
		{"small artifact bound", func(c *CaptureConfig) { c.MaxArtifactBytes = 10 }, "capture.max_artifact_bytes"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := enabledCaptureConfig(dir)
			tc.mutate(&cfg)
			err := ValidateCaptureConfig(cfg)
			if err == nil {
				t.Fatalf("expected an error containing %q", tc.want)
			}
			if got := err.Error(); !contains(got, tc.want) {
				t.Fatalf("error = %q, want containing %q", got, tc.want)
			}
		})
	}
}

func contains(value, fragment string) bool {
	for i := 0; i+len(fragment) <= len(value); i++ {
		if value[i:i+len(fragment)] == fragment {
			return true
		}
	}
	return false
}

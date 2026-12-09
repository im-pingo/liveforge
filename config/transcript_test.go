package config

import (
	"strings"
	"testing"
	"time"
)

func TestValidateTranscriptConfig(t *testing.T) {
	valid := TranscriptConfig{
		Enabled:               true,
		StreamPattern:         "*",
		FromAnalysis:          true,
		MaxSegments:           100,
		MaxBytes:              1 << 20,
		MaxTextBytes:          4096,
		MaxSegmentsPerRequest: 32,
		Retention:             time.Hour,
		MaxStreams:            16,
	}
	if err := ValidateTranscriptConfig(valid); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	if err := ValidateTranscriptConfig(TranscriptConfig{}); err != nil {
		t.Fatalf("disabled config rejected a staged value: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*TranscriptConfig)
		want   string
	}{
		{"blank pattern", func(c *TranscriptConfig) { c.StreamPattern = " " }, "stream_pattern"},
		{"segments low", func(c *TranscriptConfig) { c.MaxSegments = 0 }, "max_segments"},
		{"segments high", func(c *TranscriptConfig) { c.MaxSegments = 100001 }, "max_segments"},
		{"bytes low", func(c *TranscriptConfig) { c.MaxBytes = 1023 }, "max_bytes"},
		{"text low", func(c *TranscriptConfig) { c.MaxTextBytes = 32 }, "max_text_bytes"},
		{"text high", func(c *TranscriptConfig) { c.MaxTextBytes = 65537 }, "max_text_bytes"},
		{"text exceeds bytes", func(c *TranscriptConfig) { c.MaxTextBytes = 2048; c.MaxBytes = 1024 }, "max_text_bytes"},
		{"batch low", func(c *TranscriptConfig) { c.MaxSegmentsPerRequest = 0 }, "max_segments_per_request"},
		{"retention low", func(c *TranscriptConfig) { c.Retention = time.Second }, "retention"},
		{"retention high", func(c *TranscriptConfig) { c.Retention = 25 * time.Hour }, "retention"},
		{"streams low", func(c *TranscriptConfig) { c.MaxStreams = 0 }, "max_streams"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid
			tc.mutate(&cfg)
			err := ValidateTranscriptConfig(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestTranscriptDefaults(t *testing.T) {
	cfg := Defaults()
	if !cfg.Transcript.FromAnalysis {
		t.Fatal("from_analysis should default to true")
	}
	if cfg.Transcript.StreamPattern != "*" || cfg.Transcript.MaxSegments <= 0 ||
		cfg.Transcript.MaxBytes <= 0 || cfg.Transcript.MaxTextBytes <= 0 ||
		cfg.Transcript.MaxSegmentsPerRequest <= 0 || cfg.Transcript.Retention <= 0 ||
		cfg.Transcript.MaxStreams <= 0 {
		t.Fatalf("transcript defaults = %+v", cfg.Transcript)
	}
	if err := ValidateTranscriptConfig(cfg.Transcript); err != nil {
		t.Fatalf("enabled defaults rejected: %v", err)
	}
}

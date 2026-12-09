package config

import (
	"strings"
	"testing"
	"time"
)

func TestValidateAlarmEnrichConfig(t *testing.T) {
	valid := AlarmEnrichConfig{
		Enabled:         true,
		StreamPattern:   "*",
		Snapshot:        true,
		ClipDuration:    10 * time.Second,
		Timeout:         30 * time.Second,
		Workers:         2,
		QueueSize:       8,
		MaxRecentEvents: 5,
	}
	if err := ValidateAlarmEnrichConfig(valid); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	if err := ValidateAlarmEnrichConfig(AlarmEnrichConfig{}); err != nil {
		t.Fatalf("disabled config rejected: %v", err)
	}
	clipOnly := valid
	clipOnly.Snapshot = false
	clipOnly.Clip = true
	if err := ValidateAlarmEnrichConfig(clipOnly); err != nil {
		t.Fatalf("clip-only config rejected: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*AlarmEnrichConfig)
		want   string
	}{
		{"blank pattern", func(c *AlarmEnrichConfig) { c.StreamPattern = " " }, "stream_pattern"},
		{"no action", func(c *AlarmEnrichConfig) { c.Snapshot = false }, "snapshot"},
		{"short clip", func(c *AlarmEnrichConfig) { c.ClipDuration = 0 }, "clip_duration"},
		{"long clip", func(c *AlarmEnrichConfig) { c.ClipDuration = 2 * time.Minute }, "clip_duration"},
		{"short timeout", func(c *AlarmEnrichConfig) { c.Timeout = 0 }, "timeout"},
		{"workers low", func(c *AlarmEnrichConfig) { c.Workers = 0 }, "workers"},
		{"workers high", func(c *AlarmEnrichConfig) { c.Workers = 9 }, "workers"},
		{"queue low", func(c *AlarmEnrichConfig) { c.QueueSize = 0 }, "queue_size"},
		{"recent high", func(c *AlarmEnrichConfig) { c.MaxRecentEvents = 33 }, "max_recent_events"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid
			tc.mutate(&cfg)
			err := ValidateAlarmEnrichConfig(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestAlarmEnrichDefaults(t *testing.T) {
	cfg := Defaults().AlarmEnrich
	if !cfg.Snapshot || cfg.Clip {
		t.Fatalf("action defaults = snapshot %v clip %v", cfg.Snapshot, cfg.Clip)
	}
	if cfg.StreamPattern != "*" || cfg.Workers <= 0 || cfg.QueueSize <= 0 ||
		cfg.ClipDuration <= 0 || cfg.Timeout <= 0 || cfg.MaxRecentEvents < 0 {
		t.Fatalf("defaults = %+v", cfg)
	}
}

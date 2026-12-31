package config

import (
	"strings"
	"testing"
	"time"
)

func enabledAIGCConfig() AIGCConfig {
	cfg := Defaults().AIGC
	cfg.Enabled = true
	return cfg
}

func TestValidateAIGCConfigDisabledAllowsZeroValues(t *testing.T) {
	if err := ValidateAIGCConfig(AIGCConfig{}); err != nil {
		t.Fatalf("disabled aigc config should be valid: %v", err)
	}
}

func TestValidateAIGCConfigAcceptsDefaultsAndFormats(t *testing.T) {
	if Defaults().AIGC.Enabled {
		t.Fatal("defaults should keep aigc disabled")
	}
	if got := Defaults().AIGC.Format; got != AIGCFormatLiveForge {
		t.Fatalf("default aigc.format = %q, want %q", got, AIGCFormatLiveForge)
	}
	if err := ValidateAIGCConfig(enabledAIGCConfig()); err != nil {
		t.Fatalf("default aigc config rejected: %v", err)
	}
	for _, format := range []string{"", "liveforge", "gb45438", "GB45438", " gb45438 "} {
		cfg := enabledAIGCConfig()
		cfg.Format = format
		if err := ValidateAIGCConfig(cfg); err != nil {
			t.Fatalf("format %q rejected: %v", format, err)
		}
	}
	cfg := enabledAIGCConfig()
	cfg.Format = "gb45438"
	cfg.ImplicitSEI = false
	cfg.SEIInterval = 0
	if err := ValidateAIGCConfig(cfg); err != nil {
		t.Fatalf("gb45438 without implicit SEI rejected: %v", err)
	}
}

func TestValidateAIGCConfigRejectsInvalidValues(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*AIGCConfig)
		want   string
	}{
		{"blank pattern", func(c *AIGCConfig) { c.StreamPattern = " " }, "aigc.stream_pattern must not be blank"},
		{"short interval", func(c *AIGCConfig) { c.SEIInterval = 50 * time.Millisecond }, "aigc.sei_interval must be between 100ms and 1m"},
		{"long interval", func(c *AIGCConfig) { c.SEIInterval = 2 * time.Minute }, "aigc.sei_interval must be between 100ms and 1m"},
		{"unknown format", func(c *AIGCConfig) { c.Format = "c2pa" }, "aigc.format must be liveforge or gb45438"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := enabledAIGCConfig()
			tc.mutate(&cfg)
			err := ValidateAIGCConfig(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

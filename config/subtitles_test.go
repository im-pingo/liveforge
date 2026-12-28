package config

import (
	"strings"
	"testing"
)

func subtitlesTestConfig() HLSSubtitleConfig {
	cfg := burnInTestConfig()
	cfg.MaxLanguages = 8
	return cfg
}

func TestValidateHLSSubtitlesLanguagesAndBridge(t *testing.T) {
	if err := ValidateHLSSubtitlesConfig(subtitlesTestConfig()); err != nil {
		t.Fatalf("valid multi-language config rejected: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*HLSSubtitleConfig)
		want   string
	}{
		{"zero languages", func(c *HLSSubtitleConfig) { c.MaxLanguages = 0 }, "max_languages"},
		{"too many languages", func(c *HLSSubtitleConfig) { c.MaxLanguages = 65 }, "max_languages"},
		{"bridge requires subtitles", func(c *HLSSubtitleConfig) { c.Enabled = false; c.Bridge.Enabled = true }, "bridge.enabled requires"},
		{"invalid bridge pattern", func(c *HLSSubtitleConfig) { c.Bridge.Enabled = true; c.Bridge.StreamPattern = "[" }, "stream_pattern"},
		{"bridge pattern too long", func(c *HLSSubtitleConfig) { c.Bridge.StreamPattern = strings.Repeat("a", 257) }, "stream_pattern"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := subtitlesTestConfig()
			tc.mutate(&cfg)
			err := ValidateHLSSubtitlesConfig(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("validation error = %v, want %q", err, tc.want)
			}
		})
	}

	bridged := subtitlesTestConfig()
	bridged.Bridge = HLSSubtitleBridgeConfig{Enabled: true, StreamPattern: "live/*"}
	if err := ValidateHLSSubtitlesConfig(bridged); err != nil {
		t.Fatalf("valid subtitle bridge rejected: %v", err)
	}
	if err := ValidateHLSSubtitlesConfig(HLSSubtitleConfig{}); err != nil {
		t.Fatalf("disabled subtitles with zero values rejected: %v", err)
	}
}

func TestValidateHLSMetadataBridge(t *testing.T) {
	valid := HLSMetadataConfig{
		Enabled:             true,
		MaxEvents:           256,
		MaxEventBytes:       4096,
		MaxEventsPerRequest: 32,
		Bridge: HLSMetadataBridgeConfig{
			Enabled:       true,
			StreamPattern: "live/*",
			EventTypes:    []string{"scene", "highlight"},
		},
	}
	if err := ValidateHLSMetadataConfig(valid); err != nil {
		t.Fatalf("valid metadata bridge rejected: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*HLSMetadataConfig)
		want   string
	}{
		{"bridge requires metadata", func(c *HLSMetadataConfig) { c.Enabled = false; c.Bridge.Enabled = true }, "bridge.enabled requires"},
		{"invalid pattern", func(c *HLSMetadataConfig) { c.Bridge.StreamPattern = "live/[" }, "stream_pattern"},
		{"too many event types", func(c *HLSMetadataConfig) {
			c.Bridge.EventTypes = make([]string, 65)
			for i := range c.Bridge.EventTypes {
				c.Bridge.EventTypes[i] = "scene"
			}
		}, "event_types"},
		{"blank event type", func(c *HLSMetadataConfig) { c.Bridge.EventTypes = []string{"scene", "  "} }, "event_types"},
		{"long event type", func(c *HLSMetadataConfig) { c.Bridge.EventTypes = []string{strings.Repeat("x", 65)} }, "event_types"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid
			cfg.Bridge.EventTypes = append([]string(nil), valid.Bridge.EventTypes...)
			tc.mutate(&cfg)
			err := ValidateHLSMetadataConfig(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("validation error = %v, want %q", err, tc.want)
			}
		})
	}

	if err := ValidateHLSMetadataConfig(HLSMetadataConfig{}); err != nil {
		t.Fatalf("disabled metadata with zero values rejected: %v", err)
	}
}

func TestValidateHLSDubsConfig(t *testing.T) {
	valid := HLSDubConfig{Enabled: true, Suffix: "@dub-", MaxRenditions: 8}
	if err := ValidateHLSDubsConfig(valid); err != nil {
		t.Fatalf("valid dubs config rejected: %v", err)
	}
	if err := ValidateHLSDubsConfig(HLSDubConfig{}); err != nil {
		t.Fatalf("disabled dubs with zero values rejected: %v", err)
	}
	tests := []struct {
		name   string
		mutate func(*HLSDubConfig)
		want   string
	}{
		{"empty suffix", func(c *HLSDubConfig) { c.Suffix = "" }, "suffix"},
		{"long suffix", func(c *HLSDubConfig) { c.Suffix = strings.Repeat("x", 33) }, "suffix"},
		{"slash suffix", func(c *HLSDubConfig) { c.Suffix = "@dub/" }, "suffix"},
		{"space suffix", func(c *HLSDubConfig) { c.Suffix = "@dub " }, "suffix"},
		{"control suffix", func(c *HLSDubConfig) { c.Suffix = "@dub\x00" }, "suffix"},
		{"zero renditions", func(c *HLSDubConfig) { c.MaxRenditions = 0 }, "max_renditions"},
		{"too many renditions", func(c *HLSDubConfig) { c.MaxRenditions = 33 }, "max_renditions"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid
			tc.mutate(&cfg)
			err := ValidateHLSDubsConfig(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("validation error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestDefaultSubtitleLanguageAndDubConfig(t *testing.T) {
	cfg := Defaults()
	if cfg.HTTP.Subtitles.MaxLanguages != 8 {
		t.Fatalf("default max_languages = %d, want 8", cfg.HTTP.Subtitles.MaxLanguages)
	}
	if cfg.HTTP.Subtitles.Bridge.Enabled || cfg.HTTP.Metadata.Bridge.Enabled {
		t.Fatal("bridges must be disabled by default")
	}
	if cfg.HTTP.Dubs.Enabled {
		t.Fatal("dubs must be disabled by default")
	}
	if cfg.HTTP.Dubs.Suffix != "@dub-" || cfg.HTTP.Dubs.MaxRenditions != 8 {
		t.Fatalf("default dubs = %+v", cfg.HTTP.Dubs)
	}
	if err := Validate(cfg); err != nil {
		t.Fatalf("defaults must validate: %v", err)
	}
}

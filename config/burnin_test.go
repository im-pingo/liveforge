package config

import (
	"strings"
	"testing"
	"time"
)

func burnInTestConfig() HLSSubtitleConfig {
	return HLSSubtitleConfig{
		Enabled:           true,
		MaxCues:           8,
		MaxTextBytes:      32,
		MaxCuesPerRequest: 4,
		MaxLanguages:      8,
		BurnIn: HLSBurnInConfig{
			Enabled:         true,
			Workers:         2,
			Preset:          "veryfast",
			CRF:             23,
			AudioBitrate:    "128k",
			ForceStyle:      "FontSize=20",
			Timeout:         30 * time.Second,
			CacheSegments:   4,
			CacheBytes:      8 << 20,
			MaxSegmentBytes: 8 << 20,
		},
	}
}

func TestValidateHLSSubtitlesBurnIn(t *testing.T) {
	if err := ValidateHLSSubtitlesConfig(burnInTestConfig()); err != nil {
		t.Fatalf("valid burn-in config rejected: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*HLSSubtitleConfig)
		want   string
	}{
		{"workers", func(c *HLSSubtitleConfig) { c.BurnIn.Workers = 0 }, "burn_in.workers"},
		{"preset", func(c *HLSSubtitleConfig) { c.BurnIn.Preset = "turbo" }, "burn_in.preset"},
		{"crf", func(c *HLSSubtitleConfig) { c.BurnIn.CRF = 52 }, "burn_in.crf"},
		{"bitrate", func(c *HLSSubtitleConfig) { c.BurnIn.AudioBitrate = "12" }, "burn_in.audio_bitrate"},
		{"bitrate unit", func(c *HLSSubtitleConfig) { c.BurnIn.AudioBitrate = "fast" }, "burn_in.audio_bitrate"},
		{"force style newline", func(c *HLSSubtitleConfig) { c.BurnIn.ForceStyle = "a\nb" }, "burn_in.force_style"},
		{"timeout", func(c *HLSSubtitleConfig) { c.BurnIn.Timeout = 100 * time.Millisecond }, "burn_in.timeout"},
		{"cache segments", func(c *HLSSubtitleConfig) { c.BurnIn.CacheSegments = 0 }, "burn_in.cache_segments"},
		{"cache bytes", func(c *HLSSubtitleConfig) { c.BurnIn.CacheBytes = 1 << 10 }, "burn_in.cache_bytes"},
		{"max segment bytes", func(c *HLSSubtitleConfig) { c.BurnIn.MaxSegmentBytes = 1 << 10 }, "burn_in.max_segment_bytes"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := burnInTestConfig()
			tc.mutate(&cfg)
			err := ValidateHLSSubtitlesConfig(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("validation error = %v, want %q", err, tc.want)
			}
		})
	}

	disabled := HLSSubtitleConfig{}
	if err := ValidateHLSSubtitlesConfig(disabled); err != nil {
		t.Fatalf("disabled burn-in with zero values rejected: %v", err)
	}
}

func TestDefaultBurnInConfig(t *testing.T) {
	cfg := Defaults()
	burn := cfg.HTTP.Subtitles.BurnIn
	if burn.FFmpegPath != "ffmpeg" || burn.Workers != 2 || burn.Preset != "veryfast" ||
		burn.CRF != 23 || burn.AudioBitrate != "128k" || burn.Timeout != 30*time.Second ||
		burn.CacheSegments != 16 || burn.CacheBytes != 64<<20 || burn.MaxSegmentBytes != 64<<20 {
		t.Fatalf("default burn-in config = %+v", burn)
	}
	if burn.Enabled {
		t.Fatal("burn-in is enabled by default")
	}
}

func TestLoadSampleBurnInDefaults(t *testing.T) {
	cfg, err := Load("../configs/liveforge.yaml")
	if err != nil {
		t.Fatal(err)
	}
	burn := cfg.HTTP.Subtitles.BurnIn
	if burn.Enabled {
		t.Fatal("sample config enables burn-in")
	}
	if burn.Workers != 2 || burn.Preset != "veryfast" || burn.CRF != 23 {
		t.Fatalf("sample burn-in defaults = %+v", burn)
	}
}

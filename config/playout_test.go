package config

import (
	"strings"
	"testing"
	"time"
)

func playoutBool(v bool) *bool { return &v }

func enabledPlayoutConfig() PlayoutConfig {
	return PlayoutConfig{
		Enabled: true,
		Channels: []PlayoutChannelConfig{{
			Name: "news",
			Items: []PlayoutItemConfig{
				{Title: "Headlines", File: "news/headlines.mp4", Duration: time.Minute},
				{Title: "Weather", Recording: "live/2026-12-30.mp4", Duration: 30 * time.Second},
				{Title: "Studio", DVR: "live/studio", Duration: 2 * time.Minute},
			},
		}},
	}
}

func TestValidatePlayoutConfigDisabledAllowsZeroValues(t *testing.T) {
	if err := ValidatePlayoutConfig(PlayoutConfig{}); err != nil {
		t.Fatalf("disabled playout config should be valid: %v", err)
	}
	if Defaults().Playout.Enabled {
		t.Fatal("defaults should keep playout disabled")
	}
}

func TestValidatePlayoutConfigAcceptsValidChannels(t *testing.T) {
	cfg := enabledPlayoutConfig()
	cfg.MediaDir = "./media"
	cfg.PublishBaseURL = "rtmps://127.0.0.1:1936"
	cfg.RestartDelay = 3 * time.Second
	cfg.EPGWindow = 48 * time.Hour
	cfg.Channels[0].Anchor = "2026-12-30T00:00:00Z"
	cfg.Channels = append(cfg.Channels, PlayoutChannelConfig{
		Name:      "loop-2",
		StreamKey: "live/loop2",
		Loop:      playoutBool(false),
		Enabled:   playoutBool(false),
		Items: []PlayoutItemConfig{{
			File: "promo.mp4", Duration: time.Second,
		}},
	})
	if err := ValidatePlayoutConfig(cfg); err != nil {
		t.Fatalf("valid playout config rejected: %v", err)
	}
}

func TestPlayoutChannelDefaults(t *testing.T) {
	ch := PlayoutChannelConfig{Name: "news"}
	if !ch.ChannelEnabled() {
		t.Fatal("channel enabled should default to true")
	}
	if !ch.ChannelLoop() {
		t.Fatal("channel loop should default to true")
	}
	if got := ch.ResolvedStreamKey(); got != "playout/news" {
		t.Fatalf("ResolvedStreamKey() = %q, want playout/news", got)
	}
	disabled := PlayoutChannelConfig{Name: "news", Enabled: playoutBool(false)}
	if disabled.ChannelEnabled() {
		t.Fatal("explicit enabled=false should disable the channel")
	}
	once := PlayoutChannelConfig{Name: "news", Loop: playoutBool(false)}
	if once.ChannelLoop() {
		t.Fatal("explicit loop=false should disable looping")
	}
	explicit := PlayoutChannelConfig{Name: "news", StreamKey: "live/ticker"}
	if got := explicit.ResolvedStreamKey(); got != "live/ticker" {
		t.Fatalf("ResolvedStreamKey() = %q, want live/ticker", got)
	}
}

func TestValidatePlayoutConfigRejectsInvalidValues(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*PlayoutConfig)
		want   string
	}{
		{"empty channels", func(c *PlayoutConfig) { c.Channels = nil }, "playout.channels must not be empty"},
		{"too many channels", func(c *PlayoutConfig) {
			channels := make([]PlayoutChannelConfig, PlayoutMaxChannels+1)
			for i := range channels {
				channels[i] = PlayoutChannelConfig{
					Name:  "ch" + strings.Repeat("x", i%3) + string(rune('a'+i%26)) + string(rune('a'+i/26)),
					Items: []PlayoutItemConfig{{File: "a.mp4", Duration: time.Second}},
				}
			}
			c.Channels = channels
		}, "playout.channels must not exceed"},
		{"negative restart delay", func(c *PlayoutConfig) { c.RestartDelay = -time.Second }, "playout.restart_delay"},
		{"long restart delay", func(c *PlayoutConfig) { c.RestartDelay = time.Hour + time.Second }, "playout.restart_delay"},
		{"short epg window", func(c *PlayoutConfig) { c.EPGWindow = 30 * time.Minute }, "playout.epg_window"},
		{"long epg window", func(c *PlayoutConfig) { c.EPGWindow = PlayoutMaxEPGWindow + time.Hour }, "playout.epg_window"},
		{"publish base http", func(c *PlayoutConfig) { c.PublishBaseURL = "http://127.0.0.1:1935" }, "playout.publish_base_url"},
		{"publish base no host", func(c *PlayoutConfig) { c.PublishBaseURL = "rtmp://" }, "playout.publish_base_url"},
		{"publish base query", func(c *PlayoutConfig) { c.PublishBaseURL = "rtmp://127.0.0.1:1935?x=1" }, "playout.publish_base_url"},
		{"blank name", func(c *PlayoutConfig) { c.Channels[0].Name = " " }, "playout.channels[0].name"},
		{"bad name", func(c *PlayoutConfig) { c.Channels[0].Name = "bad name" }, "playout.channels[0].name"},
		{"long name", func(c *PlayoutConfig) { c.Channels[0].Name = strings.Repeat("a", 33) }, "playout.channels[0].name"},
		{"duplicate name", func(c *PlayoutConfig) {
			c.Channels = append(c.Channels, PlayoutChannelConfig{Name: "news", Items: []PlayoutItemConfig{{File: "b.mp4", Duration: time.Second}}})
		}, "duplicated"},
		{"stream key without app", func(c *PlayoutConfig) { c.Channels[0].StreamKey = "news" }, "playout.channels[0].stream_key"},
		{"stream key with space", func(c *PlayoutConfig) { c.Channels[0].StreamKey = "live/my news" }, "playout.channels[0].stream_key"},
		{"duplicate stream key", func(c *PlayoutConfig) {
			c.Channels = append(c.Channels, PlayoutChannelConfig{
				Name: "other", StreamKey: "playout/news",
				Items: []PlayoutItemConfig{{File: "b.mp4", Duration: time.Second}},
			})
		}, "duplicated"},
		{"no items", func(c *PlayoutConfig) { c.Channels[0].Items = nil }, "playout.channels[0].items must not be empty"},
		{"too many items", func(c *PlayoutConfig) {
			items := make([]PlayoutItemConfig, PlayoutMaxItemsPerChannel+1)
			for i := range items {
				items[i] = PlayoutItemConfig{File: "a.mp4", Duration: time.Second}
			}
			c.Channels[0].Items = items
		}, "playout.channels[0].items must not exceed"},
		{"item no source", func(c *PlayoutConfig) { c.Channels[0].Items[0].File = "" }, "exactly one of file, recording, or dvr"},
		{"item two sources", func(c *PlayoutConfig) { c.Channels[0].Items[0].Recording = "live/x.mp4" }, "exactly one of file, recording, or dvr"},
		{"item zero duration", func(c *PlayoutConfig) { c.Channels[0].Items[0].Duration = 0 }, "playout.channels[0].items[0].duration"},
		{"item negative duration", func(c *PlayoutConfig) { c.Channels[0].Items[0].Duration = -time.Second }, "playout.channels[0].items[0].duration"},
		{"item huge duration", func(c *PlayoutConfig) { c.Channels[0].Items[0].Duration = 48 * time.Hour }, "playout.channels[0].items[0].duration"},
		{"absolute file", func(c *PlayoutConfig) { c.Channels[0].Items[0].File = "/etc/passwd" }, "playout.channels[0].items[0].file"},
		{"traversal file", func(c *PlayoutConfig) { c.Channels[0].Items[0].File = "../secret.mp4" }, "playout.channels[0].items[0].file"},
		{"nested traversal file", func(c *PlayoutConfig) { c.Channels[0].Items[0].File = "news/../../secret.mp4" }, "playout.channels[0].items[0].file"},
		{"absolute recording", func(c *PlayoutConfig) { c.Channels[0].Items[1].Recording = "/tmp/x.mp4" }, "playout.channels[0].items[1].recording"},
		{"traversal recording", func(c *PlayoutConfig) { c.Channels[0].Items[1].Recording = "../x.mp4" }, "playout.channels[0].items[1].recording"},
		{"blank dvr", func(c *PlayoutConfig) { c.Channels[0].Items[2].DVR = " " }, "exactly one of file, recording, or dvr"},
		{"bad anchor", func(c *PlayoutConfig) { c.Channels[0].Anchor = "tomorrow" }, "playout.channels[0].anchor"},
		{"long title", func(c *PlayoutConfig) {
			c.Channels[0].Items[0].Title = strings.Repeat("t", 257)
		}, "playout.channels[0].items[0].title"},
		{"long description", func(c *PlayoutConfig) {
			c.Channels[0].Items[0].Description = strings.Repeat("d", 1025)
		}, "playout.channels[0].items[0].description"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := enabledPlayoutConfig()
			tc.mutate(&cfg)
			err := ValidatePlayoutConfig(cfg)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want substring %q", err, tc.want)
			}
		})
	}
}

func TestValidatePlayoutConfigValidatesDisabledChannels(t *testing.T) {
	cfg := enabledPlayoutConfig()
	cfg.Enabled = false
	cfg.Channels[0].Items[0].Duration = 0
	if err := ValidatePlayoutConfig(cfg); err == nil {
		t.Fatal("disabled playout configuration should still validate channel definitions")
	}
}

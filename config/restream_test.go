package config

import (
	"strings"
	"testing"
	"time"
)

func TestRestreamDefaults(t *testing.T) {
	cfg := Defaults()
	if cfg.Restream.Enabled {
		t.Fatal("restream must be disabled by default")
	}
	if cfg.Restream.StreamPattern != "*" {
		t.Fatalf("restream.stream_pattern = %q, want *", cfg.Restream.StreamPattern)
	}
	if cfg.Restream.RetryInterval != 2*time.Second || cfg.Restream.RetryMaxInterval != 30*time.Second {
		t.Fatalf("retry intervals = %s/%s, want 2s/30s", cfg.Restream.RetryInterval, cfg.Restream.RetryMaxInterval)
	}
	if cfg.Restream.MaxDestinationsPerStream != 8 {
		t.Fatalf("max_destinations_per_stream = %d, want 8", cfg.Restream.MaxDestinationsPerStream)
	}
	if cfg.Restream.SRT.Latency != 120*time.Millisecond || cfg.Restream.SRT.PBKeyLen != 16 {
		t.Fatalf("restream.srt = %+v, want latency 120ms pbkeylen 16", cfg.Restream.SRT)
	}
}

func restreamTestConfig() RestreamConfig {
	return RestreamConfig{
		Enabled:                  true,
		StreamPattern:            "live/*",
		RetryInterval:            time.Second,
		RetryMaxInterval:         10 * time.Second,
		MaxDestinationsPerStream: 4,
		Destinations: []RestreamDestinationConfig{
			{
				Name:      "youtube-main",
				Preset:    RestreamPresetYouTube,
				StreamKey: "abcd-1234",
			},
			{
				Name:          "twitch-live",
				Preset:        RestreamPresetTwitch,
				StreamKey:     "live_12345",
				StreamPattern: "live/events/*",
				BackupURLs:    []string{"rtmps://backup.example.com/app/{stream}", "srt://backup.example.com:6000?streamid={stream}"},
				FailoverAfter: 5,
			},
			{
				Name:   "custom-srt",
				Preset: RestreamPresetCustom,
				URL:    "srt://ingest.example.com:6000?streamid={key}",
			},
			{
				Name:   "dub-ja",
				Preset: RestreamPresetCustom,
				URL:    "rtmp://dub.example.com/live/{primary}-{lang}",
				Dub:    "ja",
			},
		},
	}
}

func TestValidateRestreamConfig(t *testing.T) {
	cfg := Defaults()
	cfg.Restream = restreamTestConfig()
	if err := Validate(cfg); err != nil {
		t.Fatalf("valid restream rejected: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*RestreamConfig)
	}{
		{"invalid stream pattern", func(r *RestreamConfig) { r.StreamPattern = "[" }},
		{"negative retry interval", func(r *RestreamConfig) { r.RetryInterval = -time.Second }},
		{"negative retry max", func(r *RestreamConfig) { r.RetryMaxInterval = -time.Second }},
		{"retry max below interval", func(r *RestreamConfig) { r.RetryInterval = 5 * time.Second; r.RetryMaxInterval = time.Second }},
		{"max destinations too high", func(r *RestreamConfig) { r.MaxDestinationsPerStream = 65 }},
		{"negative max destinations", func(r *RestreamConfig) { r.MaxDestinationsPerStream = -1 }},
		{"negative srt latency", func(r *RestreamConfig) { r.SRT.Latency = -time.Millisecond }},
		{"short srt passphrase", func(r *RestreamConfig) { r.SRT.Passphrase = "short" }},
		{"bad srt pbkeylen", func(r *RestreamConfig) { r.SRT.Passphrase = "0123456789"; r.SRT.PBKeyLen = 20 }},
		{"too many destinations", func(r *RestreamConfig) {
			base := r.Destinations[0]
			for i := 0; i < 65; i++ {
				d := base
				d.Name = "dest-" + strings.Repeat("x", i%3) + string(rune('a'+i%26))
				r.Destinations = append(r.Destinations, d)
			}
		}},
		{"invalid name", func(r *RestreamConfig) { r.Destinations[0].Name = "-bad" }},
		{"long name", func(r *RestreamConfig) { r.Destinations[0].Name = strings.Repeat("a", 33) }},
		{"duplicate name", func(r *RestreamConfig) { r.Destinations[1].Name = r.Destinations[0].Name }},
		{"unknown preset", func(r *RestreamConfig) { r.Destinations[0].Preset = "vimeo" }},
		{"preset without stream key", func(r *RestreamConfig) { r.Destinations[0].StreamKey = "" }},
		{"preset stream key with slash", func(r *RestreamConfig) { r.Destinations[0].StreamKey = "a/b" }},
		{"preset stream key with space", func(r *RestreamConfig) { r.Destinations[0].StreamKey = "a b" }},
		{"preset stream key too long", func(r *RestreamConfig) { r.Destinations[0].StreamKey = strings.Repeat("k", 513) }},
		{"preset url with placeholder", func(r *RestreamConfig) { r.Destinations[0].URL = "rtmps://host/app/{stream}" }},
		{"custom without url", func(r *RestreamConfig) { r.Destinations[2].URL = "" }},
		{"custom unsupported scheme", func(r *RestreamConfig) { r.Destinations[2].URL = "https://host/live/{stream}" }},
		{"custom missing host", func(r *RestreamConfig) { r.Destinations[2].URL = "rtmp:///live/{stream}" }},
		{"custom userinfo", func(r *RestreamConfig) { r.Destinations[2].URL = "rtmp://user:pass@host/live/{stream}" }},
		{"custom rtmp without app path", func(r *RestreamConfig) { r.Destinations[2].URL = "rtmp://host" }},
		{"custom whitespace", func(r *RestreamConfig) { r.Destinations[2].URL = "rtmp://host/live/{stream} x" }},
		{"custom url too long", func(r *RestreamConfig) { r.Destinations[2].URL = "rtmp://host/" + strings.Repeat("a", 1024) }},
		{"invalid destination pattern", func(r *RestreamConfig) { r.Destinations[0].StreamPattern = "[" }},
		{"non canonical dub", func(r *RestreamConfig) { r.Destinations[3].Dub = "ja-jp" }},
		{"undefined dub", func(r *RestreamConfig) { r.Destinations[3].Dub = "und" }},
		{"invalid dub", func(r *RestreamConfig) { r.Destinations[3].Dub = "not a tag" }},
		{"too many backups", func(r *RestreamConfig) {
			r.Destinations[1].BackupURLs = make([]string, 9)
			for i := range r.Destinations[1].BackupURLs {
				r.Destinations[1].BackupURLs[i] = "rtmp://backup.example.com/live/{stream}"
			}
		}},
		{"invalid backup", func(r *RestreamConfig) { r.Destinations[1].BackupURLs = []string{"ftp://backup/live/{stream}"} }},
		{"failover too high", func(r *RestreamConfig) { r.Destinations[1].FailoverAfter = 101 }},
		{"negative failover", func(r *RestreamConfig) { r.Destinations[1].FailoverAfter = -1 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Defaults()
			restream := restreamTestConfig()
			tc.mutate(&restream)
			cfg.Restream = restream
			if err := Validate(cfg); err == nil {
				t.Fatal("invalid restream config was accepted")
			}
		})
	}
}

func TestValidateRestreamDisabledStillValidates(t *testing.T) {
	cfg := Defaults()
	cfg.Restream = restreamTestConfig()
	cfg.Restream.Enabled = false
	cfg.Restream.Destinations[0].StreamKey = ""
	if err := Validate(cfg); err == nil {
		t.Fatal("disabled restream with invalid destination was accepted")
	}
}

func TestRestreamPresetBase(t *testing.T) {
	cases := map[string]string{
		RestreamPresetYouTube:  "rtmps://a.rtmp.youtube.com/live2",
		RestreamPresetTwitch:   "rtmps://live-api-s.twitch.com:443/app",
		RestreamPresetFacebook: "rtmps://live-api-s.facebook.com:443/rtmp",
		" YouTube ":            "rtmps://a.rtmp.youtube.com/live2",
		RestreamPresetCustom:   "",
		"unknown":              "",
	}
	for preset, want := range cases {
		if got := RestreamPresetBase(preset); got != want {
			t.Errorf("RestreamPresetBase(%q) = %q, want %q", preset, got, want)
		}
	}
}

func TestNormalizeLanguageTag(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"ja", "ja", true},
		{"JA", "ja", true},
		{" pt-br ", "pt-BR", true},
		{"zh-hans-cn", "zh-Hans-CN", true},
		{"en-US", "en-US", true},
		{"yue", "yue", true},
		{"", "", false},
		{"und", "und", true},
		{"a", "", false},
		{"en_US", "", false},
		{"en-", "", false},
		{"-en", "", false},
		{"en-123456789", "", false},
		{"en-" + strings.Repeat("a-", 8) + "b", "", false},
		{strings.Repeat("a", 36), "", false},
	}
	for _, tc := range cases {
		got, ok := NormalizeLanguageTag(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Errorf("NormalizeLanguageTag(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestQuotaTenantRestreamLimitValidation(t *testing.T) {
	cfg := Defaults()
	cfg.Quota = quotaTestConfig()
	cfg.Quota.Tenants[0].MaxRestreamDestinations = 2
	if err := Validate(cfg); err != nil {
		t.Fatalf("valid restream quota rejected: %v", err)
	}
	cfg.Quota.Tenants[0].MaxRestreamDestinations = -1
	if err := Validate(cfg); err == nil {
		t.Fatal("negative max_restream_destinations was accepted")
	}
}

func TestSampleConfigRestreamSection(t *testing.T) {
	cfg, err := Load("../configs/liveforge.yaml")
	if err != nil {
		t.Fatalf("load sample: %v", err)
	}
	if cfg.Restream.Enabled {
		t.Fatal("sample restream must stay disabled")
	}
	if err := Validate(cfg); err != nil {
		t.Fatalf("sample config rejected: %v", err)
	}
}

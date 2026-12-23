package config

import (
	"strings"
	"testing"
	"time"
)

func TestValidateVoiceAIConfigDisabledAllowsZeroValues(t *testing.T) {
	if err := ValidateVoiceAIConfig(VoiceAIConfig{}); err != nil {
		t.Fatalf("disabled voice AI should accept zero values: %v", err)
	}
}

func TestValidateVoiceAIConfigAcceptsEnabledDefaults(t *testing.T) {
	cfg := Defaults().VoiceAI
	cfg.Enabled = true
	cfg.Endpoint = "ws://127.0.0.1:9100/voice"
	if err := ValidateVoiceAIConfig(cfg); err != nil {
		t.Fatalf("enabled defaults should be valid: %v", err)
	}
}

func TestValidateVoiceAIConfigRejectsInvalidValues(t *testing.T) {
	valid := VoiceAIConfig{
		Enabled:         true,
		Endpoint:        "wss://example.com/voice",
		StreamPattern:   "*",
		QueueSize:       4,
		MaxMessageBytes: 1024,
		Timeout:         time.Second,
	}
	cases := []struct {
		name   string
		mutate func(*VoiceAIConfig)
		want   string
	}{
		{"missing endpoint", func(c *VoiceAIConfig) { c.Endpoint = "" }, "voiceai.endpoint"},
		{"http scheme", func(c *VoiceAIConfig) { c.Endpoint = "https://example.com/voice" }, "ws or wss"},
		{"missing host", func(c *VoiceAIConfig) { c.Endpoint = "ws:///voice" }, "ws or wss"},
		{"blank pattern", func(c *VoiceAIConfig) { c.StreamPattern = "  " }, "voiceai.stream_pattern"},
		{"zero queue", func(c *VoiceAIConfig) { c.QueueSize = 0 }, "voiceai.queue_size"},
		{"large queue", func(c *VoiceAIConfig) { c.QueueSize = 1025 }, "voiceai.queue_size"},
		{"small message", func(c *VoiceAIConfig) { c.MaxMessageBytes = 1 }, "voiceai.max_message_bytes"},
		{"large message", func(c *VoiceAIConfig) { c.MaxMessageBytes = 1<<20 + 1 }, "voiceai.max_message_bytes"},
		{"zero timeout", func(c *VoiceAIConfig) { c.Timeout = 0 }, "voiceai.timeout"},
		{"bad header name", func(c *VoiceAIConfig) { c.Headers = map[string]string{"": "x"} }, "invalid header name"},
		{"header newline", func(c *VoiceAIConfig) { c.Headers = map[string]string{"X-Token": "a\r\nb"} }, "newline"},
		{"aigc notice without content", func(c *VoiceAIConfig) { c.AIGCNotice = VoiceAIAIGCNoticeConfig{Enabled: true} }, "requires text or audio"},
		{"aigc notice long text", func(c *VoiceAIConfig) { c.AIGCNotice = VoiceAIAIGCNoticeConfig{Enabled: true, Text: strings.Repeat("a", 513)} }, "aigc_notice.text"},
		{"aigc notice multiline text", func(c *VoiceAIConfig) { c.AIGCNotice = VoiceAIAIGCNoticeConfig{Enabled: true, Text: "a\nb"} }, "single line"},
		{"aigc notice long audio path", func(c *VoiceAIConfig) { c.AIGCNotice = VoiceAIAIGCNoticeConfig{Enabled: true, Audio: strings.Repeat("a", 1025)} }, "aigc_notice.audio"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid
			tc.mutate(&cfg)
			err := ValidateVoiceAIConfig(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ValidateVoiceAIConfig() error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestValidateVoiceAIConfigAcceptsAIGCNotice(t *testing.T) {
	cfg := VoiceAIConfig{
		Enabled:         true,
		Endpoint:        "wss://example.com/voice",
		StreamPattern:   "*",
		QueueSize:       4,
		MaxMessageBytes: 1024,
		Timeout:         time.Second,
		AIGCNotice:      VoiceAIAIGCNoticeConfig{Enabled: true, Text: "AI call", Audio: "/tmp/notice.wav"},
	}
	if err := ValidateVoiceAIConfig(cfg); err != nil {
		t.Fatalf("valid aigc notice rejected: %v", err)
	}
	cfg.AIGCNotice = VoiceAIAIGCNoticeConfig{Enabled: true, Audio: "/tmp/notice.wav"}
	if err := ValidateVoiceAIConfig(cfg); err != nil {
		t.Fatalf("audio-only aigc notice rejected: %v", err)
	}
}

func TestVoiceAIConfigDefaults(t *testing.T) {
	cfg := Defaults().VoiceAI
	if cfg.Enabled {
		t.Fatal("voice AI must be disabled by default")
	}
	if cfg.StreamPattern != "*" || cfg.QueueSize != 32 || cfg.MaxMessageBytes != 64<<10 || cfg.Timeout != 10*time.Second {
		t.Fatalf("unexpected voice AI defaults: %+v", cfg)
	}
}

func TestSampleConfigLoadsWithDisabledVoiceAI(t *testing.T) {
	cfg, err := Load("../configs/liveforge.yaml")
	if err != nil {
		t.Fatalf("load sample config: %v", err)
	}
	if cfg.VoiceAI.Enabled {
		t.Fatal("sample voice AI should be disabled")
	}
	if cfg.VoiceAI.QueueSize != 32 || cfg.VoiceAI.Timeout != 10*time.Second {
		t.Fatalf("sample voice AI defaults were not applied: %+v", cfg.VoiceAI)
	}
}

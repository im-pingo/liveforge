package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func validVoiceBroadcast() GB28181VoiceBroadcastConfig {
	return GB28181VoiceBroadcastConfig{
		Enabled:          true,
		TTSURL:           "http://127.0.0.1:8000/v1/audio/speech",
		TTSTimeout:       15 * time.Second,
		InviteTimeout:    10 * time.Second,
		MaxTextLength:    500,
		MaxAudioDuration: time.Minute,
		Codec:            "pcma",
	}
}

func validCascade() GB28181CascadeConfig {
	return GB28181CascadeConfig{
		Enabled:           true,
		UpperSIPID:        "44010000002000000001",
		UpperSIPAddr:      "10.0.0.1:5060",
		RegisterExpires:   time.Hour,
		KeepaliveInterval: time.Minute,
	}
}

func TestValidateGB28181VoiceBroadcastConfig(t *testing.T) {
	base := GB28181Config{Enabled: true, VoiceBroadcast: validVoiceBroadcast()}
	if err := ValidateGB28181Config(base); err != nil {
		t.Fatalf("valid voice broadcast rejected: %v", err)
	}
	noTTS := base
	noTTS.VoiceBroadcast.TTSURL = ""
	if err := ValidateGB28181Config(noTTS); err != nil {
		t.Fatalf("audio-only voice broadcast rejected: %v", err)
	}
	pcmu := base
	pcmu.VoiceBroadcast.Codec = " PCMU "
	if err := ValidateGB28181Config(pcmu); err != nil {
		t.Fatalf("pcmu codec rejected: %v", err)
	}
	staged := GB28181Config{VoiceBroadcast: GB28181VoiceBroadcastConfig{Codec: "opus"}}
	if err := ValidateGB28181Config(staged); err != nil {
		t.Fatalf("disabled voice broadcast must accept staged values: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*GB28181Config)
		want   string
	}{
		{"gb28181 disabled", func(c *GB28181Config) { c.Enabled = false }, "requires gb28181.enabled"},
		{"relative tts url", func(c *GB28181Config) { c.VoiceBroadcast.TTSURL = "/v1/audio/speech" }, "tts_url"},
		{"ws tts url", func(c *GB28181Config) { c.VoiceBroadcast.TTSURL = "ws://tts/v1" }, "tts_url"},
		{"bad codec", func(c *GB28181Config) { c.VoiceBroadcast.Codec = "opus" }, "codec"},
		{"tts timeout low", func(c *GB28181Config) { c.VoiceBroadcast.TTSTimeout = 0 }, "tts_timeout"},
		{"tts timeout high", func(c *GB28181Config) { c.VoiceBroadcast.TTSTimeout = 2 * time.Minute }, "tts_timeout"},
		{"invite timeout low", func(c *GB28181Config) { c.VoiceBroadcast.InviteTimeout = 500 * time.Millisecond }, "invite_timeout"},
		{"text length low", func(c *GB28181Config) { c.VoiceBroadcast.MaxTextLength = 0 }, "max_text_length"},
		{"text length high", func(c *GB28181Config) { c.VoiceBroadcast.MaxTextLength = 2001 }, "max_text_length"},
		{"audio duration high", func(c *GB28181Config) { c.VoiceBroadcast.MaxAudioDuration = 6 * time.Minute }, "max_audio_duration"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base
			tc.mutate(&cfg)
			err := ValidateGB28181Config(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestValidateGB28181CascadeConfig(t *testing.T) {
	base := GB28181Config{Enabled: true, Cascade: validCascade()}
	if err := ValidateGB28181Config(base); err != nil {
		t.Fatalf("valid cascade rejected: %v", err)
	}
	staged := GB28181Config{Cascade: GB28181CascadeConfig{UpperSIPAddr: "not-an-address"}}
	if err := ValidateGB28181Config(staged); err != nil {
		t.Fatalf("disabled cascade must accept staged values: %v", err)
	}
	tests := []struct {
		name   string
		mutate func(*GB28181Config)
		want   string
	}{
		{"gb28181 disabled", func(c *GB28181Config) { c.Enabled = false }, "requires gb28181.enabled"},
		{"blank upper id", func(c *GB28181Config) { c.Cascade.UpperSIPID = " " }, "upper_sip_id"},
		{"missing port", func(c *GB28181Config) { c.Cascade.UpperSIPAddr = "10.0.0.1" }, "upper_sip_addr"},
		{"expires low", func(c *GB28181Config) { c.Cascade.RegisterExpires = 30 * time.Second }, "register_expires"},
		{"expires high", func(c *GB28181Config) { c.Cascade.RegisterExpires = 25 * time.Hour }, "register_expires"},
		{"keepalive low", func(c *GB28181Config) { c.Cascade.KeepaliveInterval = time.Second }, "keepalive_interval"},
		{"keepalive high", func(c *GB28181Config) { c.Cascade.KeepaliveInterval = 11 * time.Minute }, "keepalive_interval"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base
			tc.mutate(&cfg)
			err := ValidateGB28181Config(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestValidateAlarmEnrichBroadcastConfig(t *testing.T) {
	cfg := AlarmEnrichConfig{
		Enabled:         true,
		StreamPattern:   "*",
		Snapshot:        true,
		ClipDuration:    10 * time.Second,
		Timeout:         30 * time.Second,
		Workers:         1,
		QueueSize:       4,
		MaxRecentEvents: 2,
		Broadcast:       AlarmEnrichBroadcastConfig{Enabled: true, Text: "Alarm {type}", Cooldown: 30 * time.Second},
	}
	if err := ValidateAlarmEnrichConfig(cfg); err != nil {
		t.Fatalf("valid broadcast rejected: %v", err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*AlarmEnrichConfig)
		want   string
	}{
		{"blank text", func(c *AlarmEnrichConfig) { c.Broadcast.Text = "  " }, "broadcast.text"},
		{"negative cooldown", func(c *AlarmEnrichConfig) { c.Broadcast.Cooldown = -time.Second }, "broadcast.cooldown"},
		{"long cooldown", func(c *AlarmEnrichConfig) { c.Broadcast.Cooldown = 2 * time.Hour }, "broadcast.cooldown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			copyCfg := cfg
			tc.mutate(&copyCfg)
			err := ValidateAlarmEnrichConfig(copyCfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestAlarmBroadcastRequiresVoiceBroadcast(t *testing.T) {
	cfg := Defaults()
	cfg.GB28181.Enabled = true
	cfg.AlarmEnrich.Enabled = true
	cfg.AlarmEnrich.Broadcast.Enabled = true
	cfg.AlarmEnrich.Broadcast.Text = "Alarm"
	err := Validate(cfg)
	if err == nil || !strings.Contains(err.Error(), "alarm_enrich.broadcast requires gb28181.voice_broadcast") {
		t.Fatalf("error = %v, want voice broadcast dependency", err)
	}
	cfg.GB28181.VoiceBroadcast.Enabled = true
	if err := Validate(cfg); err != nil {
		t.Fatalf("alarm broadcast with voice broadcast enabled rejected: %v", err)
	}
}

func TestGB28181VoiceBroadcastAndCascadeDefaults(t *testing.T) {
	cfg := Defaults()
	vb := cfg.GB28181.VoiceBroadcast
	if vb.Enabled || vb.TTSTimeout != 15*time.Second || vb.InviteTimeout != 10*time.Second ||
		vb.MaxTextLength != 500 || vb.MaxAudioDuration != time.Minute || vb.Codec != "pcma" {
		t.Fatalf("voice broadcast defaults = %+v", vb)
	}
	cascade := cfg.GB28181.Cascade
	if cascade.Enabled || cascade.RegisterExpires != time.Hour || cascade.KeepaliveInterval != time.Minute {
		t.Fatalf("cascade defaults = %+v", cascade)
	}
	broadcast := cfg.AlarmEnrich.Broadcast
	if broadcast.Enabled || broadcast.Cooldown != 30*time.Second {
		t.Fatalf("alarm broadcast defaults = %+v", broadcast)
	}
}

func TestLoadGB28181VoiceBroadcastAndCascadeYAML(t *testing.T) {
	t.Setenv("LF_TEST_CASCADE_PASSWORD", "from-env")
	path := filepath.Join(t.TempDir(), "liveforge.yaml")
	data := `
sip:
  enabled: true
gb28181:
  enabled: true
  voice_broadcast:
    enabled: true
    tts_url: http://127.0.0.1:8000/v1/audio/speech
    tts_model: tts-1
    tts_voice: alloy
    codec: pcmu
  cascade:
    enabled: true
    upper_sip_id: "44010000002000000001"
    upper_sip_addr: 10.0.0.1:5060
    password: ${LF_TEST_CASCADE_PASSWORD}
    channel_prefix: "3402"
alarm_enrich:
  enabled: true
  broadcast:
    enabled: true
    text: "Alarm {type} on {device_id}"
`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	vb := cfg.GB28181.VoiceBroadcast
	if !vb.Enabled || vb.TTSModel != "tts-1" || vb.TTSVoice != "alloy" || vb.Codec != "pcmu" || vb.InviteTimeout != 10*time.Second {
		t.Fatalf("voice broadcast = %+v", vb)
	}
	cascade := cfg.GB28181.Cascade
	if !cascade.Enabled || cascade.Password != "from-env" || cascade.ChannelPrefix != "3402" || cascade.RegisterExpires != time.Hour {
		t.Fatalf("cascade = %+v", cascade)
	}
	if !cfg.AlarmEnrich.Broadcast.Enabled || cfg.AlarmEnrich.Broadcast.Cooldown != 30*time.Second {
		t.Fatalf("alarm broadcast = %+v", cfg.AlarmEnrich.Broadcast)
	}
}

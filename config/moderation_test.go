package config

import (
	"strings"
	"testing"
	"time"
)

func TestValidateModerationConfigDisabledAllowsZeroValues(t *testing.T) {
	if err := ValidateModerationConfig(ModerationConfig{}); err != nil {
		t.Fatalf("disabled moderation should accept zero values: %v", err)
	}
}

func TestValidateModerationConfigAcceptsEnabledDefaults(t *testing.T) {
	cfg := Defaults().Moderation
	cfg.Enabled = true
	cfg.Rules = []ModerationRule{{Type: "moderation", Action: "event"}}
	if err := ValidateModerationConfig(cfg); err != nil {
		t.Fatalf("enabled defaults should be valid: %v", err)
	}
}

func TestValidateModerationConfigRejectsInvalidValues(t *testing.T) {
	valid := ModerationConfig{
		Enabled:       true,
		StreamPattern: "*",
		Cooldown:      time.Second,
		HistorySize:   16,
		Rules:         []ModerationRule{{Type: "moderation", MinScore: 0.5, Action: "kick"}},
	}
	cases := []struct {
		name   string
		mutate func(*ModerationConfig)
		want   string
	}{
		{"blank pattern", func(c *ModerationConfig) { c.StreamPattern = "  " }, "moderation.stream_pattern"},
		{"negative cooldown", func(c *ModerationConfig) { c.Cooldown = -time.Second }, "moderation.cooldown"},
		{"small history", func(c *ModerationConfig) { c.HistorySize = 0 }, "moderation.history_size"},
		{"large history", func(c *ModerationConfig) { c.HistorySize = 4097 }, "moderation.history_size"},
		{"no rules", func(c *ModerationConfig) { c.Rules = nil }, "moderation.rules"},
		{"blank rule type", func(c *ModerationConfig) { c.Rules = []ModerationRule{{Type: " "}} }, "type"},
		{"negative score", func(c *ModerationConfig) { c.Rules = []ModerationRule{{Type: "x", MinScore: -0.1}} }, "min_score"},
		{"score above one", func(c *ModerationConfig) { c.Rules = []ModerationRule{{Type: "x", MinScore: 1.1}} }, "min_score"},
		{"unknown action", func(c *ModerationConfig) { c.Rules = []ModerationRule{{Type: "x", Action: "drop"}} }, "action"},
		{"negative rule duration", func(c *ModerationConfig) {
			c.Rules = []ModerationRule{{Type: "x", Action: "mute", Duration: -time.Second}}
		}, "duration"},
		{"large rule duration", func(c *ModerationConfig) {
			c.Rules = []ModerationRule{{Type: "x", Action: "cut", Duration: 11 * time.Minute}}
		}, "duration"},
		{"slate without slate stream", func(c *ModerationConfig) { c.Rules = []ModerationRule{{Type: "x", Action: "slate"}} }, "slate_stream"},
		{"negative slate duration", func(c *ModerationConfig) { c.SlateDuration = -time.Second }, "slate_duration"},
		{"large slate duration", func(c *ModerationConfig) { c.SlateDuration = 11 * time.Minute }, "slate_duration"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid
			cfg.Rules = append([]ModerationRule(nil), valid.Rules...)
			tc.mutate(&cfg)
			err := ValidateModerationConfig(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ValidateModerationConfig() error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestValidateModerationPolicies(t *testing.T) {
	valid := Defaults().Moderation
	valid.Enabled = true

	policiesOnly := valid
	policiesOnly.Rules = nil
	policiesOnly.Policies = []ModerationPolicy{{
		StreamPattern: "live/room-*",
		Cooldown:      time.Minute,
		Rules:         []ModerationRule{{Type: "moderation", Label: "nsfw", Action: "event"}},
	}}
	if err := ValidateModerationConfig(policiesOnly); err != nil {
		t.Fatalf("policies without default rules rejected: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*ModerationConfig)
		want   string
	}{
		{"blank policy pattern", func(c *ModerationConfig) {
			c.Policies = []ModerationPolicy{{StreamPattern: " ", Rules: []ModerationRule{{Type: "x"}}}}
		}, "stream_pattern"},
		{"negative policy cooldown", func(c *ModerationConfig) {
			c.Policies = []ModerationPolicy{{StreamPattern: "*", Cooldown: -time.Second, Rules: []ModerationRule{{Type: "x"}}}}
		}, "cooldown"},
		{"policy without rules", func(c *ModerationConfig) {
			c.Policies = []ModerationPolicy{{StreamPattern: "*"}}
		}, "rules must contain"},
		{"policy rule invalid", func(c *ModerationConfig) {
			c.Policies = []ModerationPolicy{{StreamPattern: "*", Rules: []ModerationRule{{Type: "x", Action: "drop"}}}}
		}, "action"},
		{"policy slate without slate stream", func(c *ModerationConfig) {
			c.Policies = []ModerationPolicy{{StreamPattern: "*", Rules: []ModerationRule{{Type: "x", Action: "slate"}}}}
		}, "slate_stream"},
		{"policy negative slate duration", func(c *ModerationConfig) {
			c.Policies = []ModerationPolicy{{StreamPattern: "*", SlateDuration: -time.Second, Rules: []ModerationRule{{Type: "x"}}}}
		}, "slate_duration"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid
			cfg.Rules = []ModerationRule{{Type: "moderation"}}
			tc.mutate(&cfg)
			err := ValidateModerationConfig(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ValidateModerationConfig() error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestModerationConfigDefaults(t *testing.T) {
	cfg := Defaults().Moderation
	if cfg.Enabled {
		t.Fatal("moderation must be disabled by default")
	}
	if cfg.StreamPattern != "*" || cfg.Cooldown != 30*time.Second || cfg.HistorySize != 256 {
		t.Fatalf("unexpected moderation defaults: %+v", cfg)
	}
	if len(cfg.Rules) != 0 {
		t.Fatalf("moderation must start without rules: %+v", cfg.Rules)
	}
	if len(cfg.Policies) != 0 {
		t.Fatalf("moderation must start without policies: %+v", cfg.Policies)
	}
}

func TestSampleConfigLoadsWithDisabledModeration(t *testing.T) {
	cfg, err := Load("../configs/liveforge.yaml")
	if err != nil {
		t.Fatalf("load sample config: %v", err)
	}
	if cfg.Moderation.Enabled {
		t.Fatal("sample moderation should be disabled")
	}
	if cfg.Moderation.Cooldown != 30*time.Second || cfg.Moderation.HistorySize != 256 {
		t.Fatalf("sample moderation defaults were not applied: %+v", cfg.Moderation)
	}
}

func TestValidateModerationOutputActions(t *testing.T) {
	cfg := Defaults().Moderation
	cfg.Enabled = true
	cfg.Rules = []ModerationRule{
		{Type: "moderation", Action: "mute"},
		{Type: "moderation", Action: "cut", Duration: 2 * time.Second},
	}
	if err := ValidateModerationConfig(cfg); err != nil {
		t.Fatalf("mute/cut rules rejected: %v", err)
	}

	cfg.SlateStream = "live/slate"
	cfg.SlateDuration = 15 * time.Second
	cfg.Rules = append(cfg.Rules, ModerationRule{Type: "moderation", Action: "slate"})
	if err := ValidateModerationConfig(cfg); err != nil {
		t.Fatalf("slate rule with slate_stream rejected: %v", err)
	}

	cfg.Rules = []ModerationRule{{Type: "moderation", Action: "slate"}}
	cfg.SlateStream = ""
	cfg.Policies = []ModerationPolicy{{
		StreamPattern: "*",
		SlateStream:   "live/policy-slate",
		Rules:         []ModerationRule{{Type: "moderation", Action: "slate"}},
	}}
	if err := ValidateModerationConfig(cfg); err == nil || !strings.Contains(err.Error(), "slate_stream") {
		t.Fatalf("default slate rule without default slate_stream error = %v, want slate_stream rejection", err)
	}
	cfg.Rules = []ModerationRule{{Type: "moderation", Action: "mute"}}
	if err := ValidateModerationConfig(cfg); err != nil {
		t.Fatalf("policy slate_stream should satisfy policy slate rule: %v", err)
	}
}

func TestValidateStreamDelayMS(t *testing.T) {
	cfg := Defaults()
	cfg.Stream.DelayMS = 0
	if err := Validate(cfg); err != nil {
		t.Fatalf("delay_ms=0 rejected: %v", err)
	}
	cfg.Stream.DelayMS = 60000
	if err := Validate(cfg); err != nil {
		t.Fatalf("delay_ms=60000 rejected: %v", err)
	}
	cfg.Stream.DelayMS = -1
	if err := Validate(cfg); err == nil || !strings.Contains(err.Error(), "stream.delay_ms") {
		t.Fatalf("Validate() error = %v, want stream.delay_ms rejection", err)
	}
	cfg.Stream.DelayMS = 60001
	if err := Validate(cfg); err == nil || !strings.Contains(err.Error(), "stream.delay_ms") {
		t.Fatalf("Validate() error = %v, want stream.delay_ms rejection", err)
	}
}

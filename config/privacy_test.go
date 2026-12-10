package config

import (
	"strings"
	"testing"
)

func TestPrivacyDefaults(t *testing.T) {
	cfg := Defaults()
	if cfg.Privacy.Enabled {
		t.Fatal("privacy must be disabled by default")
	}
	if !cfg.Privacy.Redaction.Enabled {
		t.Fatal("privacy.redaction.enabled must default to true")
	}
	if got := strings.Join(cfg.Privacy.Redaction.Patterns, ","); got != "email,credit_card,phone" {
		t.Fatalf("default patterns = %q, want email,credit_card,phone", got)
	}
	if got := PrivacyConsentDefault(cfg.Privacy.Consent); got != "allow" {
		t.Fatalf("consent default = %q, want allow", got)
	}
}

func privacyTestConfig() PrivacyConfig {
	return PrivacyConfig{
		Enabled: true,
		Redaction: PrivacyRedactionConfig{
			Enabled:  true,
			Patterns: []string{"email", "credit_card"},
			Custom:   []PrivacyCustomRegexp{{Name: "ssn", Pattern: `\b\d{3}-\d{2}-\d{4}\b`}},
		},
		Consent: PrivacyConsentConfig{Default: "deny"},
	}
}

func TestValidatePrivacyConfig(t *testing.T) {
	cfg := Defaults()
	cfg.Privacy = privacyTestConfig()
	if err := Validate(cfg); err != nil {
		t.Fatalf("valid privacy config rejected: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*PrivacyConfig)
	}{
		{"unknown builtin", func(p *PrivacyConfig) {
			p.Redaction.Patterns = []string{"passport"}
		}},
		{"blank builtin", func(p *PrivacyConfig) {
			p.Redaction.Patterns = []string{" "}
		}},
		{"duplicate builtin", func(p *PrivacyConfig) {
			p.Redaction.Patterns = []string{"email", "email"}
		}},
		{"duplicate custom", func(p *PrivacyConfig) {
			p.Redaction.Custom = append(p.Redaction.Custom, p.Redaction.Custom[0])
		}},
		{"custom reuses builtin", func(p *PrivacyConfig) {
			p.Redaction.Custom = append(p.Redaction.Custom, PrivacyCustomRegexp{Name: "email", Pattern: `x`})
		}},
		{"duplicate across kinds", func(p *PrivacyConfig) {
			p.Redaction.Custom = append(p.Redaction.Custom, PrivacyCustomRegexp{Name: "email", Pattern: `x`})
		}},
		{"invalid custom name", func(p *PrivacyConfig) {
			p.Redaction.Custom = append(p.Redaction.Custom, PrivacyCustomRegexp{Name: "SSN", Pattern: `x`})
		}},
		{"empty custom pattern", func(p *PrivacyConfig) {
			p.Redaction.Custom = append(p.Redaction.Custom, PrivacyCustomRegexp{Name: "empty", Pattern: ""})
		}},
		{"invalid custom pattern", func(p *PrivacyConfig) {
			p.Redaction.Custom = append(p.Redaction.Custom, PrivacyCustomRegexp{Name: "broken", Pattern: "["})
		}},
		{"long custom pattern", func(p *PrivacyConfig) {
			p.Redaction.Custom = append(p.Redaction.Custom, PrivacyCustomRegexp{Name: "long", Pattern: strings.Repeat("a", 513)})
		}},
		{"invalid consent default", func(p *PrivacyConfig) {
			p.Consent.Default = "maybe"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Defaults()
			privacy := privacyTestConfig()
			tc.mutate(&privacy)
			cfg.Privacy = privacy
			if err := Validate(cfg); err == nil {
				t.Fatal("invalid privacy configuration was accepted")
			}
		})
	}
}

func TestValidatePrivacyConfigAllowsDisabledSections(t *testing.T) {
	cfg := Defaults()
	cfg.Privacy = PrivacyConfig{
		Redaction: PrivacyRedactionConfig{Enabled: false, Patterns: []string{"unknown"}},
		Consent:   PrivacyConsentConfig{Default: ""},
	}
	if err := Validate(cfg); err != nil {
		t.Fatalf("disabled redaction must not validate patterns: %v", err)
	}
	if got := PrivacyConsentDefault(cfg.Privacy.Consent); got != "allow" {
		t.Fatalf("empty consent default = %q, want allow", got)
	}
}

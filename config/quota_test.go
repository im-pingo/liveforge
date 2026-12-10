package config

import (
	"testing"
	"time"
)

func TestQuotaDefaults(t *testing.T) {
	cfg := Defaults()
	if cfg.Quota.Enabled {
		t.Fatal("quota must be disabled by default")
	}
	if cfg.Quota.Window != time.Hour {
		t.Fatalf("quota.window = %s, want 1h", cfg.Quota.Window)
	}
	if len(cfg.Quota.Tenants) != 0 {
		t.Fatalf("quota.tenants = %d, want 0", len(cfg.Quota.Tenants))
	}
}

func quotaTestConfig() QuotaConfig {
	return QuotaConfig{
		Enabled: true,
		Window:  time.Hour,
		Tenants: []QuotaTenantConfig{{
			Name:               "tenant-a",
			StreamPattern:      "live/*",
			MaxPublishers:      1,
			MaxSubscribers:     2,
			MaxAnalyzeSessions: 3,
			MaxVoiceCalls:      4,
			MaxCaptureBytes:    1 << 20,
		}},
	}
}

func TestValidateQuotaConfig(t *testing.T) {
	cfg := Defaults()
	cfg.Quota = quotaTestConfig()
	if err := Validate(cfg); err != nil {
		t.Fatalf("valid quota rejected: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*QuotaConfig)
	}{
		{"duplicate name", func(q *QuotaConfig) {
			second := q.Tenants[0]
			q.Tenants = append(q.Tenants, second)
		}},
		{"empty name", func(q *QuotaConfig) { q.Tenants[0].Name = " " }},
		{"padded name", func(q *QuotaConfig) { q.Tenants[0].Name = " tenant-a " }},
		{"long name", func(q *QuotaConfig) { q.Tenants[0].Name = string(make([]byte, 65)) }},
		{"empty pattern", func(q *QuotaConfig) { q.Tenants[0].StreamPattern = "" }},
		{"invalid glob", func(q *QuotaConfig) { q.Tenants[0].StreamPattern = "[" }},
		{"negative publishers", func(q *QuotaConfig) { q.Tenants[0].MaxPublishers = -1 }},
		{"negative subscribers", func(q *QuotaConfig) { q.Tenants[0].MaxSubscribers = -1 }},
		{"negative analyze sessions", func(q *QuotaConfig) { q.Tenants[0].MaxAnalyzeSessions = -1 }},
		{"negative voice calls", func(q *QuotaConfig) { q.Tenants[0].MaxVoiceCalls = -1 }},
		{"negative capture bytes", func(q *QuotaConfig) { q.Tenants[0].MaxCaptureBytes = -1 }},
		{"short window", func(q *QuotaConfig) { q.Window = 30 * time.Second }},
		{"long window", func(q *QuotaConfig) { q.Window = 25 * time.Hour }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Defaults()
			quota := quotaTestConfig()
			tc.mutate(&quota)
			cfg.Quota = quota
			if err := Validate(cfg); err == nil {
				t.Fatal("invalid quota was accepted")
			}
		})
	}
}

func TestQuotaConfigAllowsZeroWindow(t *testing.T) {
	cfg := Defaults()
	quota := quotaTestConfig()
	quota.Window = 0
	cfg.Quota = quota
	if err := Validate(cfg); err != nil {
		t.Fatalf("zero window must fall back to the built-in default: %v", err)
	}
}

func TestSampleConfigQuotaSection(t *testing.T) {
	cfg, err := Load("../configs/liveforge.yaml")
	if err != nil {
		t.Fatalf("load sample: %v", err)
	}
	if cfg.Quota.Enabled {
		t.Fatal("sample quota must stay disabled")
	}
	if cfg.Quota.Window != time.Hour {
		t.Fatalf("sample quota.window = %s, want 1h", cfg.Quota.Window)
	}
	if err := Validate(cfg); err != nil {
		t.Fatalf("sample config rejected: %v", err)
	}
}

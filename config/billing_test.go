package config

import (
	"strings"
	"testing"
	"time"
)

func enabledBillingConfig() BillingConfig {
	return BillingConfig{
		Enabled:  true,
		Currency: "USD",
		Timezone: "UTC",
		Plans: []BillingPlanConfig{{
			Name:                    "pro",
			BaseFeeMicros:           49_000_000,
			IncludedPublisherHours:  100,
			IncludedSubscriberHours: 1000,
			IncludedVoiceHours:      10,
			IncludedAnalyzeGiB:      5,
			IncludedCaptureGiB:      2,
			PublisherHourMicros:     20_000,
			SubscriberHourMicros:    1_000,
			VoiceHourMicros:         50_000,
			AnalyzeGiBMicros:        100_000,
			CaptureGiBMicros:        10_000,
		}},
		Tenants: []BillingTenantConfig{{Name: "tenant-a", Plan: "pro"}},
		Persist: BillingPersistConfig{Enabled: true, Path: "/tmp/liveforge-billing.json", Interval: 30 * time.Second},
	}
}

func TestValidateBillingConfigDisabledAllowsZeroValues(t *testing.T) {
	if err := ValidateBillingConfig(BillingConfig{}); err != nil {
		t.Fatalf("disabled billing config should be valid: %v", err)
	}
	defaults := Defaults()
	if defaults.Billing.Enabled {
		t.Fatal("defaults should keep billing disabled")
	}
	if defaults.Billing.Currency != BillingDefaultCurrency || defaults.Billing.Timezone != BillingDefaultTimezone {
		t.Fatalf("default billing currency/timezone = %q/%q", defaults.Billing.Currency, defaults.Billing.Timezone)
	}
	if defaults.Billing.Persist.Interval != BillingDefaultPersistInterval {
		t.Fatalf("default billing persist interval = %s", defaults.Billing.Persist.Interval)
	}
}

func TestValidateBillingConfigAcceptsValidPlansAndTenants(t *testing.T) {
	cfg := enabledBillingConfig()
	cfg.DefaultPlan = "pro"
	cfg.Timezone = "Asia/Shanghai"
	cfg.Currency = "CNY"
	cfg.Plans = append(cfg.Plans, BillingPlanConfig{Name: "free"})
	cfg.Tenants = append(cfg.Tenants, BillingTenantConfig{Name: "tenant-b", Plan: "free"})
	cfg.Persist.Interval = 0 // zero keeps the default
	if err := ValidateBillingConfig(cfg); err != nil {
		t.Fatalf("valid billing config rejected: %v", err)
	}
}

func TestValidateBillingConfigRejectsInvalidValues(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*BillingConfig)
		want   string
	}{
		{"capital currency", func(c *BillingConfig) { c.Currency = "usd" }, "billing.currency"},
		{"short currency", func(c *BillingConfig) { c.Currency = "US" }, "billing.currency"},
		{"digit currency", func(c *BillingConfig) { c.Currency = "U1D" }, "billing.currency"},
		{"unknown timezone", func(c *BillingConfig) { c.Timezone = "Mars/Olympus" }, "billing.timezone"},
		{"empty plans", func(c *BillingConfig) { c.Plans = nil }, "billing.plans must not be empty"},
		{"too many plans", func(c *BillingConfig) {
			plans := make([]BillingPlanConfig, BillingMaxPlans+1)
			for i := range plans {
				plans[i] = BillingPlanConfig{Name: "plan-" + strings.Repeat("x", i%3) + string(rune('a'+i%26)) + string(rune('a'+i/26))}
			}
			c.Plans = plans
		}, "billing.plans must not exceed"},
		{"blank plan name", func(c *BillingConfig) { c.Plans[0].Name = " " }, "billing.plans[0].name"},
		{"bad plan name", func(c *BillingConfig) { c.Plans[0].Name = "bad name" }, "billing.plans[0].name"},
		{"long plan name", func(c *BillingConfig) { c.Plans[0].Name = strings.Repeat("a", BillingMaxPlanNameBytes+1) }, "billing.plans[0].name"},
		{"duplicate plan name", func(c *BillingConfig) { c.Plans = append(c.Plans, BillingPlanConfig{Name: "pro"}) }, "duplicated"},
		{"negative base fee", func(c *BillingConfig) { c.Plans[0].BaseFeeMicros = -1 }, "billing.plans[0].base_fee_micros"},
		{"large base fee", func(c *BillingConfig) { c.Plans[0].BaseFeeMicros = BillingMaxMicros + 1 }, "billing.plans[0].base_fee_micros"},
		{"negative publisher rate", func(c *BillingConfig) { c.Plans[0].PublisherHourMicros = -1 }, "billing.plans[0].publisher_hour_micros"},
		{"negative subscriber rate", func(c *BillingConfig) { c.Plans[0].SubscriberHourMicros = -1 }, "billing.plans[0].subscriber_hour_micros"},
		{"negative voice rate", func(c *BillingConfig) { c.Plans[0].VoiceHourMicros = -1 }, "billing.plans[0].voice_hour_micros"},
		{"large analyze rate", func(c *BillingConfig) { c.Plans[0].AnalyzeGiBMicros = BillingMaxMicros + 1 }, "billing.plans[0].analyze_gib_micros"},
		{"negative capture rate", func(c *BillingConfig) { c.Plans[0].CaptureGiBMicros = -1 }, "billing.plans[0].capture_gib_micros"},
		{"negative included publisher hours", func(c *BillingConfig) { c.Plans[0].IncludedPublisherHours = -1 }, "billing.plans[0].included_publisher_hours"},
		{"negative included subscriber hours", func(c *BillingConfig) { c.Plans[0].IncludedSubscriberHours = -1 }, "billing.plans[0].included_subscriber_hours"},
		{"negative included voice hours", func(c *BillingConfig) { c.Plans[0].IncludedVoiceHours = -1 }, "billing.plans[0].included_voice_hours"},
		{"negative included analyze", func(c *BillingConfig) { c.Plans[0].IncludedAnalyzeGiB = -1 }, "billing.plans[0].included_analyze_gib"},
		{"negative included capture", func(c *BillingConfig) { c.Plans[0].IncludedCaptureGiB = -1 }, "billing.plans[0].included_capture_gib"},
		{"large included hours", func(c *BillingConfig) { c.Plans[0].IncludedVoiceHours = BillingMaxIncludedHours + 1 }, "billing.plans[0].included_voice_hours"},
		{"large included gib", func(c *BillingConfig) { c.Plans[0].IncludedCaptureGiB = BillingMaxIncludedGiB + 1 }, "billing.plans[0].included_capture_gib"},
		{"unknown default plan", func(c *BillingConfig) { c.DefaultPlan = "missing" }, "billing.default_plan"},
		{"too many tenants", func(c *BillingConfig) {
			tenants := make([]BillingTenantConfig, BillingMaxTenants+1)
			for i := range tenants {
				tenants[i] = BillingTenantConfig{Name: "t" + strings.Repeat("x", i%3) + string(rune('a'+i%26)) + string(rune('a'+i/26)), Plan: "pro"}
			}
			c.Tenants = tenants
		}, "billing.tenants must not exceed"},
		{"blank tenant name", func(c *BillingConfig) { c.Tenants[0].Name = " " }, "billing.tenants[0].name"},
		{"long tenant name", func(c *BillingConfig) { c.Tenants[0].Name = strings.Repeat("a", BillingMaxTenantNameBytes+1) }, "billing.tenants[0].name"},
		{"duplicate tenant name", func(c *BillingConfig) {
			c.Tenants = append(c.Tenants, BillingTenantConfig{Name: "tenant-a", Plan: "pro"})
		}, "duplicated"},
		{"blank tenant plan", func(c *BillingConfig) { c.Tenants[0].Plan = "" }, "billing.tenants[0].plan"},
		{"unknown tenant plan", func(c *BillingConfig) { c.Tenants[0].Plan = "missing" }, "billing.tenants[0].plan"},
		{"persist without path", func(c *BillingConfig) { c.Persist.Path = "" }, "billing.persist.path"},
		{"persist short interval", func(c *BillingConfig) { c.Persist.Interval = time.Millisecond }, "billing.persist.interval"},
		{"persist long interval", func(c *BillingConfig) { c.Persist.Interval = time.Hour + time.Second }, "billing.persist.interval"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := enabledBillingConfig()
			tt.mutate(&cfg)
			err := ValidateBillingConfig(cfg)
			if err == nil {
				t.Fatalf("expected error containing %q", tt.want)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tt.want)
			}
		})
	}
}

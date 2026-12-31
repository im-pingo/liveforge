package config

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Billing defaults and bounds.
const (
	BillingDefaultCurrency        = "USD"
	BillingDefaultTimezone        = "UTC"
	BillingDefaultPersistInterval = 30 * time.Second
	BillingMaxPlans               = 64
	BillingMaxTenants             = 1024
	BillingMaxPlanNameBytes       = 64
	BillingMaxTenantNameBytes     = 64
	// BillingMaxMicros caps per-period fees and unit rates: 1,000,000 currency
	// units expressed in micros.
	BillingMaxMicros = 1_000_000_000_000
	// BillingMaxIncludedHours and BillingMaxIncludedGiB cap included usage
	// allowances per period.
	BillingMaxIncludedHours = 1_000_000
	BillingMaxIncludedGiB   = 1_000_000
)

var (
	billingCurrencyPattern = regexp.MustCompile(`^[A-Z]{3}$`)
	billingPlanNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
)

// BillingConfig controls the optional billing module. The module meters tenant
// usage over calendar-month periods in Timezone and prices it with the plan
// bound to each tenant. Amounts are integer micros (1e-6 currency units) so no
// floating-point rounding is involved.
type BillingConfig struct {
	Enabled bool `yaml:"enabled"`
	// Currency is a three-letter uppercase currency code echoed in statements.
	Currency string `yaml:"currency"`
	// Timezone is an IANA time zone name defining calendar-month boundaries.
	Timezone string `yaml:"timezone"`
	// DefaultPlan prices tenants without an explicit binding in Tenants. Empty
	// leaves unbound tenants unmetered.
	DefaultPlan string                `yaml:"default_plan"`
	Plans       []BillingPlanConfig   `yaml:"plans"`
	Tenants     []BillingTenantConfig `yaml:"tenants"`
	Persist     BillingPersistConfig  `yaml:"persist"`
}

// BillingPlanConfig is a rate card. Time quantities are billed per hour and
// data quantities per GiB; Included* allowances are free within each period.
type BillingPlanConfig struct {
	Name                    string `yaml:"name"`
	BaseFeeMicros           int64  `yaml:"base_fee_micros"`
	IncludedPublisherHours  int64  `yaml:"included_publisher_hours"`
	IncludedSubscriberHours int64  `yaml:"included_subscriber_hours"`
	IncludedVoiceHours      int64  `yaml:"included_voice_hours"`
	IncludedAnalyzeGiB      int64  `yaml:"included_analyze_gib"`
	IncludedCaptureGiB      int64  `yaml:"included_capture_gib"`
	PublisherHourMicros     int64  `yaml:"publisher_hour_micros"`
	SubscriberHourMicros    int64  `yaml:"subscriber_hour_micros"`
	VoiceHourMicros         int64  `yaml:"voice_hour_micros"`
	AnalyzeGiBMicros        int64  `yaml:"analyze_gib_micros"`
	CaptureGiBMicros        int64  `yaml:"capture_gib_micros"`
}

// BillingTenantConfig binds one tenant name to a plan.
type BillingTenantConfig struct {
	Name string `yaml:"name"`
	Plan string `yaml:"plan"`
}

// BillingPersistConfig controls the billing usage state file.
type BillingPersistConfig struct {
	Enabled bool   `yaml:"enabled"`
	Path    string `yaml:"path"`
	// Interval is how often metered usage is flushed; zero keeps the default.
	Interval time.Duration `yaml:"interval"`
}

// ValidateBillingConfig validates the optional billing section. Disabled
// configurations may leave every field at its zero value.
func ValidateBillingConfig(cfg BillingConfig) error {
	if !cfg.Enabled {
		return nil
	}
	if !billingCurrencyPattern.MatchString(cfg.Currency) {
		return fmt.Errorf("billing.currency must be a three-letter uppercase currency code")
	}
	if cfg.Timezone == "" {
		return fmt.Errorf("billing.timezone must not be empty")
	}
	if _, err := time.LoadLocation(cfg.Timezone); err != nil {
		return fmt.Errorf("billing.timezone must be a valid IANA time zone: %w", err)
	}
	if len(cfg.Plans) == 0 {
		return fmt.Errorf("billing.plans must not be empty when billing is enabled")
	}
	if len(cfg.Plans) > BillingMaxPlans {
		return fmt.Errorf("billing.plans must not exceed %d entries", BillingMaxPlans)
	}
	plans := make(map[string]int, len(cfg.Plans))
	for i, plan := range cfg.Plans {
		prefix := fmt.Sprintf("billing.plans[%d]", i)
		if !billingPlanNamePattern.MatchString(plan.Name) {
			return fmt.Errorf("%s.name must match %s", prefix, billingPlanNamePattern.String())
		}
		if prev, ok := plans[plan.Name]; ok {
			return fmt.Errorf("%s.name %q is duplicated (also billing.plans[%d])", prefix, plan.Name, prev)
		}
		plans[plan.Name] = i
		if err := validateBillingPlanAmounts(prefix, plan); err != nil {
			return err
		}
	}
	if cfg.DefaultPlan != "" {
		if _, ok := plans[cfg.DefaultPlan]; !ok {
			return fmt.Errorf("billing.default_plan %q does not match any plan", cfg.DefaultPlan)
		}
	}
	if len(cfg.Tenants) > BillingMaxTenants {
		return fmt.Errorf("billing.tenants must not exceed %d entries", BillingMaxTenants)
	}
	seen := make(map[string]int, len(cfg.Tenants))
	for i, tenant := range cfg.Tenants {
		prefix := fmt.Sprintf("billing.tenants[%d]", i)
		name := strings.TrimSpace(tenant.Name)
		if name == "" {
			return fmt.Errorf("%s.name must not be empty", prefix)
		}
		if name != tenant.Name {
			return fmt.Errorf("%s.name must not contain surrounding whitespace", prefix)
		}
		if len(name) > BillingMaxTenantNameBytes {
			return fmt.Errorf("%s.name must be at most %d bytes", prefix, BillingMaxTenantNameBytes)
		}
		if prev, ok := seen[name]; ok {
			return fmt.Errorf("%s.name %q is duplicated (also billing.tenants[%d])", prefix, name, prev)
		}
		seen[name] = i
		if tenant.Plan == "" {
			return fmt.Errorf("%s.plan must not be empty", prefix)
		}
		if _, ok := plans[tenant.Plan]; !ok {
			return fmt.Errorf("%s.plan %q does not match any plan", prefix, tenant.Plan)
		}
	}
	return validateBillingPersistConfig(cfg.Persist)
}

func validateBillingPlanAmounts(prefix string, plan BillingPlanConfig) error {
	amounts := []struct {
		field string
		value int64
		max   int64
	}{
		{"base_fee_micros", plan.BaseFeeMicros, BillingMaxMicros},
		{"publisher_hour_micros", plan.PublisherHourMicros, BillingMaxMicros},
		{"subscriber_hour_micros", plan.SubscriberHourMicros, BillingMaxMicros},
		{"voice_hour_micros", plan.VoiceHourMicros, BillingMaxMicros},
		{"analyze_gib_micros", plan.AnalyzeGiBMicros, BillingMaxMicros},
		{"capture_gib_micros", plan.CaptureGiBMicros, BillingMaxMicros},
		{"included_publisher_hours", plan.IncludedPublisherHours, BillingMaxIncludedHours},
		{"included_subscriber_hours", plan.IncludedSubscriberHours, BillingMaxIncludedHours},
		{"included_voice_hours", plan.IncludedVoiceHours, BillingMaxIncludedHours},
		{"included_analyze_gib", plan.IncludedAnalyzeGiB, BillingMaxIncludedGiB},
		{"included_capture_gib", plan.IncludedCaptureGiB, BillingMaxIncludedGiB},
	}
	for _, amount := range amounts {
		if amount.value < 0 || amount.value > amount.max {
			return fmt.Errorf("%s.%s must be between 0 and %d", prefix, amount.field, amount.max)
		}
	}
	return nil
}

func validateBillingPersistConfig(cfg BillingPersistConfig) error {
	if cfg.Path != "" {
		if err := validateStateFilePath("billing.persist.path", cfg.Path); err != nil {
			return err
		}
	}
	if cfg.Enabled && strings.TrimSpace(cfg.Path) == "" {
		return fmt.Errorf("billing.persist.path must be set when billing.persist.enabled is true")
	}
	if cfg.Interval != 0 && (cfg.Interval < time.Second || cfg.Interval > time.Hour) {
		return fmt.Errorf("billing.persist.interval must be between 1s and 1h")
	}
	return nil
}

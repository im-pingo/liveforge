package core

import "time"

// BillingUsage is metered tenant usage for one billing period. Durations are
// whole seconds and data quantities are bytes.
type BillingUsage struct {
	PublisherSeconds  int64 `json:"publisher_seconds"`
	SubscriberSeconds int64 `json:"subscriber_seconds"`
	VoiceSeconds      int64 `json:"voice_seconds"`
	AnalyzeBytes      int64 `json:"analyze_bytes"`
	CaptureBytes      int64 `json:"capture_bytes"`
}

// BillingCharge is the itemized charge of one metered metric. Quantity and
// Included are in the metric's underlying unit (seconds for time metrics,
// bytes for data metrics) and Billable is the part above Included.
type BillingCharge struct {
	Quantity int64 `json:"quantity"`
	Included int64 `json:"included"`
	Billable int64 `json:"billable"`
	Micros   int64 `json:"micros"`
}

// BillingCharges itemizes a tenant's usage charges for one period. The base
// fee is reported separately as BillingStatement.BaseFeeMicros.
type BillingCharges struct {
	PublisherHours  BillingCharge `json:"publisher_hours"`
	SubscriberHours BillingCharge `json:"subscriber_hours"`
	VoiceHours      BillingCharge `json:"voice_hours"`
	AnalyzeGiB      BillingCharge `json:"analyze_gib"`
	CaptureGiB      BillingCharge `json:"capture_gib"`
}

// BillingStatement is one tenant's statement for one billing period, priced
// with the plan currently bound to the tenant. Amounts are whole micros
// (1e-6 currency units); each metric charge is rounded down.
type BillingStatement struct {
	Tenant        string         `json:"tenant"`
	Plan          string         `json:"plan"`
	BaseFeeMicros int64          `json:"base_fee_micros"`
	Usage         BillingUsage   `json:"usage"`
	Charges       BillingCharges `json:"charges"`
	UsageMicros   int64          `json:"usage_micros"`
	TotalMicros   int64          `json:"total_micros"`
}

// BillingTotals sums the statements of one billing period.
type BillingTotals struct {
	BaseFeeMicros int64 `json:"base_fee_micros"`
	UsageMicros   int64 `json:"usage_micros"`
	TotalMicros   int64 `json:"total_micros"`
}

// BillingPeriodView is the /api/v1/billing/usage response: one billing
// period's statements and their totals.
type BillingPeriodView struct {
	Enabled    bool               `json:"enabled"`
	Currency   string             `json:"currency"`
	Timezone   string             `json:"timezone"`
	Period     string             `json:"period"`
	Start      time.Time          `json:"start"`
	End        time.Time          `json:"end"`
	Current    bool               `json:"current"`
	Statements []BillingStatement `json:"statements"`
	Totals     BillingTotals      `json:"totals"`
}

// BillingPlan mirrors a configured rate card. Amounts are micros (1e-6 of the
// configured currency). Time allowances and rates are per hour, data ones per
// GiB.
type BillingPlan struct {
	Name                    string `json:"name"`
	BaseFeeMicros           int64  `json:"base_fee_micros"`
	IncludedPublisherHours  int64  `json:"included_publisher_hours"`
	IncludedSubscriberHours int64  `json:"included_subscriber_hours"`
	IncludedVoiceHours      int64  `json:"included_voice_hours"`
	IncludedAnalyzeGiB      int64  `json:"included_analyze_gib"`
	IncludedCaptureGiB      int64  `json:"included_capture_gib"`
	PublisherHourMicros     int64  `json:"publisher_hour_micros"`
	SubscriberHourMicros    int64  `json:"subscriber_hour_micros"`
	VoiceHourMicros         int64  `json:"voice_hour_micros"`
	AnalyzeGiBMicros        int64  `json:"analyze_gib_micros"`
	CaptureGiBMicros        int64  `json:"capture_gib_micros"`
}

// BillingTenantBinding binds a tenant to a plan.
type BillingTenantBinding struct {
	Tenant string `json:"tenant"`
	Plan   string `json:"plan"`
}

// BillingPersistStatus reports whether billing usage is being written to the
// configured state file.
type BillingPersistStatus struct {
	Enabled     bool       `json:"enabled"`
	Healthy     bool       `json:"healthy"`
	LastSavedAt *time.Time `json:"last_saved_at,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
}

// BillingStatus is the bounded operator view of the billing module.
type BillingStatus struct {
	Enabled        bool                   `json:"enabled"`
	Currency       string                 `json:"currency"`
	Timezone       string                 `json:"timezone"`
	DefaultPlan    string                 `json:"default_plan,omitempty"`
	CurrentPeriod  string                 `json:"current_period"`
	PeriodStart    time.Time              `json:"period_start"`
	PeriodEnd      time.Time              `json:"period_end"`
	Plans          []BillingPlan          `json:"plans"`
	Tenants        []BillingTenantBinding `json:"tenants"`
	HistoryPeriods []string               `json:"history_periods"`
	HistoryLimit   int                    `json:"history_limit"`
	Persist        *BillingPersistStatus  `json:"persist,omitempty"`
}

// BillingSummary is the billing slice embedded in a tenant summary.
type BillingSummary struct {
	Currency      string       `json:"currency"`
	Period        string       `json:"period"`
	Plan          string       `json:"plan"`
	Usage         BillingUsage `json:"usage"`
	BaseFeeMicros int64        `json:"base_fee_micros"`
	UsageMicros   int64        `json:"usage_micros"`
	TotalMicros   int64        `json:"total_micros"`
}

// BillingReader exposes per-tenant billing summaries to the management plane
// without importing the billing module.
type BillingReader interface {
	BillingTenantSummary(tenant string) (BillingSummary, bool)
}

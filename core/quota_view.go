package core

// QuotaSnapshot is the bounded management view of tenant quotas: configured
// limits, live admissions, rolling cost metrics, and lifetime counters.
type QuotaSnapshot struct {
	Enabled bool                `json:"enabled"`
	Window  string              `json:"window"`
	Tenants []QuotaTenantStatus `json:"tenants"`
	Totals  QuotaTotals         `json:"totals"`
}

// QuotaTenantStatus is one tenant's limits, live usage, and counters.
type QuotaTenantStatus struct {
	Name          string         `json:"name"`
	StreamPattern string         `json:"stream_pattern"`
	Limits        QuotaLimits    `json:"limits"`
	Usage         QuotaUsage     `json:"usage"`
	Counters      QuotaCounters  `json:"counters"`
}

// QuotaLimits mirrors the configured tenant limits. Zero is unlimited.
type QuotaLimits struct {
	MaxPublishers      int   `json:"max_publishers"`
	MaxSubscribers     int   `json:"max_subscribers"`
	MaxAnalyzeSessions int   `json:"max_analyze_sessions"`
	MaxVoiceCalls      int   `json:"max_voice_calls"`
	MaxCaptureBytes    int64 `json:"max_capture_bytes"`
}

// QuotaUsage is the live admission count plus rolling-window cost metrics.
type QuotaUsage struct {
	Publishers      int   `json:"publishers"`
	Subscribers     int   `json:"subscribers"`
	AnalyzeSessions int   `json:"analyze_sessions"`
	VoiceCalls      int   `json:"voice_calls"`
	CaptureBytes    int64 `json:"capture_bytes"`
	AnalyzeBytes    int64 `json:"analyze_bytes"`
	VoiceSeconds    int64 `json:"voice_seconds"`
}

// QuotaCounters reports lifetime admissions and rejections for one tenant.
type QuotaCounters struct {
	AdmittedPublishers  uint64 `json:"admitted_publishers"`
	AdmittedSubscribers uint64 `json:"admitted_subscribers"`
	RejectedPublishers  uint64 `json:"rejected_publishers"`
	RejectedSubscribers uint64 `json:"rejected_subscribers"`
	RejectedAnalyze     uint64 `json:"rejected_analyze"`
	RejectedVoice       uint64 `json:"rejected_voice"`
	RejectedCapture     uint64 `json:"rejected_capture"`
}

// QuotaTotals sums lifetime counters across tenants.
type QuotaTotals struct {
	AdmittedPublishers  uint64 `json:"admitted_publishers"`
	AdmittedSubscribers uint64 `json:"admitted_subscribers"`
	RejectedPublishers  uint64 `json:"rejected_publishers"`
	RejectedSubscribers uint64 `json:"rejected_subscribers"`
	RejectedAnalyze     uint64 `json:"rejected_analyze"`
	RejectedVoice       uint64 `json:"rejected_voice"`
	RejectedCapture     uint64 `json:"rejected_capture"`
}

// QuotaStatusReader exposes tenant quota status to the management plane
// without importing the quota module.
type QuotaStatusReader interface {
	QuotaStatus() QuotaSnapshot
}

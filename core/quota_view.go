package core

import "time"

// QuotaSnapshot is the bounded management view of tenant quotas: configured
// limits, live admissions, rolling cost metrics, and lifetime counters.
type QuotaSnapshot struct {
	Enabled bool                `json:"enabled"`
	Window  string              `json:"window"`
	Scope   string              `json:"scope"`
	Tenants []QuotaTenantStatus `json:"tenants"`
	Totals  QuotaTotals         `json:"totals"`
	// Peers reports the freshness of each cluster peer's usage report. It is
	// present when cluster.peers is enabled.
	Peers []ClusterPeerStatus `json:"peers,omitempty"`
	// Persist reports the quota state file writer. It is present when quota
	// persistence is active.
	Persist *QuotaPersistStatus `json:"persist,omitempty"`
}

// QuotaPersistStatus reports whether quota counters and rolling-window usage
// are being written to the configured state file.
type QuotaPersistStatus struct {
	Enabled     bool       `json:"enabled"`
	Healthy     bool       `json:"healthy"`
	LastSavedAt *time.Time `json:"last_saved_at,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
}

// QuotaTenantStatus is one tenant's limits, live usage, and counters.
type QuotaTenantStatus struct {
	Name          string        `json:"name"`
	StreamPattern string        `json:"stream_pattern"`
	Limits        QuotaLimits   `json:"limits"`
	Usage         QuotaUsage    `json:"usage"`
	Counters      QuotaCounters `json:"counters"`
	// ClusterUsage is local usage plus the last fresh usage reported by every
	// cluster peer. It is present when cluster.peers is enabled; enforcement
	// uses it only when quota.scope is cluster.
	ClusterUsage *QuotaUsage `json:"cluster_usage,omitempty"`
}

// QuotaLimits mirrors the configured tenant limits. Zero is unlimited.
type QuotaLimits struct {
	MaxPublishers           int   `json:"max_publishers"`
	MaxSubscribers          int   `json:"max_subscribers"`
	MaxAnalyzeSessions      int   `json:"max_analyze_sessions"`
	MaxVoiceCalls           int   `json:"max_voice_calls"`
	MaxCaptureBytes         int64 `json:"max_capture_bytes"`
	MaxRestreamDestinations int   `json:"max_restream_destinations"`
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
	RejectedRestream    uint64 `json:"rejected_restream"`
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
	RejectedRestream    uint64 `json:"rejected_restream"`
}

// QuotaStatusReader exposes tenant quota status to the management plane
// without importing the quota module.
type QuotaStatusReader interface {
	QuotaStatus() QuotaSnapshot
}

// DefaultTenantName labels streams and QoE metrics that do not match any
// configured quota tenant.
const DefaultTenantName = "default"

// TenantResolver maps a stream key to the quota tenant that owns it. Modules
// that implement it let observability label per-tenant series without
// importing the quota module.
type TenantResolver interface {
	TenantForStream(streamKey string) string
}

// StreamTenant returns the quota tenant name owning streamKey, or
// DefaultTenantName when quota is unavailable or no tenant matches.
func (s *Server) StreamTenant(streamKey string) string {
	if m := s.ModuleByName("quota"); m != nil {
		if resolver, ok := m.(TenantResolver); ok {
			if name := resolver.TenantForStream(streamKey); name != "" {
				return name
			}
		}
	}
	return DefaultTenantName
}

package quota

// Status is the bounded operator view of tenant quotas. Limits echo the
// configured values; usage reflects live admissions and the rolling window.
type Status struct {
	Enabled bool           `json:"enabled"`
	Window  string         `json:"window"`
	Tenants []TenantStatus `json:"tenants"`
	Totals  TotalsStatus   `json:"totals"`
}

// TenantStatus is one tenant's limits, live usage, and lifetime counters.
type TenantStatus struct {
	Name          string        `json:"name"`
	StreamPattern string        `json:"stream_pattern"`
	Limits        LimitsStatus  `json:"limits"`
	Usage         UsageStatus   `json:"usage"`
	Counters      CounterStatus `json:"counters"`
}

// LimitsStatus mirrors the configured tenant limits.
type LimitsStatus struct {
	MaxPublishers      int   `json:"max_publishers"`
	MaxSubscribers     int   `json:"max_subscribers"`
	MaxAnalyzeSessions int   `json:"max_analyze_sessions"`
	MaxVoiceCalls      int   `json:"max_voice_calls"`
	MaxCaptureBytes    int64 `json:"max_capture_bytes"`
}

// UsageStatus is the live admission count plus cost metrics over the rolling
// window. Analyzer bytes, capture bytes, and voice seconds reset as buckets
// expire; the other counts are instantaneous.
type UsageStatus struct {
	Publishers      int   `json:"publishers"`
	Subscribers     int   `json:"subscribers"`
	AnalyzeSessions int   `json:"analyze_sessions"`
	VoiceCalls      int   `json:"voice_calls"`
	CaptureBytes    int64 `json:"capture_bytes"`
	AnalyzeBytes    int64 `json:"analyze_bytes"`
	VoiceSeconds    int64 `json:"voice_seconds"`
}

// CounterStatus reports lifetime admissions and rejections for a tenant.
type CounterStatus struct {
	AdmittedPublishers  uint64 `json:"admitted_publishers"`
	AdmittedSubscribers uint64 `json:"admitted_subscribers"`
	RejectedPublishers  uint64 `json:"rejected_publishers"`
	RejectedSubscribers uint64 `json:"rejected_subscribers"`
	RejectedAnalyze     uint64 `json:"rejected_analyze"`
	RejectedVoice       uint64 `json:"rejected_voice"`
	RejectedCapture     uint64 `json:"rejected_capture"`
}

// TotalsStatus sums lifetime counters across tenants.
type TotalsStatus struct {
	AdmittedPublishers  uint64 `json:"admitted_publishers"`
	AdmittedSubscribers uint64 `json:"admitted_subscribers"`
	RejectedPublishers  uint64 `json:"rejected_publishers"`
	RejectedSubscribers uint64 `json:"rejected_subscribers"`
	RejectedAnalyze     uint64 `json:"rejected_analyze"`
	RejectedVoice       uint64 `json:"rejected_voice"`
	RejectedCapture     uint64 `json:"rejected_capture"`
}

func (m *Module) status() Status {
	cfg := m.cfg.Load()
	st := Status{Window: m.window().String()}
	if cfg != nil {
		st.Enabled = cfg.Enabled
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	st.Tenants = make([]TenantStatus, 0, len(m.tenants.tenants))
	for _, tenant := range m.tenants.tenants {
		state := m.states[tenant.limits.Name]
		if state == nil {
			continue
		}
		captureBytes, analyzeBytes, voiceSeconds := state.window.totals(now)
		counters := CounterStatus{
			AdmittedPublishers:  state.admittedPublishers,
			AdmittedSubscribers: state.admittedSubscribers,
			RejectedPublishers:  state.rejectedPublishers,
			RejectedSubscribers: state.rejectedSubscribers,
			RejectedAnalyze:     state.rejectedAnalyze,
			RejectedVoice:       state.rejectedVoice,
			RejectedCapture:     state.rejectedCapture,
		}
		st.Tenants = append(st.Tenants, TenantStatus{
			Name:          tenant.limits.Name,
			StreamPattern: tenant.limits.StreamPattern,
			Limits: LimitsStatus{
				MaxPublishers:      tenant.limits.MaxPublishers,
				MaxSubscribers:     tenant.limits.MaxSubscribers,
				MaxAnalyzeSessions: tenant.limits.MaxAnalyzeSessions,
				MaxVoiceCalls:      tenant.limits.MaxVoiceCalls,
				MaxCaptureBytes:    tenant.limits.MaxCaptureBytes,
			},
			Usage: UsageStatus{
				Publishers:      state.publishers,
				Subscribers:     state.subscribers,
				AnalyzeSessions: state.analyzeSessions,
				VoiceCalls:      state.voiceCalls,
				CaptureBytes:    captureBytes,
				AnalyzeBytes:    analyzeBytes,
				VoiceSeconds:    voiceSeconds,
			},
			Counters: counters,
		})
		st.Totals.AdmittedPublishers += counters.AdmittedPublishers
		st.Totals.AdmittedSubscribers += counters.AdmittedSubscribers
		st.Totals.RejectedPublishers += counters.RejectedPublishers
		st.Totals.RejectedSubscribers += counters.RejectedSubscribers
		st.Totals.RejectedAnalyze += counters.RejectedAnalyze
		st.Totals.RejectedVoice += counters.RejectedVoice
		st.Totals.RejectedCapture += counters.RejectedCapture
	}
	return st
}

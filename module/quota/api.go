package quota

import "github.com/im-pingo/liveforge/core"

// Status is the bounded operator view of tenant quotas. Limits echo the
// configured values; usage reflects live admissions and the rolling window.
type Status = core.QuotaSnapshot

// TenantStatus is one tenant's limits, live usage, and lifetime counters.
type TenantStatus = core.QuotaTenantStatus

// LimitsStatus mirrors the configured tenant limits.
type LimitsStatus = core.QuotaLimits

// UsageStatus is the live admission count plus cost metrics over the rolling
// window. Analyzer bytes, capture bytes, and voice seconds reset as buckets
// expire; the other counts are instantaneous.
type UsageStatus = core.QuotaUsage

// CounterStatus reports lifetime admissions and rejections for a tenant.
type CounterStatus = core.QuotaCounters

// TotalsStatus sums lifetime counters across tenants.
type TotalsStatus = core.QuotaTotals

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

// QuotaStatus implements core.QuotaStatusReader for the management plane.
func (m *Module) QuotaStatus() core.QuotaSnapshot {
	return m.status()
}

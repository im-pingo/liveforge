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

// PersistStatus reports whether quota usage is being written to the state file.
type PersistStatus = core.QuotaPersistStatus

func (m *Module) status() Status {
	cfg := m.cfg.Load()
	st := Status{Window: m.window().String(), Scope: m.scope(), Persist: m.persistStatus()}
	if cfg != nil {
		st.Enabled = cfg.Enabled
	}
	// Resolve peer usage before taking m.mu: the cluster module has its own
	// lock and must never be called while quota state is locked.
	var peers core.ClusterQuotaSource
	if st.Enabled {
		peers = m.peerSource()
	}
	var peerUsage map[string]core.QuotaUsage
	if peers != nil {
		st.Peers = peers.PeerSyncStatus()
		peerUsage = make(map[string]core.QuotaUsage)
		for _, name := range m.tenantNames() {
			peerUsage[name] = peers.PeerTenantUsage(name)
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.pruneReservationsLocked(now)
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
			RejectedRestream:    state.rejectedRestream,
		}
		st.Tenants = append(st.Tenants, TenantStatus{
			Name:          tenant.limits.Name,
			StreamPattern: tenant.limits.StreamPattern,
			Limits: LimitsStatus{
				MaxPublishers:           tenant.limits.MaxPublishers,
				MaxSubscribers:          tenant.limits.MaxSubscribers,
				MaxAnalyzeSessions:      tenant.limits.MaxAnalyzeSessions,
				MaxVoiceCalls:           tenant.limits.MaxVoiceCalls,
				MaxCaptureBytes:         tenant.limits.MaxCaptureBytes,
				MaxRestreamDestinations: tenant.limits.MaxRestreamDestinations,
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
			Counters:     counters,
			ClusterUsage: clusterUsage(peerUsage, tenant.limits.Name, state, captureBytes, analyzeBytes, voiceSeconds),
		})
		st.Totals.AdmittedPublishers += counters.AdmittedPublishers
		st.Totals.AdmittedSubscribers += counters.AdmittedSubscribers
		st.Totals.RejectedPublishers += counters.RejectedPublishers
		st.Totals.RejectedSubscribers += counters.RejectedSubscribers
		st.Totals.RejectedAnalyze += counters.RejectedAnalyze
		st.Totals.RejectedVoice += counters.RejectedVoice
		st.Totals.RejectedCapture += counters.RejectedCapture
		st.Totals.RejectedRestream += counters.RejectedRestream
	}
	return st
}

func (m *Module) persistStatus() *core.QuotaPersistStatus {
	if m.persist == nil {
		return nil
	}
	return m.persist.status()
}

// QuotaStatus implements core.QuotaStatusReader for the management plane.
func (m *Module) QuotaStatus() core.QuotaSnapshot {
	return m.status()
}

// LocalQuotaUsage implements core.QuotaUsageReporter. It reports only this
// node's usage so peers never double count each other's reports.
func (m *Module) LocalQuotaUsage() []core.QuotaTenantUsage {
	if !m.enabled() {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	usage := make([]core.QuotaTenantUsage, 0, len(m.tenants.tenants))
	for _, tenant := range m.tenants.tenants {
		state := m.states[tenant.limits.Name]
		if state == nil {
			continue
		}
		captureBytes, analyzeBytes, voiceSeconds := state.window.totals(now)
		usage = append(usage, core.QuotaTenantUsage{
			Name: tenant.limits.Name,
			Usage: core.QuotaUsage{
				Publishers:      state.publishers,
				Subscribers:     state.subscribers,
				AnalyzeSessions: state.analyzeSessions,
				VoiceCalls:      state.voiceCalls,
				CaptureBytes:    captureBytes,
				AnalyzeBytes:    analyzeBytes,
				VoiceSeconds:    voiceSeconds,
			},
		})
	}
	return usage
}

func (m *Module) tenantNames() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	names := make([]string, 0, len(m.tenants.tenants))
	for _, tenant := range m.tenants.tenants {
		names = append(names, tenant.limits.Name)
	}
	return names
}

// clusterUsage adds peers' last fresh usage to local usage. It returns nil when
// cluster peer exchange is disabled.
func clusterUsage(peerUsage map[string]core.QuotaUsage, name string, state *tenantState, captureBytes, analyzeBytes, voiceSeconds int64) *core.QuotaUsage {
	if peerUsage == nil {
		return nil
	}
	peer := peerUsage[name]
	return &core.QuotaUsage{
		Publishers:      state.publishers + peer.Publishers,
		Subscribers:     state.subscribers + peer.Subscribers,
		AnalyzeSessions: state.analyzeSessions + peer.AnalyzeSessions,
		VoiceCalls:      state.voiceCalls + peer.VoiceCalls,
		CaptureBytes:    captureBytes + peer.CaptureBytes,
		AnalyzeBytes:    analyzeBytes + peer.AnalyzeBytes,
		VoiceSeconds:    voiceSeconds + peer.VoiceSeconds,
	}
}

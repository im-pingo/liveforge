// Package billing accounts publisher, subscriber, voice AI, analysis, and
// capture usage per tenant over calendar-month billing periods and prices it
// against a configured rate card. It is an optional module: the core server
// only broadcasts usage events, and the API module exposes the billing
// read endpoints and tenant summaries through the core view types.
package billing

import (
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

const (
	apiPrefix                = "/api/v1/billing"
	periodLayout             = "2006-01"
	secondsPerHour           = 3600
	bytesPerGiB              = int64(1) << 30
	billingMaxHistoryPeriods = 12
)

// Compile-time interface checks.
var (
	_ core.Module              = (*Module)(nil)
	_ core.StreamUsageObserver = (*Module)(nil)
	_ core.UsageRecorder       = (*Module)(nil)
	_ core.Reloadable          = (*Module)(nil)
	_ core.BillingReader       = (*Module)(nil)
)

// publisherTrack records which tenant a tracked publisher is billed to at
// attach time. Tenant changes on reload re-resolve it from the stream key.
type publisherTrack struct {
	streamKey string
	tenant    string
}

// tenantMeter holds a tenant's accrued usage for the current period plus the
// live attachment counts driving time-based accrual.
type tenantMeter struct {
	usage       core.BillingUsage
	livePub     int
	liveSub     int
	lastAccrued time.Time
}

// Module meters tenant usage and serves billing views. Plans and tenant
// bindings reload live; enabled, currency, timezone, and persistence settings
// are fixed at startup.
type Module struct {
	server *core.Server
	cfg    atomic.Pointer[config.BillingConfig]
	loc    *time.Location
	tz     string

	mu           sync.Mutex
	plans        map[string]config.BillingPlanConfig
	bindings     map[string]string
	period       string
	periodStart  time.Time
	periodEnd    time.Time
	meters       map[string]*tenantMeter
	history      map[string]map[string]core.BillingUsage
	historyOrder []string
	publishers   map[string]publisherTrack
	subscribers  map[string]map[string]int

	persist        *billingPersister
	removeObserver func()
	now            func() time.Time
}

// NewModule returns a billing module. Callers register it after the quota
// module so quota tenant changes are applied before billing reconciles.
func NewModule() *Module {
	return &Module{now: time.Now}
}

func (m *Module) Name() string                   { return "billing" }
func (m *Module) Hooks() []core.HookRegistration { return nil }

// Init configures the module, restores persisted state, starts the flush
// ticker, registers the read endpoints, and starts observing stream usage.
func (m *Module) Init(s *core.Server) error {
	m.server = s
	cfg := s.Config().Billing
	m.cfg.Store(&cfg)

	tz := cfg.Timezone
	if strings.TrimSpace(tz) == "" {
		tz = config.BillingDefaultTimezone
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		if cfg.Enabled {
			return fmt.Errorf("billing: load timezone %q: %w", tz, err)
		}
		tz = config.BillingDefaultTimezone
		loc = time.UTC
	}
	m.tz = tz
	m.loc = loc

	m.mu.Lock()
	m.rebuildLocked(cfg)
	m.initPeriodLocked(m.now())
	m.mu.Unlock()

	if cfg.Enabled && cfg.Persist.Enabled {
		if err := m.startPersist(cfg); err != nil {
			return err
		}
	}
	registerAPI(s, m)
	if cfg.Enabled {
		m.removeObserver = s.StreamHub().AddUsageObserver(m)
		slog.Info("billing enabled", "module", "billing", "currency", effectiveCurrency(cfg.Currency), "timezone", tz, "plans", len(cfg.Plans))
	} else {
		slog.Info("billing disabled", "module", "billing")
	}
	return nil
}

// OnReload applies plan and tenant binding changes and reconciles live
// attachments against the new tenant mapping and rate card. Enabled, currency,
// timezone, and persistence settings keep their startup values.
func (m *Module) OnReload(s *core.Server) error {
	next := s.Config().Billing
	current := m.cfg.Load()
	merged := next
	if current != nil {
		merged.Enabled = current.Enabled
		merged.Currency = current.Currency
		merged.Timezone = current.Timezone
		merged.Persist = current.Persist
	}
	m.cfg.Store(&merged)

	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if merged.Enabled {
		m.accrueLocked(now)
	}
	m.rebuildLocked(merged)
	if merged.Enabled {
		m.reconcileLiveLocked(now)
	}
	return nil
}

// Close stops observing usage and flushes the final persisted state.
func (m *Module) Close() error {
	if m.removeObserver != nil {
		m.removeObserver()
		m.removeObserver = nil
	}
	if m.persist != nil {
		return m.persist.close(m)
	}
	return nil
}

func (m *Module) enabled() bool {
	cfg := m.cfg.Load()
	return cfg != nil && cfg.Enabled
}

func effectiveCurrency(currency string) string {
	if strings.TrimSpace(currency) == "" {
		return config.BillingDefaultCurrency
	}
	return currency
}

func (m *Module) rebuildLocked(cfg config.BillingConfig) {
	plans := make(map[string]config.BillingPlanConfig, len(cfg.Plans))
	for _, plan := range cfg.Plans {
		plans[plan.Name] = plan
	}
	m.plans = plans
	bindings := make(map[string]string, len(cfg.Tenants))
	for _, binding := range cfg.Tenants {
		bindings[binding.Name] = binding.Plan
	}
	m.bindings = bindings
	if m.meters == nil {
		m.meters = make(map[string]*tenantMeter)
	}
	if m.history == nil {
		m.history = make(map[string]map[string]core.BillingUsage)
	}
	if m.publishers == nil {
		m.publishers = make(map[string]publisherTrack)
	}
	if m.subscribers == nil {
		m.subscribers = make(map[string]map[string]int)
	}
}

func (m *Module) initPeriodLocked(now time.Time) {
	local := now.In(m.loc)
	m.periodStart = time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, m.loc)
	m.periodEnd = m.periodStart.AddDate(0, 1, 0)
	m.period = m.periodStart.Format(periodLayout)
}

// planForLocked resolves the effective plan for a tenant: its explicit
// binding, otherwise the default plan. ok is false when no plan applies.
func (m *Module) planForLocked(tenant string) (string, config.BillingPlanConfig, bool) {
	cfg := m.cfg.Load()
	if cfg == nil {
		return "", config.BillingPlanConfig{}, false
	}
	name := m.bindings[tenant]
	if name == "" {
		name = cfg.DefaultPlan
	}
	if name == "" {
		return "", config.BillingPlanConfig{}, false
	}
	plan, ok := m.plans[name]
	if !ok {
		return "", config.BillingPlanConfig{}, false
	}
	return name, plan, true
}

func (m *Module) meterLocked(tenant string) *tenantMeter {
	meter := m.meters[tenant]
	if meter == nil {
		meter = &tenantMeter{}
		m.meters[tenant] = meter
	}
	return meter
}

// tenantOf resolves the tenant owning streamKey through the quota module, or
// the default tenant when quota does not claim the stream.
func (m *Module) tenantOf(streamKey string) string {
	if m.server == nil {
		return core.DefaultTenantName
	}
	return m.server.StreamTenant(streamKey)
}

// accrueLocked advances time-based usage for every live meter up to now,
// closing and rolling the billing period at each crossed boundary.
func (m *Module) accrueLocked(now time.Time) {
	for !now.Before(m.periodEnd) {
		for _, meter := range m.meters {
			if meter.livePub > 0 || meter.liveSub > 0 {
				accrueMeter(meter, m.periodEnd)
			}
		}
		m.finalizePeriodLocked()
	}
	for _, meter := range m.meters {
		if meter.livePub > 0 || meter.liveSub > 0 {
			accrueMeter(meter, now)
		}
	}
}

// accrueMeter adds whole seconds elapsed since the meter's last accrual point,
// keeping sub-second remainders for the next call.
func accrueMeter(meter *tenantMeter, until time.Time) {
	if meter.lastAccrued.IsZero() || !until.After(meter.lastAccrued) {
		return
	}
	seconds := int64(until.Sub(meter.lastAccrued) / time.Second)
	if seconds <= 0 {
		return
	}
	meter.lastAccrued = meter.lastAccrued.Add(time.Duration(seconds) * time.Second)
	if meter.livePub > 0 {
		meter.usage.PublisherSeconds = saturatingAdd(meter.usage.PublisherSeconds, saturatingMul(int64(meter.livePub), seconds))
	}
	if meter.liveSub > 0 {
		meter.usage.SubscriberSeconds = saturatingAdd(meter.usage.SubscriberSeconds, saturatingMul(int64(meter.liveSub), seconds))
	}
}

// finalizePeriodLocked records the closing period's usage into history,
// resets current usage, and advances to the next calendar period.
func (m *Module) finalizePeriodLocked() {
	recorded := make(map[string]core.BillingUsage)
	for tenant, meter := range m.meters {
		if meter.usage != (core.BillingUsage{}) {
			recorded[tenant] = meter.usage
		}
	}
	if len(recorded) > 0 {
		m.storeHistoryLocked(m.period, recorded)
	}
	for _, meter := range m.meters {
		meter.usage = core.BillingUsage{}
	}
	next := m.periodEnd
	m.periodStart = next
	m.periodEnd = next.AddDate(0, 1, 0)
	m.period = next.Format(periodLayout)
	for _, meter := range m.meters {
		if meter.livePub > 0 || meter.liveSub > 0 {
			meter.lastAccrued = m.periodStart
		} else {
			meter.lastAccrued = time.Time{}
		}
	}
}

func (m *Module) storeHistoryLocked(period string, usage map[string]core.BillingUsage) {
	m.history[period] = usage
	m.trimHistoryLocked()
}

// trimHistoryLocked keeps the newest billingMaxHistoryPeriods closed periods
// and refreshes the sorted history order.
func (m *Module) trimHistoryLocked() {
	periods := make([]string, 0, len(m.history))
	for period := range m.history {
		periods = append(periods, period)
	}
	sort.Strings(periods)
	if len(periods) > billingMaxHistoryPeriods {
		for _, period := range periods[:len(periods)-billingMaxHistoryPeriods] {
			delete(m.history, period)
		}
		periods = periods[len(periods)-billingMaxHistoryPeriods:]
	}
	m.historyOrder = periods
}

// reconcileLiveLocked recomputes live meter counts for tracked publishers and
// subscribers after a reload changed plans, bindings, or tenant mappings.
func (m *Module) reconcileLiveLocked(now time.Time) {
	for _, meter := range m.meters {
		meter.livePub = 0
		meter.liveSub = 0
		meter.lastAccrued = time.Time{}
	}
	resume := func(meter *tenantMeter) {
		if meter.livePub == 0 && meter.liveSub == 0 {
			meter.lastAccrued = now
		}
	}
	for key, track := range m.publishers {
		tenant := m.tenantOf(track.streamKey)
		track.tenant = tenant
		m.publishers[key] = track
		if _, _, metered := m.planForLocked(tenant); !metered {
			continue
		}
		meter := m.meterLocked(tenant)
		resume(meter)
		meter.livePub++
	}
	for streamKey, held := range m.subscribers {
		total := 0
		for _, count := range held {
			total += count
		}
		if total <= 0 {
			delete(m.subscribers, streamKey)
			continue
		}
		tenant := m.tenantOf(streamKey)
		m.subscribers[streamKey] = map[string]int{tenant: total}
		if _, _, metered := m.planForLocked(tenant); !metered {
			continue
		}
		meter := m.meterLocked(tenant)
		resume(meter)
		meter.liveSub += total
	}
}

func publisherKey(streamKey, publisherID string) string {
	return streamKey + "\x00" + publisherID
}

// PublisherAttached starts metering a publisher's live time for its tenant.
func (m *Module) PublisherAttached(streamKey string, pub core.Publisher) {
	if !m.enabled() || pub == nil || core.IsRelayPublisher(pub) {
		return
	}
	tenant := m.tenantOf(streamKey)
	key := publisherKey(streamKey, pub.ID())
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.publishers[key]; exists {
		return
	}
	now := m.now()
	m.accrueLocked(now)
	m.publishers[key] = publisherTrack{streamKey: streamKey, tenant: tenant}
	if _, _, metered := m.planForLocked(tenant); !metered {
		return
	}
	meter := m.meterLocked(tenant)
	if meter.livePub == 0 && meter.liveSub == 0 {
		meter.lastAccrued = now
	}
	meter.livePub++
}

// PublisherDetached stops metering a publisher and drops its track.
func (m *Module) PublisherDetached(streamKey string, pub core.Publisher) {
	if !m.enabled() || pub == nil {
		return
	}
	key := publisherKey(streamKey, pub.ID())
	m.mu.Lock()
	defer m.mu.Unlock()
	track, ok := m.publishers[key]
	if !ok {
		return
	}
	delete(m.publishers, key)
	if _, _, metered := m.planForLocked(track.tenant); !metered {
		return
	}
	now := m.now()
	m.accrueLocked(now)
	meter := m.meters[track.tenant]
	if meter == nil {
		return
	}
	if meter.livePub > 0 {
		meter.livePub--
	}
	if meter.livePub == 0 && meter.liveSub == 0 {
		meter.lastAccrued = time.Time{}
	}
}

// SubscribersChanged adds or releases subscriber legs for a stream. Releases
// are applied to whichever tenants currently hold legs on the stream.
func (m *Module) SubscribersChanged(streamKey, protocol string, delta int) {
	if !m.enabled() || delta == 0 || core.IsRelaySubscriberProtocol(protocol) {
		return
	}
	if delta < 0 {
		m.releaseSubscribers(streamKey, -delta)
		return
	}
	tenant := m.tenantOf(streamKey)
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.accrueLocked(now)
	held := m.subscribers[streamKey]
	if held == nil {
		held = make(map[string]int)
		m.subscribers[streamKey] = held
	}
	held[tenant] += delta
	if _, _, metered := m.planForLocked(tenant); !metered {
		return
	}
	meter := m.meterLocked(tenant)
	if meter.livePub == 0 && meter.liveSub == 0 {
		meter.lastAccrued = now
	}
	meter.liveSub += delta
}

func (m *Module) releaseSubscribers(streamKey string, count int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	held := m.subscribers[streamKey]
	if len(held) == 0 || count <= 0 {
		return
	}
	now := m.now()
	m.accrueLocked(now)
	remaining := count
	for tenant, have := range held {
		if remaining == 0 {
			break
		}
		drop := have
		if drop > remaining {
			drop = remaining
		}
		remaining -= drop
		if have -= drop; have <= 0 {
			delete(held, tenant)
		} else {
			held[tenant] = have
		}
		if meter := m.meters[tenant]; meter != nil {
			meter.liveSub -= drop
			if meter.liveSub < 0 {
				meter.liveSub = 0
			}
			if meter.livePub == 0 && meter.liveSub == 0 {
				meter.lastAccrued = time.Time{}
			}
		}
	}
	if len(held) == 0 {
		delete(m.subscribers, streamKey)
	}
}

func (m *Module) record(streamKey string, amount int64, field func(*core.BillingUsage, int64)) {
	if amount <= 0 || !m.enabled() {
		return
	}
	tenant := m.tenantOf(streamKey)
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.accrueLocked(now)
	if _, _, metered := m.planForLocked(tenant); !metered {
		return
	}
	meter := m.meterLocked(tenant)
	field(&meter.usage, amount)
}

// RecordCaptureBytes adds completed capture artifact bytes to the stream's tenant.
func (m *Module) RecordCaptureBytes(streamKey string, bytes int64) {
	m.record(streamKey, bytes, func(u *core.BillingUsage, v int64) { u.CaptureBytes = saturatingAdd(u.CaptureBytes, v) })
}

// RecordAnalyzeBytes adds analyzed media bytes to the stream's tenant.
func (m *Module) RecordAnalyzeBytes(streamKey string, bytes int64) {
	m.record(streamKey, bytes, func(u *core.BillingUsage, v int64) { u.AnalyzeBytes = saturatingAdd(u.AnalyzeBytes, v) })
}

// RecordVoiceSeconds adds connected voice AI call time to the stream's tenant.
func (m *Module) RecordVoiceSeconds(streamKey string, seconds int64) {
	m.record(streamKey, seconds, func(u *core.BillingUsage, v int64) { u.VoiceSeconds = saturatingAdd(u.VoiceSeconds, v) })
}

// Status returns the billing configuration summary, current period bounds,
// and persistence health.
func (m *Module) Status() core.BillingStatus {
	cfg := m.cfg.Load()
	status := core.BillingStatus{
		Enabled:      cfg.Enabled,
		Currency:     effectiveCurrency(cfg.Currency),
		Timezone:     m.tz,
		DefaultPlan:  cfg.DefaultPlan,
		HistoryLimit: billingMaxHistoryPeriods,
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if cfg.Enabled {
		m.accrueLocked(m.now())
	}
	status.CurrentPeriod = m.period
	status.PeriodStart = m.periodStart
	status.PeriodEnd = m.periodEnd

	planNames := make([]string, 0, len(m.plans))
	for name := range m.plans {
		planNames = append(planNames, name)
	}
	sort.Strings(planNames)
	status.Plans = make([]core.BillingPlan, 0, len(planNames))
	for _, name := range planNames {
		p := m.plans[name]
		status.Plans = append(status.Plans, core.BillingPlan{
			Name:                    p.Name,
			BaseFeeMicros:           p.BaseFeeMicros,
			IncludedPublisherHours:  p.IncludedPublisherHours,
			IncludedSubscriberHours: p.IncludedSubscriberHours,
			IncludedVoiceHours:      p.IncludedVoiceHours,
			IncludedAnalyzeGiB:      p.IncludedAnalyzeGiB,
			IncludedCaptureGiB:      p.IncludedCaptureGiB,
			PublisherHourMicros:     p.PublisherHourMicros,
			SubscriberHourMicros:    p.SubscriberHourMicros,
			VoiceHourMicros:         p.VoiceHourMicros,
			AnalyzeGiBMicros:        p.AnalyzeGiBMicros,
			CaptureGiBMicros:        p.CaptureGiBMicros,
		})
	}
	tenantNames := make([]string, 0, len(m.bindings))
	for name := range m.bindings {
		tenantNames = append(tenantNames, name)
	}
	sort.Strings(tenantNames)
	status.Tenants = make([]core.BillingTenantBinding, 0, len(tenantNames))
	for _, name := range tenantNames {
		status.Tenants = append(status.Tenants, core.BillingTenantBinding{Tenant: name, Plan: m.bindings[name]})
	}
	status.HistoryPeriods = append([]string{}, m.historyOrder...)
	if m.persist != nil {
		status.Persist = m.persist.status()
	}
	return status
}

// BillingTenantSummary returns the current-period summary for tenant when
// billing is enabled and a plan applies to it.
func (m *Module) BillingTenantSummary(tenant string) (core.BillingSummary, bool) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled {
		return core.BillingSummary{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	planName, plan, ok := m.planForLocked(tenant)
	if !ok {
		return core.BillingSummary{}, false
	}
	m.accrueLocked(m.now())
	var usage core.BillingUsage
	if meter := m.meters[tenant]; meter != nil {
		usage = meter.usage
	}
	stmt := buildStatement(tenant, planName, plan, usage)
	return core.BillingSummary{
		Currency:      effectiveCurrency(cfg.Currency),
		Period:        m.period,
		Plan:          planName,
		Usage:         stmt.Usage,
		BaseFeeMicros: stmt.BaseFeeMicros,
		UsageMicros:   stmt.UsageMicros,
		TotalMicros:   stmt.TotalMicros,
	}, true
}

// queryPeriodView validates the period and tenant query parameters and builds
// the period view. It accrues live usage for the current period.
func (m *Module) queryPeriodView(r *http.Request) (core.BillingPeriodView, error) {
	cfg := m.cfg.Load()
	query := r.URL.Query()
	tenantFilter := strings.TrimSpace(query.Get("tenant"))
	m.mu.Lock()
	defer m.mu.Unlock()
	if cfg.Enabled {
		m.accrueLocked(m.now())
	}
	period := strings.TrimSpace(query.Get("period"))
	if period == "" {
		period = m.period
	}
	if !validPeriod(period) {
		return core.BillingPeriodView{}, fmt.Errorf("period %q must use YYYY-MM format", period)
	}
	if period > m.period {
		return core.BillingPeriodView{}, fmt.Errorf("period %q is in the future (current period is %s)", period, m.period)
	}
	current := period == m.period
	var start, end time.Time
	if current {
		start, end = m.periodStart, m.periodEnd
	} else {
		parsed, err := time.ParseInLocation(periodLayout, period, m.loc)
		if err != nil {
			return core.BillingPeriodView{}, fmt.Errorf("period %q must use YYYY-MM format", period)
		}
		start = parsed
		end = start.AddDate(0, 1, 0)
	}
	view := core.BillingPeriodView{
		Enabled:    cfg.Enabled,
		Currency:   effectiveCurrency(cfg.Currency),
		Timezone:   m.tz,
		Period:     period,
		Start:      start,
		End:        end,
		Current:    current,
		Statements: make([]core.BillingStatement, 0),
	}
	if !cfg.Enabled {
		return view, nil
	}
	usageByTenant := m.periodUsageLocked(period, current)
	names := make([]string, 0, len(usageByTenant))
	for name := range usageByTenant {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, tenant := range names {
		if tenantFilter != "" && tenant != tenantFilter {
			continue
		}
		planName, plan, ok := m.planForLocked(tenant)
		if !ok {
			continue
		}
		stmt := buildStatement(tenant, planName, plan, usageByTenant[tenant])
		view.Statements = append(view.Statements, stmt)
		view.Totals.BaseFeeMicros = saturatingAdd(view.Totals.BaseFeeMicros, stmt.BaseFeeMicros)
		view.Totals.UsageMicros = saturatingAdd(view.Totals.UsageMicros, stmt.UsageMicros)
		view.Totals.TotalMicros = saturatingAdd(view.Totals.TotalMicros, stmt.TotalMicros)
	}
	return view, nil
}

// periodUsageLocked returns the tenants to bill for period. The current period
// includes explicit bindings, tenants with metered activity, and (when a
// default plan exists) the default tenant plus every quota tenant. A closed
// period only bills recorded tenants and explicit bindings.
func (m *Module) periodUsageLocked(period string, current bool) map[string]core.BillingUsage {
	usage := make(map[string]core.BillingUsage)
	if current {
		for tenant := range m.bindings {
			usage[tenant] = core.BillingUsage{}
		}
		for tenant, meter := range m.meters {
			if meter.usage != (core.BillingUsage{}) || meter.livePub > 0 || meter.liveSub > 0 {
				usage[tenant] = meter.usage
			}
		}
		cfg := m.cfg.Load()
		if cfg != nil && cfg.DefaultPlan != "" {
			usage[core.DefaultTenantName] = m.currentUsageLocked(core.DefaultTenantName)
			if m.server != nil {
				for _, tenant := range m.server.Config().Quota.Tenants {
					name := strings.TrimSpace(tenant.Name)
					if name == "" {
						continue
					}
					usage[name] = m.currentUsageLocked(name)
				}
			}
		}
		return usage
	}
	recorded, ok := m.history[period]
	if !ok {
		return usage
	}
	for tenant, u := range recorded {
		usage[tenant] = u
	}
	for tenant := range m.bindings {
		if _, exists := usage[tenant]; !exists {
			usage[tenant] = core.BillingUsage{}
		}
	}
	return usage
}

func (m *Module) currentUsageLocked(tenant string) core.BillingUsage {
	if meter := m.meters[tenant]; meter != nil {
		return meter.usage
	}
	return core.BillingUsage{}
}

func validPeriod(period string) bool {
	if len(period) != len(periodLayout) {
		return false
	}
	parsed, err := time.Parse(periodLayout, period)
	return err == nil && parsed.Format(periodLayout) == period
}

// buildStatement prices usage against plan.
func buildStatement(tenant, planName string, plan config.BillingPlanConfig, usage core.BillingUsage) core.BillingStatement {
	stmt := core.BillingStatement{
		Tenant:        tenant,
		Plan:          planName,
		BaseFeeMicros: plan.BaseFeeMicros,
		Usage:         usage,
		Charges: core.BillingCharges{
			PublisherHours:  billQuantity(usage.PublisherSeconds, plan.IncludedPublisherHours, secondsPerHour, plan.PublisherHourMicros),
			SubscriberHours: billQuantity(usage.SubscriberSeconds, plan.IncludedSubscriberHours, secondsPerHour, plan.SubscriberHourMicros),
			VoiceHours:      billQuantity(usage.VoiceSeconds, plan.IncludedVoiceHours, secondsPerHour, plan.VoiceHourMicros),
			AnalyzeGiB:      billQuantity(usage.AnalyzeBytes, plan.IncludedAnalyzeGiB, bytesPerGiB, plan.AnalyzeGiBMicros),
			CaptureGiB:      billQuantity(usage.CaptureBytes, plan.IncludedCaptureGiB, bytesPerGiB, plan.CaptureGiBMicros),
		},
	}
	c := stmt.Charges
	stmt.UsageMicros = saturatingAdd(saturatingAdd(saturatingAdd(saturatingAdd(c.PublisherHours.Micros, c.SubscriberHours.Micros), c.VoiceHours.Micros), c.AnalyzeGiB.Micros), c.CaptureGiB.Micros)
	stmt.TotalMicros = saturatingAdd(stmt.BaseFeeMicros, stmt.UsageMicros)
	return stmt
}

// billQuantity prices quantity against an included allowance measured in
// units of divisor (seconds per hour or bytes per GiB). An unused metric
// yields a zero charge.
func billQuantity(quantity, includedUnits, divisor, rateMicros int64) core.BillingCharge {
	if quantity <= 0 {
		return core.BillingCharge{}
	}
	included := saturatingMul(includedUnits, divisor)
	billable := quantity - included
	if billable < 0 {
		billable = 0
	}
	return core.BillingCharge{
		Quantity: quantity,
		Included: included,
		Billable: billable,
		Micros:   mulDivFloor(billable, rateMicros, divisor),
	}
}

// mulDivFloor returns floor(a*b/c) for non-negative inputs, saturating at
// math.MaxInt64. Non-positive inputs or divisor return 0.
func mulDivFloor(a, b, c int64) int64 {
	if a <= 0 || b <= 0 || c <= 0 {
		return 0
	}
	if a <= math.MaxInt64/b {
		return a * b / c
	}
	product := new(big.Int).Mul(big.NewInt(a), big.NewInt(b))
	quotient := product.Quo(product, big.NewInt(c))
	if !quotient.IsInt64() {
		return math.MaxInt64
	}
	return quotient.Int64()
}

func saturatingAdd(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	if b < 0 && a < math.MinInt64-b {
		return math.MinInt64
	}
	return a + b
}

func saturatingMul(a, b int64) int64 {
	if a <= 0 || b <= 0 {
		return 0
	}
	if a > math.MaxInt64/b {
		return math.MaxInt64
	}
	return a * b
}

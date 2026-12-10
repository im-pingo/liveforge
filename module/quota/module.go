package quota

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

const apiPrefix = "/api/v1/quota"

// Module enforces per-tenant limits on publishers, subscribers, analysis
// sessions, voice calls, and capture artifacts. Enforcement is in-process and
// stateless: concurrent limits reject new work, and cost metrics are kept in a
// bounded rolling window per tenant.
type Module struct {
	server *core.Server
	cfg    atomic.Pointer[config.QuotaConfig]

	mu      sync.Mutex
	tenants *tenantSet
	states  map[string]*tenantState

	// Active admissions keyed by stable identity. Values record the tenant name
	// at admission time so releases stay correct across config reloads.
	publishers      map[string]string
	subscribers     map[string]string
	analyzeSessions map[string]string
	voiceCalls      map[string]string

	now func() time.Time
}

type tenantState struct {
	limits config.QuotaTenantConfig

	publishers      int
	subscribers     int
	analyzeSessions int
	voiceCalls      int

	admittedPublishers  uint64
	admittedSubscribers uint64

	rejectedPublishers  uint64
	rejectedSubscribers uint64
	rejectedAnalyze     uint64
	rejectedVoice       uint64
	rejectedCapture     uint64

	window *rollingWindow
}

// NewModule creates a quota module. The module is inert until Init loads an
// enabled quota section.
func NewModule() *Module {
	return &Module{now: time.Now}
}

// Name returns the module name.
func (m *Module) Name() string { return "quota" }

// Init compiles tenant policies and registers the status endpoint.
func (m *Module) Init(s *core.Server) error {
	m.server = s
	cfg := s.Config().Quota
	m.cfg.Store(&cfg)
	m.mu.Lock()
	m.rebuildLocked(cfg)
	m.mu.Unlock()

	s.RegisterAPIHandler("GET "+apiPrefix+"/status",
		core.WithAPIPermission("server:read", http.HandlerFunc(m.handleStatus)))

	if cfg.Enabled {
		slog.Info("enabled", "module", "quota", "tenants", len(cfg.Tenants), "window", m.window().String())
	} else {
		slog.Info("disabled", "module", "quota")
	}
	return nil
}

// Hooks returns synchronous admission hooks. Quota runs after authentication
// (priority 10) so rejected credentials never consume tenant capacity.
func (m *Module) Hooks() []core.HookRegistration {
	if !m.enabled() {
		return nil
	}
	return []core.HookRegistration{
		{Event: core.EventPublish, Mode: core.HookSync, Priority: 15, Consumer: "quota", Handler: m.onPublish},
		{Event: core.EventPublishStop, Mode: core.HookSync, Priority: 15, Consumer: "quota", Handler: m.onPublishStop},
		{Event: core.EventSubscribe, Mode: core.HookSync, Priority: 15, Consumer: "quota", Handler: m.onSubscribe},
		{Event: core.EventSubscribeStop, Mode: core.HookSync, Priority: 15, Consumer: "quota", Handler: m.onSubscribeStop},
	}
}

// OnReload applies tenant policy changes. The enabled flag and window are
// restart settings; tenant limits and patterns are hot.
func (m *Module) OnReload(s *core.Server) error {
	cfg := s.Config().Quota
	m.cfg.Store(&cfg)
	m.mu.Lock()
	m.rebuildLocked(cfg)
	m.mu.Unlock()
	return nil
}

// Close is a no-op for the quota module.
func (m *Module) Close() error { return nil }

func (m *Module) enabled() bool {
	cfg := m.cfg.Load()
	return cfg != nil && cfg.Enabled
}

func (m *Module) window() time.Duration {
	cfg := m.cfg.Load()
	if cfg != nil && cfg.Window > 0 {
		return cfg.Window
	}
	return time.Hour
}

// rebuildLocked compiles policies and keeps rolling metrics for tenants that
// survive a reload. Removed tenants drop their state; their active admissions
// become no-ops on release.
func (m *Module) rebuildLocked(cfg config.QuotaConfig) {
	m.tenants = compileTenants(cfg)
	if m.states == nil {
		m.states = make(map[string]*tenantState)
	}
	if m.publishers == nil {
		m.publishers = make(map[string]string)
	}
	if m.subscribers == nil {
		m.subscribers = make(map[string]string)
	}
	if m.analyzeSessions == nil {
		m.analyzeSessions = make(map[string]string)
	}
	if m.voiceCalls == nil {
		m.voiceCalls = make(map[string]string)
	}
	next := make(map[string]*tenantState, len(cfg.Tenants))
	for _, tenant := range cfg.Tenants {
		state := m.states[tenant.Name]
		if state == nil {
			state = &tenantState{window: newRollingWindow(m.window())}
		}
		state.limits = tenant
		next[tenant.Name] = state
	}
	m.states = next
}

func (m *Module) onPublish(ctx *core.EventContext) error {
	if ctx == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	tenant, ok := m.tenants.match(ctx.StreamKey)
	if !ok {
		return nil
	}
	state := m.states[tenant.limits.Name]
	if state == nil {
		return nil
	}
	key := publisherKey(ctx)
	if _, exists := m.publishers[key]; exists {
		return nil
	}
	if limit := state.limits.MaxPublishers; limit > 0 && state.publishers >= limit {
		state.rejectedPublishers++
		return fmt.Errorf("%w: tenant %q publisher limit %d reached", core.ErrQuotaExceeded, tenant.limits.Name, limit)
	}
	m.publishers[key] = tenant.limits.Name
	state.publishers++
	state.admittedPublishers++
	return nil
}

func (m *Module) onPublishStop(ctx *core.EventContext) error {
	if ctx == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.releasePublisherLocked(publisherKey(ctx))
	return nil
}

func (m *Module) onSubscribe(ctx *core.EventContext) error {
	if ctx == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	tenant, ok := m.tenants.match(ctx.StreamKey)
	if !ok {
		return nil
	}
	state := m.states[tenant.limits.Name]
	if state == nil {
		return nil
	}
	key := subscriberKey(ctx)
	if _, exists := m.subscribers[key]; exists {
		return nil
	}
	if limit := state.limits.MaxSubscribers; limit > 0 && state.subscribers >= limit {
		state.rejectedSubscribers++
		return fmt.Errorf("%w: tenant %q subscriber limit %d reached", core.ErrQuotaExceeded, tenant.limits.Name, limit)
	}
	m.subscribers[key] = tenant.limits.Name
	state.subscribers++
	state.admittedSubscribers++
	return nil
}

func (m *Module) onSubscribeStop(ctx *core.EventContext) error {
	if ctx == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.releaseSubscriberLocked(subscriberKey(ctx))
	return nil
}

func (m *Module) releasePublisherLocked(key string) {
	name, ok := m.publishers[key]
	if !ok {
		return
	}
	delete(m.publishers, key)
	if state := m.states[name]; state != nil && state.publishers > 0 {
		state.publishers--
	}
}

func (m *Module) releaseSubscriberLocked(key string) {
	name, ok := m.subscribers[key]
	if !ok {
		return
	}
	delete(m.subscribers, key)
	if state := m.states[name]; state != nil && state.subscribers > 0 {
		state.subscribers--
	}
}

// AcquireAnalyzeSession admits a manual or automatic analysis session. The
// session ID makes release idempotent.
func (m *Module) AcquireAnalyzeSession(streamKey, sessionID string) error {
	if !m.enabled() || sessionID == "" {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, tracked := m.analyzeSessions[sessionID]; tracked {
		return nil
	}
	tenant, ok := m.tenants.match(streamKey)
	if !ok {
		return nil
	}
	state := m.states[tenant.limits.Name]
	if state == nil {
		return nil
	}
	if limit := state.limits.MaxAnalyzeSessions; limit > 0 && state.analyzeSessions >= limit {
		state.rejectedAnalyze++
		return fmt.Errorf("%w: tenant %q analysis session limit %d reached", core.ErrQuotaExceeded, tenant.limits.Name, limit)
	}
	m.analyzeSessions[sessionID] = tenant.limits.Name
	state.analyzeSessions++
	return nil
}

// ReleaseAnalyzeSession releases a previously admitted analysis session.
func (m *Module) ReleaseAnalyzeSession(sessionID string) {
	if sessionID == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	name, ok := m.analyzeSessions[sessionID]
	if !ok {
		return
	}
	delete(m.analyzeSessions, sessionID)
	if state := m.states[name]; state != nil && state.analyzeSessions > 0 {
		state.analyzeSessions--
	}
}

// AcquireVoiceCall admits an outbound voice AI call.
func (m *Module) AcquireVoiceCall(streamKey, callID string) error {
	if !m.enabled() || callID == "" {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, tracked := m.voiceCalls[callID]; tracked {
		return nil
	}
	tenant, ok := m.tenants.match(streamKey)
	if !ok {
		return nil
	}
	state := m.states[tenant.limits.Name]
	if state == nil {
		return nil
	}
	if limit := state.limits.MaxVoiceCalls; limit > 0 && state.voiceCalls >= limit {
		state.rejectedVoice++
		return fmt.Errorf("%w: tenant %q voice call limit %d reached", core.ErrQuotaExceeded, tenant.limits.Name, limit)
	}
	m.voiceCalls[callID] = tenant.limits.Name
	state.voiceCalls++
	return nil
}

// ReleaseVoiceCall releases a previously admitted voice call.
func (m *Module) ReleaseVoiceCall(callID string) {
	if callID == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	name, ok := m.voiceCalls[callID]
	if !ok {
		return
	}
	delete(m.voiceCalls, callID)
	if state := m.states[name]; state != nil && state.voiceCalls > 0 {
		state.voiceCalls--
	}
}

// AllowCapture reports whether the tenant has capture byte budget left in the
// rolling window. The check is advisory against concurrent requests; recorded
// bytes are authoritative once artifacts complete.
func (m *Module) AllowCapture(streamKey string) error {
	if !m.enabled() {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	tenant, ok := m.tenants.match(streamKey)
	if !ok {
		return nil
	}
	state := m.states[tenant.limits.Name]
	if state == nil {
		return nil
	}
	limit := state.limits.MaxCaptureBytes
	if limit <= 0 {
		return nil
	}
	used, _, _ := state.window.totals(m.now())
	if used >= limit {
		state.rejectedCapture++
		return fmt.Errorf("%w: tenant %q capture byte limit %d reached", core.ErrQuotaExceeded, tenant.limits.Name, limit)
	}
	return nil
}

// RecordCaptureBytes accounts completed artifact bytes against the window.
func (m *Module) RecordCaptureBytes(streamKey string, bytes int64) {
	if bytes <= 0 {
		return
	}
	m.record(streamKey, bytes, 0, 0)
}

// RecordAnalyzeBytes accounts media submitted to the analysis backend.
func (m *Module) RecordAnalyzeBytes(streamKey string, bytes int64) {
	if bytes <= 0 {
		return
	}
	m.record(streamKey, 0, bytes, 0)
}

// RecordVoiceSeconds accounts connected voice AI call time.
func (m *Module) RecordVoiceSeconds(streamKey string, seconds int64) {
	if seconds <= 0 {
		return
	}
	m.record(streamKey, 0, 0, seconds)
}

func (m *Module) record(streamKey string, captureBytes, analyzeBytes, voiceSeconds int64) {
	if !m.enabled() {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	tenant, ok := m.tenants.match(streamKey)
	if !ok {
		return
	}
	if state := m.states[tenant.limits.Name]; state != nil {
		state.window.add(m.now(), captureBytes, analyzeBytes, voiceSeconds)
	}
}

func publisherKey(ctx *core.EventContext) string {
	id := ctx.PublisherID
	if id == "" {
		id = ctx.RemoteAddr
	}
	return ctx.StreamKey + "\x00" + id
}

func subscriberKey(ctx *core.EventContext) string {
	id := ctx.SubscriberID
	if id == "" {
		id = ctx.RemoteAddr
	}
	return ctx.StreamKey + "\x00" + id
}

func (m *Module) handleStatus(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(m.status())
}

package quota

import (
	"container/list"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

const apiPrefix = "/api/v1/quota"

// publishReservationTTL bounds how long an admitted publish holds a tenant
// publisher slot before its publisher attaches. Protocol adapters attach
// within one handshake, so an expired reservation means the publish failed
// after admission.
const publishReservationTTL = 10 * time.Second

// Module enforces per-tenant limits on publishers, subscribers, analysis
// sessions, voice calls, and capture artifacts. Concurrent limits reject new
// work, and cost metrics are kept in a bounded rolling window per tenant.
//
// Publisher and subscriber usage is the live attachment state reported by the
// stream hub, so it is released on every teardown path, including
// asynchronously delivered stop events and streams destroyed without a stop
// event. Synchronous admission hooks only decide whether new work may start.
// Cluster relays are counted once, on the node where the stream originated.
// Subscriber admission is a soft check: browsers of HLS and DASH authorize
// through the same hook without attaching, so a burst of concurrent
// subscribes can briefly overshoot max_subscribers until attachments settle.
type Module struct {
	server *core.Server
	cfg    atomic.Pointer[config.QuotaConfig]

	mu      sync.Mutex
	tenants *tenantSet
	states  map[string]*tenantState

	// Live attachments keyed by stable identity. Values record the tenant that
	// currently matches the stream; a reload re-matches them so a renamed or
	// re-added tenant counts work that is still live, and releases land on
	// whichever tenant matches at release time.
	publishers       map[string]string
	publisherStreams map[string]int            // stream key -> attached publishers
	subscribers      map[string]map[string]int // stream key -> tenant -> count
	analyzeSessions  map[string]trackedLease
	voiceCalls       map[string]trackedLease

	// Admitted publishes whose publisher has not attached yet, keyed by
	// stream key. A stream has at most one publisher, so one reservation per
	// stream keeps concurrent admissions from overshooting max_publishers.
	// Only tenants with a publisher limit reserve slots. reservationOrder
	// sorts reservations by expiry so pruning visits only expired entries.
	reservations     map[string]publishReservation
	reservationOrder *list.List

	// peers reports usage held by other cluster nodes. It is resolved lazily
	// because the cluster module may initialize after quota.
	peers     core.ClusterQuotaSource
	peersOnce sync.Once

	// persist writes counters and rolling-window usage to a state file. It is
	// nil unless quota and quota.persist are both enabled at Init.
	persist *quotaPersister

	now func() time.Time
}

type publishReservation struct {
	tenant  string
	expires time.Time
	elem    *list.Element
}

// trackedLease is a live analysis session or voice call. The stream key lets
// a reload re-match the lease against the new tenant list.
type trackedLease struct {
	tenant    string
	streamKey string
}

type tenantState struct {
	limits config.QuotaTenantConfig

	publishers      int
	reserved        int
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
	rejectedRestream    uint64

	window *rollingWindow
}

// NewModule creates a quota module. The module is inert until Init loads an
// enabled quota section.
func NewModule() *Module {
	return &Module{now: time.Now}
}

// Name returns the module name.
func (m *Module) Name() string { return "quota" }

// Init compiles tenant policies, starts usage observation, and registers the
// status endpoint.
func (m *Module) Init(s *core.Server) error {
	m.server = s
	cfg := s.Config().Quota
	m.cfg.Store(&cfg)
	m.mu.Lock()
	m.rebuildLocked(cfg)
	m.mu.Unlock()

	if cfg.Enabled && cfg.Persist.Enabled {
		if err := m.startPersist(cfg); err != nil {
			return err
		}
	}

	s.RegisterAPIHandler("GET "+apiPrefix+"/status",
		core.WithAPIPermission("server:read", http.HandlerFunc(m.handleStatus)))

	if cfg.Enabled {
		s.StreamHub().SetUsageObserver(m)
		slog.Info("enabled", "module", "quota", "tenants", len(cfg.Tenants), "window", m.window().String(), "scope", m.scope())
	} else {
		slog.Info("disabled", "module", "quota")
	}
	return nil
}

// Hooks returns synchronous admission hooks. Quota runs after authentication
// (priority 10) and after the cluster relay marker (priority 5), so rejected
// credentials never consume tenant capacity and verified relays are exempt.
// Releases come from the stream hub's usage observer, not from stop events.
func (m *Module) Hooks() []core.HookRegistration {
	if !m.enabled() {
		return nil
	}
	return []core.HookRegistration{
		{Event: core.EventPublish, Mode: core.HookSync, Priority: 15, Consumer: "quota", Handler: m.onPublish},
		{Event: core.EventSubscribe, Mode: core.HookSync, Priority: 15, Consumer: "quota", Handler: m.onSubscribe},
	}
}

// OnReload applies tenant policy changes. The enabled flag, window, scope, and
// persistence settings are restart settings; tenant limits and patterns are
// hot.
func (m *Module) OnReload(s *core.Server) error {
	cfg := s.Config().Quota
	current := m.cfg.Load()
	if current != nil {
		// Keep restart-only settings until the process restarts.
		cfg.Enabled = current.Enabled
		cfg.Window = current.Window
		cfg.Scope = current.Scope
		cfg.Persist = current.Persist
	}
	m.cfg.Store(&cfg)
	m.mu.Lock()
	m.rebuildLocked(cfg)
	m.mu.Unlock()
	return nil
}

// Close detaches the usage observer and flushes the quota state file.
func (m *Module) Close() error {
	if m.server != nil && m.enabled() {
		m.server.StreamHub().SetUsageObserver(nil)
	}
	if m.persist != nil {
		return m.persist.close(m)
	}
	return nil
}

// startPersist opens the state file, restores saved usage, and starts the
// periodic flush. A state file that cannot be read or decoded fails Init so
// persistence is never silently disabled.
func (m *Module) startPersist(cfg config.QuotaConfig) error {
	p, state, err := newQuotaPersister(cfg.Persist)
	if err != nil {
		return fmt.Errorf("quota persist: %w", err)
	}
	if state != nil {
		m.restorePersistedState(state)
	}
	interval := cfg.Persist.Interval
	if interval <= 0 {
		interval = defaultQuotaPersistInterval
	}
	m.persist = p
	go p.run(m, interval)
	slog.Info("quota state persistence enabled", "module", "quota", "path", cfg.Persist.Path, "interval", interval.String(), "restored", state != nil)
	return nil
}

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

func (m *Module) scope() string {
	cfg := m.cfg.Load()
	if cfg != nil && cfg.Scope == config.QuotaScopeCluster {
		return config.QuotaScopeCluster
	}
	return config.QuotaScopeLocal
}

// peerSource returns the cluster usage source when cluster.peers is enabled.
func (m *Module) peerSource() core.ClusterQuotaSource {
	m.peersOnce.Do(func() {
		if m.server == nil {
			return
		}
		if source, ok := m.server.ModuleByName("cluster").(core.ClusterQuotaSource); ok && source.ClusterPeersEnabled() {
			m.peers = source
		}
	})
	return m.peers
}

// peerUsage returns the usage other nodes reported for a tenant when the
// cluster scope is active. It never holds m.mu.
func (m *Module) peerUsage(tenant string) core.QuotaUsage {
	if m.scope() != config.QuotaScopeCluster {
		return core.QuotaUsage{}
	}
	source := m.peerSource()
	if source == nil {
		return core.QuotaUsage{}
	}
	return source.PeerTenantUsage(tenant)
}

// rebuildLocked compiles policies, keeps rolling metrics for tenants that
// survive a reload, and re-matches every live attachment against the new
// tenant list. Live counters are recomputed from the tracked attachments, so
// renamed, re-added, or re-patterned tenants count work that is still live.
func (m *Module) rebuildLocked(cfg config.QuotaConfig) {
	m.tenants = compileTenants(cfg)
	if m.states == nil {
		m.states = make(map[string]*tenantState)
	}
	if m.publishers == nil {
		m.publishers = make(map[string]string)
	}
	if m.subscribers == nil {
		m.subscribers = make(map[string]map[string]int)
	}
	if m.analyzeSessions == nil {
		m.analyzeSessions = make(map[string]trackedLease)
	}
	if m.voiceCalls == nil {
		m.voiceCalls = make(map[string]trackedLease)
	}
	if m.reservations == nil {
		m.reservations = make(map[string]publishReservation)
	}
	if m.reservationOrder == nil {
		m.reservationOrder = list.New()
	}
	next := make(map[string]*tenantState, len(cfg.Tenants))
	for _, tenant := range cfg.Tenants {
		state := m.states[tenant.Name]
		if state == nil {
			state = &tenantState{window: newRollingWindow(m.window())}
		}
		state.limits = tenant
		state.publishers, state.reserved, state.subscribers = 0, 0, 0
		state.analyzeSessions, state.voiceCalls = 0, 0
		next[tenant.Name] = state
	}
	m.states = next

	streams := make(map[string]int, len(m.publisherStreams))
	for key := range m.publishers {
		streamKey, _, _ := strings.Cut(key, "\x00")
		name, state := m.tenantForLocked(streamKey)
		m.publishers[key] = name
		streams[streamKey]++
		if state != nil {
			state.publishers++
		}
	}
	m.publisherStreams = streams

	subs := make(map[string]map[string]int, len(m.subscribers))
	for streamKey, byTenant := range m.subscribers {
		total := 0
		for _, count := range byTenant {
			total += count
		}
		if total <= 0 {
			continue
		}
		name, state := m.tenantForLocked(streamKey)
		subs[streamKey] = map[string]int{name: total}
		if state != nil {
			state.subscribers += total
		}
	}
	m.subscribers = subs

	for id, lease := range m.analyzeSessions {
		name, state := m.tenantForLocked(lease.streamKey)
		lease.tenant = name
		m.analyzeSessions[id] = lease
		if state != nil {
			state.analyzeSessions++
		}
	}
	for id, lease := range m.voiceCalls {
		name, state := m.tenantForLocked(lease.streamKey)
		lease.tenant = name
		m.voiceCalls[id] = lease
		if state != nil {
			state.voiceCalls++
		}
	}

	// Expired reservations are dropped; the rest re-match by stream key.
	m.pruneReservationsLocked(m.now())
	for streamKey, reservation := range m.reservations {
		name, state := m.tenantForLocked(streamKey)
		if state == nil {
			m.removeReservationLocked(streamKey, reservation, false)
			continue
		}
		reservation.tenant = name
		m.reservations[streamKey] = reservation
		state.reserved++
	}
}

// pruneReservationsLocked drops publish reservations whose publisher never
// attached. Reservations expire in insertion order, so only the expired
// prefix is visited.
func (m *Module) pruneReservationsLocked(now time.Time) {
	for {
		front := m.reservationOrder.Front()
		if front == nil {
			return
		}
		streamKey, _ := front.Value.(string)
		reservation, ok := m.reservations[streamKey]
		if !ok || reservation.elem != front {
			m.reservationOrder.Remove(front)
			continue
		}
		if now.Before(reservation.expires) {
			return
		}
		m.removeReservationLocked(streamKey, reservation, true)
	}
}

// releaseReservationLocked consumes the reservation for a stream, if any.
func (m *Module) releaseReservationLocked(streamKey string) {
	if reservation, ok := m.reservations[streamKey]; ok {
		m.removeReservationLocked(streamKey, reservation, true)
	}
}

// removeReservationLocked forgets a reservation. release reports whether the
// reservation's tenant slot must be returned; callers that recompute counters
// from scratch pass false.
func (m *Module) removeReservationLocked(streamKey string, reservation publishReservation, release bool) {
	delete(m.reservations, streamKey)
	if reservation.elem != nil {
		m.reservationOrder.Remove(reservation.elem)
	}
	if !release {
		return
	}
	if state := m.states[reservation.tenant]; state != nil && state.reserved > 0 {
		state.reserved--
	}
}

// streamHasPublisherLocked reports whether a tenant publisher is attached to
// the stream.
func (m *Module) streamHasPublisherLocked(streamKey string) bool {
	return m.publisherStreams[streamKey] > 0
}

// tenantFor returns the matching tenant's name and state.
func (m *Module) tenantForLocked(streamKey string) (string, *tenantState) {
	tenant, ok := m.tenants.match(streamKey)
	if !ok {
		return "", nil
	}
	state := m.states[tenant.limits.Name]
	if state == nil {
		return "", nil
	}
	return tenant.limits.Name, state
}

func (m *Module) tenantNameFor(streamKey string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	name, _ := m.tenantForLocked(streamKey)
	return name
}

// TenantForStream implements core.TenantResolver: it returns the configured
// tenant name matching streamKey, or "" when no tenant matches.
func (m *Module) TenantForStream(streamKey string) string {
	return m.tenantNameFor(streamKey)
}

// onPublish admits a new publisher and reserves its tenant slot until the
// publisher attaches. Verified cluster relays and unmanaged streams are
// exempt. A stream that already holds a slot (an attached tenant publisher or
// a pending reservation) is admitted without another slot: a stream has at
// most one publisher, so the attempt either replaces the current one or fails
// to attach.
func (m *Module) onPublish(ctx *core.EventContext) error {
	if ctx == nil || core.IsClusterRelayEvent(ctx) {
		return nil
	}
	name := m.tenantNameFor(ctx.StreamKey)
	if name == "" {
		return nil
	}
	peer := m.peerUsage(name)

	m.mu.Lock()
	defer m.mu.Unlock()
	tenant, state := m.tenantForLocked(ctx.StreamKey)
	if state == nil {
		return nil
	}
	now := m.now()
	m.pruneReservationsLocked(now)
	if _, reserved := m.reservations[ctx.StreamKey]; reserved || m.streamHasPublisherLocked(ctx.StreamKey) {
		return nil
	}
	limit := state.limits.MaxPublishers
	if limit <= 0 {
		// Unlimited tenants need no reservation: nothing to overshoot.
		return nil
	}
	if state.publishers+state.reserved+peer.Publishers >= limit {
		state.rejectedPublishers++
		return fmt.Errorf("%w: tenant %q publisher limit %d reached", core.ErrQuotaExceeded, tenant, limit)
	}
	elem := m.reservationOrder.PushBack(ctx.StreamKey)
	m.reservations[ctx.StreamKey] = publishReservation{tenant: tenant, expires: now.Add(publishReservationTTL), elem: elem}
	state.reserved++
	return nil
}

// onSubscribe admits a new subscriber against live subscriber usage. Verified
// cluster relay play legs are exempt: they feed other nodes and must connect
// even when the origin's own subscribers have reached the limit.
func (m *Module) onSubscribe(ctx *core.EventContext) error {
	if ctx == nil || core.IsClusterRelayEvent(ctx) {
		return nil
	}
	name := m.tenantNameFor(ctx.StreamKey)
	if name == "" {
		return nil
	}
	peer := m.peerUsage(name)

	m.mu.Lock()
	defer m.mu.Unlock()
	tenant, state := m.tenantForLocked(ctx.StreamKey)
	if state == nil {
		return nil
	}
	if limit := state.limits.MaxSubscribers; limit > 0 && state.subscribers+peer.Subscribers >= limit {
		state.rejectedSubscribers++
		return fmt.Errorf("%w: tenant %q subscriber limit %d reached", core.ErrQuotaExceeded, tenant, limit)
	}
	return nil
}

// PublisherAttached implements core.StreamUsageObserver. Cluster relay
// publishers (origin pulls and relay pushes) are not tenant usage.
func (m *Module) PublisherAttached(streamKey string, pub core.Publisher) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.releaseReservationLocked(streamKey)
	if core.IsRelayPublisher(pub) {
		return
	}
	key := publisherKey(streamKey, pub.ID())
	if _, exists := m.publishers[key]; exists {
		return
	}
	// Track every tenant publisher, including one that currently matches no
	// tenant, so a later reload can count it.
	name, state := m.tenantForLocked(streamKey)
	m.publishers[key] = name
	m.publisherStreams[streamKey]++
	if state != nil {
		state.publishers++
		state.admittedPublishers++
	}
}

// PublisherDetached implements core.StreamUsageObserver.
func (m *Module) PublisherDetached(streamKey string, pub core.Publisher) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := publisherKey(streamKey, pub.ID())
	name, ok := m.publishers[key]
	if !ok {
		return
	}
	delete(m.publishers, key)
	if count := m.publisherStreams[streamKey]; count <= 1 {
		delete(m.publisherStreams, streamKey)
	} else {
		m.publisherStreams[streamKey] = count - 1
	}
	if state := m.states[name]; state != nil && state.publishers > 0 {
		state.publishers--
	}
}

// SubscribersChanged implements core.StreamUsageObserver. Relay legs that
// feed other cluster nodes are not tenant usage.
func (m *Module) SubscribersChanged(streamKey, protocol string, delta int) {
	if delta == 0 || core.IsRelaySubscriberProtocol(protocol) {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if delta > 0 {
		name, state := m.tenantForLocked(streamKey)
		if state == nil {
			return
		}
		byTenant := m.subscribers[streamKey]
		if byTenant == nil {
			byTenant = make(map[string]int)
			m.subscribers[streamKey] = byTenant
		}
		byTenant[name] += delta
		state.subscribers += delta
		state.admittedSubscribers += uint64(delta)
		return
	}
	// Release from the tenant that admitted the subscriber, even if a reload
	// changed which tenant matches the stream since then.
	remaining := -delta
	byTenant := m.subscribers[streamKey]
	for name, count := range byTenant {
		if remaining == 0 {
			break
		}
		release := min(count, remaining)
		remaining -= release
		if count == release {
			delete(byTenant, name)
		} else {
			byTenant[name] = count - release
		}
		if state := m.states[name]; state != nil {
			state.subscribers = max(state.subscribers-release, 0)
		}
	}
	if len(byTenant) == 0 {
		delete(m.subscribers, streamKey)
	}
}

// AcquireAnalyzeSession admits a manual or automatic analysis session. The
// session ID makes release idempotent.
func (m *Module) AcquireAnalyzeSession(streamKey, sessionID string) error {
	if !m.enabled() || sessionID == "" {
		return nil
	}
	name := m.tenantNameFor(streamKey)
	if name == "" {
		return nil
	}
	peer := m.peerUsage(name)

	m.mu.Lock()
	defer m.mu.Unlock()
	if _, tracked := m.analyzeSessions[sessionID]; tracked {
		return nil
	}
	tenant, state := m.tenantForLocked(streamKey)
	if state == nil {
		return nil
	}
	if limit := state.limits.MaxAnalyzeSessions; limit > 0 && state.analyzeSessions+peer.AnalyzeSessions >= limit {
		state.rejectedAnalyze++
		return fmt.Errorf("%w: tenant %q analysis session limit %d reached", core.ErrQuotaExceeded, tenant, limit)
	}
	m.analyzeSessions[sessionID] = trackedLease{tenant: tenant, streamKey: streamKey}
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
	lease, ok := m.analyzeSessions[sessionID]
	if !ok {
		return
	}
	delete(m.analyzeSessions, sessionID)
	if state := m.states[lease.tenant]; state != nil && state.analyzeSessions > 0 {
		state.analyzeSessions--
	}
}

// AcquireVoiceCall admits an outbound voice AI call.
func (m *Module) AcquireVoiceCall(streamKey, callID string) error {
	if !m.enabled() || callID == "" {
		return nil
	}
	name := m.tenantNameFor(streamKey)
	if name == "" {
		return nil
	}
	peer := m.peerUsage(name)

	m.mu.Lock()
	defer m.mu.Unlock()
	if _, tracked := m.voiceCalls[callID]; tracked {
		return nil
	}
	tenant, state := m.tenantForLocked(streamKey)
	if state == nil {
		return nil
	}
	if limit := state.limits.MaxVoiceCalls; limit > 0 && state.voiceCalls+peer.VoiceCalls >= limit {
		state.rejectedVoice++
		return fmt.Errorf("%w: tenant %q voice call limit %d reached", core.ErrQuotaExceeded, tenant, limit)
	}
	m.voiceCalls[callID] = trackedLease{tenant: tenant, streamKey: streamKey}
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
	lease, ok := m.voiceCalls[callID]
	if !ok {
		return
	}
	delete(m.voiceCalls, callID)
	if state := m.states[lease.tenant]; state != nil && state.voiceCalls > 0 {
		state.voiceCalls--
	}
}

// AllowCapture reports whether the tenant has capture byte budget left in the
// rolling window. The check is advisory against concurrent requests; recorded
// bytes are authoritative once artifacts complete. With the cluster scope,
// peers' reported window bytes count against the same budget.
func (m *Module) AllowCapture(streamKey string) error {
	if !m.enabled() {
		return nil
	}
	name := m.tenantNameFor(streamKey)
	if name == "" {
		return nil
	}
	peer := m.peerUsage(name)

	m.mu.Lock()
	defer m.mu.Unlock()
	tenant, state := m.tenantForLocked(streamKey)
	if state == nil {
		return nil
	}
	limit := state.limits.MaxCaptureBytes
	if limit <= 0 {
		return nil
	}
	used, _, _ := state.window.totals(m.now())
	if used+peer.CaptureBytes >= limit {
		state.rejectedCapture++
		return fmt.Errorf("%w: tenant %q capture byte limit %d reached", core.ErrQuotaExceeded, tenant, limit)
	}
	return nil
}

// AllowRestream reports whether the tenant's stream may push to the given
// number of restream destinations. A zero limit is unlimited.
func (m *Module) AllowRestream(streamKey string, destinations int) error {
	if !m.enabled() || destinations <= 0 {
		return nil
	}
	if m.tenantNameFor(streamKey) == "" {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	tenant, state := m.tenantForLocked(streamKey)
	if state == nil {
		return nil
	}
	limit := state.limits.MaxRestreamDestinations
	if limit > 0 && destinations > limit {
		state.rejectedRestream++
		return fmt.Errorf("%w: tenant %q restream destination limit %d exceeded", core.ErrQuotaExceeded, tenant, limit)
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
	if _, state := m.tenantForLocked(streamKey); state != nil {
		state.window.add(m.now(), captureBytes, analyzeBytes, voiceSeconds)
	}
}

func publisherKey(streamKey, publisherID string) string {
	return streamKey + "\x00" + publisherID
}

func (m *Module) handleStatus(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(m.status())
}

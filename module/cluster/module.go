package cluster

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/im-pingo/liveforge/core"
	"github.com/prometheus/client_golang/prometheus"
)

const maxPeerSignalingResponseBytes int64 = 64 << 10

var (
	errPeerAdminCredentialUnavailable = errors.New("management authentication is configured but no admin credential is available")
	errPeerSignalingResponseTooLarge  = errors.New("peer signaling response too large")
)

func authorizePeerRequest(req *http.Request, server *core.Server) error {
	if server == nil {
		return nil
	}
	cfg := server.Config()
	// Prefer the dedicated relay credential so management tokens never travel
	// on node-to-node signaling.
	if cfg.Cluster.RelayToken != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.Cluster.RelayToken)
		return nil
	}
	auth := cfg.API.Auth
	if auth.BearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+auth.BearerToken)
		return nil
	}
	if len(auth.Tokens) == 0 {
		return nil
	}
	for _, token := range auth.Tokens {
		if strings.EqualFold(strings.TrimSpace(token.Role), "admin") && token.Token != "" {
			req.Header.Set("Authorization", "Bearer "+token.Token)
			return nil
		}
	}
	return errPeerAdminCredentialUnavailable
}

// peerSignalingScheme returns the scheme peers are reached with. Relay
// signaling follows the API listener's TLS mode so an authenticated request
// carrying a relay token is not downgraded to cleartext.
func peerSignalingScheme(server *core.Server) string {
	if server == nil {
		return "http"
	}
	cfg := server.Config()
	useTLS := cfg.TLS.Configured() || cfg.TLS.Auto
	if cfg.API.TLS != nil {
		useTLS = *cfg.API.TLS
	}
	if useTLS {
		return "https"
	}
	return "http"
}

func readPeerSignalingResponse(body io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxPeerSignalingResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read peer signaling response: %w", err)
	}
	if int64(len(data)) > maxPeerSignalingResponseBytes {
		return nil, errPeerSignalingResponseTooLarge
	}
	return data, nil
}

func discardPeerSignalingResponse(body io.Reader) {
	_, _ = io.Copy(io.Discard, io.LimitReader(body, maxPeerSignalingResponseBytes+1))
}

func peerSignalingStatusError(statusCode int) error {
	if statusText := http.StatusText(statusCode); statusText != "" {
		return fmt.Errorf("peer signaling rejected: HTTP %d %s", statusCode, statusText)
	}
	return fmt.Errorf("peer signaling rejected: HTTP %d", statusCode)
}

// Module implements core.Module for cluster forwarding and origin pull.
type Module struct {
	server    *core.Server
	forward   *ForwardManager
	origin    *OriginManager
	health    *HealthTracker
	relayPool *RelayPool
	registry  *TransportRegistry
	metrics   *RelayMetrics
	peers     *peerExchange
	close     sync.Once

	markerRegistered atomic.Bool
}

// NewModule creates a new cluster module.
func NewModule() *Module {
	return &Module{}
}

// Name returns the module name.
func (m *Module) Name() string { return "cluster" }

// Init initializes the cluster module based on configuration.
func (m *Module) Init(s *core.Server) error {
	m.server = s
	cfg := s.Config().Cluster
	hub := s.StreamHub()
	bus := s.GetEventBus()

	m.registry = NewTransportRegistry()
	m.registry.Register(NewRTMPTransport())
	m.registry.Register(NewSRTTransport(cfg.SRT))
	m.registry.Register(NewRTSPTransport(cfg.RTSP))
	m.metrics = newRelayMetrics()
	rtpTransport := NewRTPTransport(cfg.RTP, s)
	rtpTransport.metrics = m.metrics
	m.registry.Register(rtpTransport)
	m.registry.Register(NewGBTransport(cfg.GB28181, s))

	if cfg.HealthCheck.Enabled {
		m.health = NewHealthTracker(cfg.HealthCheck)
		slog.Info("cluster health check enabled", "module", "cluster",
			"evict_threshold", cfg.HealthCheck.EvictThreshold,
			"interval", cfg.HealthCheck.Interval)
	}

	if cfg.RelayPool.MaxPerHost > 0 {
		m.relayPool = NewRelayPool(cfg.RelayPool.MaxPerHost)
		slog.Info("cluster relay pool enabled", "module", "cluster",
			"max_per_host", cfg.RelayPool.MaxPerHost)
	}

	if cfg.Forward.Enabled && (len(cfg.Forward.Targets) > 0 || cfg.Forward.ScheduleURL != "") {
		fwdScheduler := NewScheduler(
			cfg.Forward.ScheduleURL,
			cfg.Forward.Targets,
			cfg.Forward.SchedulePriority,
			cfg.Forward.ScheduleTimeout,
		)
		fwdScheduler.SetAllowedHosts(cfg.AllowedHosts)
		m.forward = NewForwardManager(
			hub, bus,
			fwdScheduler,
			m.registry,
			m.health,
			m.relayPool,
			cfg.Forward.RetryMax,
			cfg.Forward.RetryInterval,
			m.metrics,
		)
		m.forward.relayToken = cfg.RelayToken
		slog.Info("cluster forward enabled", "module", "cluster",
			"static_targets", len(cfg.Forward.Targets),
			"schedule_url", cfg.Forward.ScheduleURL)
	}

	if cfg.Origin.Enabled && (len(cfg.Origin.Servers) > 0 || cfg.Origin.ScheduleURL != "") {
		origScheduler := NewScheduler(
			cfg.Origin.ScheduleURL,
			cfg.Origin.Servers,
			cfg.Origin.SchedulePriority,
			cfg.Origin.ScheduleTimeout,
		)
		origScheduler.SetAllowedHosts(cfg.AllowedHosts)
		m.origin = NewOriginManager(
			hub, bus,
			origScheduler,
			m.registry,
			m.health,
			m.relayPool,
			cfg.Origin.RetryMax,
			cfg.Origin.RetryDelay,
			cfg.Origin.IdleTimeout,
			m.metrics,
		)
		m.origin.SetRelayToken(cfg.RelayToken)
		slog.Info("cluster origin pull enabled", "module", "cluster",
			"static_servers", len(cfg.Origin.Servers),
			"schedule_url", cfg.Origin.ScheduleURL)
	}

	if cfg.Peers.Enabled {
		m.peers = newPeerExchange(s, cfg.Peers)
		// Peer endpoints authenticate the relay token themselves; management
		// tokens are rejected there, and operators use the merged view.
		s.RegisterAPIHandler("GET "+peerStatePath, core.WithSelfAuthentication(http.HandlerFunc(m.peers.handlePeerState)))
		s.RegisterAPIHandler("GET "+peerEventsPath, core.WithSelfAuthentication(http.HandlerFunc(m.peers.handlePeerEvents)))
		s.RegisterAPIHandler("GET "+aiEventsPath, core.WithAPIPermission("cluster:read", http.HandlerFunc(m.peers.handleAIEvents)))
		m.peers.start()
		slog.Info("cluster peers enabled", "module", "cluster",
			"members", len(cfg.Peers.Members), "node", m.peers.nodeID(),
			"sync_interval", cfg.Peers.SyncInterval, "event_buffer", cfg.Peers.EventBuffer)
	}

	return nil
}

// Hooks returns event hooks for both forward and origin managers.
func (m *Module) Hooks() []core.HookRegistration {
	var hooks []core.HookRegistration
	if m.server != nil && m.server.Config().Cluster.RelayToken != "" {
		hooks = append(hooks, m.relayMarkerHooks()...)
		m.markerRegistered.Store(true)
	}
	if m.forward != nil {
		hooks = append(hooks, m.forward.Hooks()...)
	}
	if m.origin != nil {
		hooks = append(hooks, m.origin.Hooks()...)
	}
	if m.peers != nil {
		hooks = append(hooks, m.peers.hooks()...)
	}
	return hooks
}

// relayMarkerHooks annotate verified cluster relay publishes and plays. They
// run before authentication and quota so both observe the annotation.
func (m *Module) relayMarkerHooks() []core.HookRegistration {
	return []core.HookRegistration{
		{
			Event:    core.EventPublish,
			Mode:     core.HookSync,
			Priority: 5,
			Consumer: "cluster-relay-marker",
			Handler:  m.markRelayPublish,
		},
		{
			Event:    core.EventSubscribe,
			Mode:     core.HookSync,
			Priority: 5,
			Consumer: "cluster-relay-marker",
			Handler:  m.markRelayPlay,
		},
	}
}

// OnReload updates scheduling, retry, idle, and health policies for new relay
// attempts. Transport settings, port ranges, pool capacity, and module
// enablement remain restart-required. Peer management credentials are resolved
// from the server config for each signaling request and rotate independently.
func (m *Module) OnReload(s *core.Server) error {
	cfg := s.Config().Cluster
	if m.health != nil {
		m.health.UpdateConfig(cfg.HealthCheck)
	}
	if m.forward != nil {
		m.forward.UpdatePolicy(cfg.Forward, cfg.AllowedHosts, m.health, cfg.RelayToken)
	}
	// relay_token is hot; add the marker hook when it first becomes set.
	if cfg.RelayToken != "" && !m.markerRegistered.Swap(true) {
		for _, hook := range m.relayMarkerHooks() {
			s.GetEventBus().Register(hook)
		}
	}
	if m.origin != nil {
		m.origin.UpdatePolicy(cfg.Origin, cfg.AllowedHosts, m.health)
		m.origin.SetRelayToken(cfg.RelayToken)
	}
	if m.peers != nil {
		m.peers.setMembers(cfg.Peers.Members)
	}
	return nil
}

// Close shuts down both forward and origin managers.
func (m *Module) Close() error {
	m.close.Do(func() {
		if m.peers != nil {
			m.peers.stop()
		}
		if m.forward != nil {
			m.forward.Close()
		}
		if m.origin != nil {
			m.origin.Close()
		}
		if m.health != nil {
			m.health.Close()
		}
		if m.registry != nil {
			m.registry.Close()
		}
	})
	return nil
}

// RelayMetrics returns the module's relay collector, if initialized.
func (m *Module) RelayMetrics() *RelayMetrics { return m.metrics }

// PrometheusCollectors exposes cluster collectors to the metrics module
// without registering them globally.
func (m *Module) PrometheusCollectors() []prometheus.Collector {
	if m.metrics == nil {
		return nil
	}
	return []prometheus.Collector{m.metrics}
}

// ClusterPeersEnabled implements core.ClusterQuotaSource.
func (m *Module) ClusterPeersEnabled() bool { return m.peers != nil }

// PeerTenantUsage implements core.ClusterQuotaSource: the sum of the usage
// fresh peers last reported for a tenant.
func (m *Module) PeerTenantUsage(tenant string) core.QuotaUsage {
	if m.peers == nil {
		return core.QuotaUsage{}
	}
	return m.peers.tenantUsage(tenant)
}

// PeerSyncStatus implements core.ClusterQuotaSource.
func (m *Module) PeerSyncStatus() []core.ClusterPeerStatus {
	if m.peers == nil {
		return nil
	}
	return m.peers.syncStatus()
}

// ClusterAIEventsEnabled implements core.ClusterAIEventReader.
func (m *Module) ClusterAIEventsEnabled() bool { return m.peers != nil }

// ClusterAIEvents implements core.ClusterAIEventReader.
func (m *Module) ClusterAIEvents(ctx context.Context, query core.ClusterAIEventQuery) (core.ClusterAIEventList, error) {
	if m.peers == nil {
		return core.ClusterAIEventList{}, core.ErrClusterPeersDisabled
	}
	if query.Limit <= 0 || query.Limit > maxAIEventLimit {
		query.Limit = defaultAIEventLimit
	}
	return m.peers.aggregate(ctx, query), nil
}

// ForwardManager returns the forward manager, if enabled.
func (m *Module) ForwardManager() *ForwardManager {
	return m.forward
}

// OriginManager returns the origin manager, if enabled.
func (m *Module) OriginManager() *OriginManager {
	return m.origin
}

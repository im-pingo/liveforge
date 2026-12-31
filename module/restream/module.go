// Package restream pushes publishing streams to external RTMP, RTMPS, and SRT
// destinations. Destinations may target platform presets (YouTube, Twitch,
// Facebook), custom URLs with stream placeholders, backup URLs for failover,
// and AI-dubbed companion streams. Media is forwarded by the cluster relay
// transports without transcoding.
package restream

import (
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

const (
	apiPrefix = "/api/v1/restream"

	// maxStatusPushes bounds the pushes returned by the status endpoint.
	maxStatusPushes = 256
)

// Module owns restream configuration, publish lifecycle hooks, and the status
// endpoint. Restream destinations are restart-required configuration.
type Module struct {
	server    *core.Server
	cfg       atomic.Pointer[config.RestreamConfig]
	manager   *Manager
	metrics   *restreamMetrics
	closeOnce sync.Once
}

// NewModule creates a restream module. It is inert until Init loads an enabled
// restream section.
func NewModule() *Module { return &Module{} }

// Name returns the module name.
func (m *Module) Name() string { return "restream" }

// Init stores the configuration, builds destinations, and registers the
// status endpoint.
func (m *Module) Init(s *core.Server) error {
	m.server = s
	cfg := s.Config().Restream
	m.cfg.Store(&cfg)
	m.metrics = newRestreamMetrics()
	m.manager = newManager(s, &cfg, m.metrics)
	registerAPI(s, m)
	if cfg.Enabled {
		slog.Info("restream enabled", "module", "restream",
			"destinations", len(cfg.Destinations),
			"stream_pattern", cfg.StreamPattern,
			"max_destinations_per_stream", m.manager.maxPerStream)
	} else {
		slog.Info("restream disabled", "module", "restream")
	}
	return nil
}

// Hooks starts pushes when a stream publishes and stops them when it ends.
func (m *Module) Hooks() []core.HookRegistration {
	return []core.HookRegistration{
		{Event: core.EventPublish, Mode: core.HookAsync, Priority: 100, Consumer: "restream", Handler: m.onPublish},
		{Event: core.EventPublishStop, Mode: core.HookAsync, Priority: 100, Consumer: "restream", Handler: m.onPublishStop},
	}
}

func (m *Module) onPublish(ctx *core.EventContext) error {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled || m.manager == nil {
		return nil
	}
	stream, ok := m.server.StreamHub().Find(ctx.StreamKey)
	if !ok || stream.State() == core.StreamStateDestroying {
		return nil
	}
	snapshot := stream.StartupSnapshot()
	publisherID := ctx.PublisherID
	if publisherID == "" {
		publisherID = snapshot.PublisherID
	}
	if publisherID != "" && snapshot.PublisherID != "" && publisherID != snapshot.PublisherID {
		return nil
	}

	dests := m.manager.resolveDestinations(ctx.StreamKey)
	if len(dests) == 0 {
		return nil
	}
	if err := m.allowRestream(ctx.StreamKey, len(dests)); err != nil {
		slog.Warn("restream rejected by tenant quota", "module", "restream",
			"stream", ctx.StreamKey, "destinations", len(dests), "error", err)
		m.manager.noteRejected()
		return nil
	}
	m.manager.startOrReplace(ctx.StreamKey, publisherID, stream, snapshot.Generation, dests)
	return nil
}

func (m *Module) onPublishStop(ctx *core.EventContext) error {
	if m.manager == nil {
		return nil
	}
	m.manager.stopStream(ctx.StreamKey, ctx.PublisherID)
	return nil
}

// restreamQuota is the optional quota-module admission hook. Quota is
// resolved through ModuleByName("quota"); a module that does not implement it
// leaves restreaming unlimited.
type restreamQuota interface {
	AllowRestream(streamKey string, destinations int) error
}

func (m *Module) allowRestream(streamKey string, destinations int) error {
	quota, ok := m.server.ModuleByName("quota").(restreamQuota)
	if !ok {
		return nil
	}
	return quota.AllowRestream(streamKey, destinations)
}

// Close stops every active push.
func (m *Module) Close() error {
	m.closeOnce.Do(func() {
		if m.manager != nil {
			m.manager.close()
		}
	})
	return nil
}

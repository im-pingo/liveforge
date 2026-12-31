// Package logpublisher is a minimal LiveForge module example. It counts
// publish, unpublish, and subscribe lifecycle events and exposes the counters
// on the management API.
//
// It implements core.Module and is compiled into the server binary; LiveForge
// has no out-of-tree plugin loading. See docs/recipes/module-development.md
// for the full contract and how to register a module in cmd/liveforge/main.go.
package logpublisher

import (
	"encoding/json"
	"net/http"
	"sync"

	"github.com/im-pingo/liveforge/core"
)

// Compile-time check that Module satisfies core.Module.
var _ core.Module = (*Module)(nil)

// statsPath is the management endpoint registered by the module.
const statsPath = "GET /api/v1/modules/logpublisher/stats"

// Stats is the JSON payload returned by the module's management endpoint.
type Stats struct {
	Publishes   uint64 `json:"publishes"`
	Unpublishes uint64 `json:"unpublishes"`
	Subscribes  uint64 `json:"subscribes"`
	LastStream  string `json:"last_stream"`
}

// Module counts lifecycle events delivered through the server event bus.
type Module struct {
	mu          sync.Mutex
	publishes   uint64
	unpublishes uint64
	subscribes  uint64
	lastStream  string
}

// NewModule creates a logpublisher module with zeroed counters.
func NewModule() *Module {
	return &Module{}
}

// Name returns the module name.
func (m *Module) Name() string { return "logpublisher" }

// Init registers the module's management endpoint. Hooks returned by Hooks
// are registered by the server after Init succeeds.
func (m *Module) Init(s *core.Server) error {
	s.RegisterAPIHandler(statsPath, core.WithAPIPermission("server:read", http.HandlerFunc(m.handleStats)))
	return nil
}

// Hooks binds the module to publish lifecycle events. Publish and publish-stop
// hooks share one Consumer so the event bus delivers them in order on a
// per-publisher lane; the subscribe hook is synchronous and only updates an
// in-memory counter, so it never blocks the subscriber path.
func (m *Module) Hooks() []core.HookRegistration {
	return []core.HookRegistration{
		{
			Event:    core.EventPublish,
			Mode:     core.HookAsync,
			Priority: 100,
			Consumer: "logpublisher",
			Handler:  m.handlePublish,
		},
		{
			Event:    core.EventPublishStop,
			Mode:     core.HookAsync,
			Priority: 100,
			Consumer: "logpublisher",
			Handler:  m.handlePublishStop,
		},
		{
			Event:    core.EventSubscribe,
			Mode:     core.HookSync,
			Priority: 100,
			Handler:  m.handleSubscribe,
		},
	}
}

// Close releases module resources. This example holds no external resources.
func (m *Module) Close() error { return nil }

func (m *Module) handlePublish(ctx *core.EventContext) error {
	m.mu.Lock()
	m.publishes++
	m.lastStream = ctx.StreamKey
	m.mu.Unlock()
	return nil
}

func (m *Module) handlePublishStop(ctx *core.EventContext) error {
	m.mu.Lock()
	m.unpublishes++
	m.mu.Unlock()
	return nil
}

func (m *Module) handleSubscribe(ctx *core.EventContext) error {
	m.mu.Lock()
	m.subscribes++
	m.mu.Unlock()
	return nil
}

// snapshot returns a copy of the counters under the lock.
func (m *Module) snapshot() Stats {
	m.mu.Lock()
	defer m.mu.Unlock()
	return Stats{
		Publishes:   m.publishes,
		Unpublishes: m.unpublishes,
		Subscribes:  m.subscribes,
		LastStream:  m.lastStream,
	}
}

func (m *Module) handleStats(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(m.snapshot())
}

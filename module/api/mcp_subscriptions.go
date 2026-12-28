package api

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/im-pingo/liveforge/core"
)

const (
	mcpSubscriptionHookConsumer = "api-mcp"
	mcpSubscriptionHookPriority = 200
	mcpNotifyTimeout            = 5 * time.Second
)

// mcpSubscriptionHub tracks the per-request MCP servers that serve an open
// subscriptions/listen stream so event-bus hooks can deliver
// notifications/resources/updated. The endpoint runs in stateless mode, so each
// POST gets a fresh *mcp.Server and session; the hub keys listeners by the
// server instance that owns the listen stream.
type mcpSubscriptionHub struct {
	mu        sync.Mutex
	listeners map[string]map[*mcp.Server]struct{}
}

func newMCPSubscriptionHub() *mcpSubscriptionHub {
	return &mcpSubscriptionHub{listeners: make(map[string]map[*mcp.Server]struct{})}
}

// attach registers srv for every supported URI in uris and returns the cleanup
// that removes it when the listen stream ends.
func (h *mcpSubscriptionHub) attach(srv *mcp.Server, uris []string) func() {
	if h == nil || srv == nil || len(uris) == 0 {
		return func() {}
	}
	accepted := make([]string, 0, len(uris))
	h.mu.Lock()
	for _, uri := range uris {
		if !supportedMCPSubscriptionURI(uri) {
			continue
		}
		if h.listeners[uri] == nil {
			h.listeners[uri] = make(map[*mcp.Server]struct{})
		}
		h.listeners[uri][srv] = struct{}{}
		accepted = append(accepted, uri)
	}
	h.mu.Unlock()
	if len(accepted) == 0 {
		return func() {}
	}
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, uri := range accepted {
			delete(h.listeners[uri], srv)
			if len(h.listeners[uri]) == 0 {
				delete(h.listeners, uri)
			}
		}
	}
}

// detach removes srv from one URI's listeners when its subscription ends.
func (h *mcpSubscriptionHub) detach(srv *mcp.Server, uri string) {
	if h == nil || srv == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.listeners[uri], srv)
	if len(h.listeners[uri]) == 0 {
		delete(h.listeners, uri)
	}
}

// notify sends notifications/resources/updated for uri to every attached
// server.
func (h *mcpSubscriptionHub) notify(uri string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	servers := make([]*mcp.Server, 0, len(h.listeners[uri]))
	for srv := range h.listeners[uri] {
		servers = append(servers, srv)
	}
	h.mu.Unlock()
	for _, srv := range servers {
		func() {
			ctx, cancel := context.WithTimeout(context.Background(), mcpNotifyTimeout)
			defer cancel()
			_ = srv.ResourceUpdated(ctx, &mcp.ResourceUpdatedNotificationParams{URI: uri})
		}()
	}
}

// supportedMCPSubscriptionURI reports whether subscriptions/listen may name uri.
func supportedMCPSubscriptionURI(uri string) bool {
	switch uri {
	case mcpResourceStreams, mcpResourceCaptures:
		return true
	}
	for _, prefix := range []string{mcpResourceStreamsPrefix, mcpResourceTranscriptsPrefix, mcpResourceCapturesPrefix} {
		if strings.HasPrefix(uri, prefix) && len(uri) > len(prefix) {
			return true
		}
	}
	return false
}

// registerMCPSubscriptionHooks forwards stream, capture, and transcript events
// to MCP resource subscribers.
func registerMCPSubscriptionHooks(s *core.Server, hub *mcpSubscriptionHub) {
	if s == nil || hub == nil {
		return
	}
	bus := s.GetEventBus()
	for _, event := range []core.EventType{core.EventStreamCreate, core.EventStreamDestroy, core.EventPublish, core.EventPublishStop} {
		bus.Register(core.HookRegistration{
			Event:    event,
			Mode:     core.HookAsync,
			Priority: mcpSubscriptionHookPriority,
			Consumer: mcpSubscriptionHookConsumer,
			Handler: func(ctx *core.EventContext) error {
				hub.notify(mcpResourceStreams)
				if ctx != nil && ctx.StreamKey != "" {
					hub.notify(mcpResourceStreamsPrefix + ctx.StreamKey)
				}
				return nil
			},
		})
	}
	bus.Register(core.HookRegistration{
		Event:    core.EventCapture,
		Mode:     core.HookAsync,
		Priority: mcpSubscriptionHookPriority,
		Consumer: mcpSubscriptionHookConsumer,
		Handler: func(ctx *core.EventContext) error {
			hub.notify(mcpResourceCaptures)
			if ctx != nil {
				if id, ok := ctx.Extra["capture_id"].(string); ok && id != "" {
					hub.notify(mcpResourceCapturesPrefix + id)
				}
			}
			return nil
		},
	})
	bus.Register(core.HookRegistration{
		Event:    core.EventTranscript,
		Mode:     core.HookAsync,
		Priority: mcpSubscriptionHookPriority,
		Consumer: mcpSubscriptionHookConsumer,
		Handler: func(ctx *core.EventContext) error {
			if ctx != nil && ctx.StreamKey != "" {
				hub.notify(mcpResourceTranscriptsPrefix + ctx.StreamKey)
			}
			return nil
		},
	})
}

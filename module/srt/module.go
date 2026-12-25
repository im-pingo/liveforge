package srt

import (
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	gosrt "github.com/datarhei/gosrt"
	"github.com/im-pingo/liveforge/core"
)

// Module implements core.Module for the SRT protocol.
type Module struct {
	server   *core.Server
	hub      *core.StreamHub
	eventBus *core.EventBus
	srtSrv   *gosrt.Server
	wg       sync.WaitGroup
	closing  chan struct{}

	pubsMu sync.Mutex
	pubs   map[string]*Publisher // streamKey -> publisher

	// relayConns records publish connections whose stream ID carried a
	// verified cluster relay marker, keyed by publisher ID, between the
	// connect callback and the publish handler. Entries are consumed by the
	// publish handler and expire if the handshake never completes.
	relayMu    sync.Mutex
	relayConns map[string]time.Time
}

// relayConnectionTTL bounds how long a verified relay marker waits for its
// SRT handshake to complete.
const relayConnectionTTL = 30 * time.Second

// subscriberRelayKey identifies a subscribing connection between the connect
// callback and the subscribe handler.
func subscriberRelayKey(streamKey string, socketID, peerSocketID uint32) string {
	return fmt.Sprintf("srt-sub-%s-%d-%d", streamKey, socketID, peerSocketID)
}

func (m *Module) markRelayConnection(publisherID string) {
	m.relayMu.Lock()
	defer m.relayMu.Unlock()
	now := time.Now()
	if m.relayConns == nil {
		m.relayConns = make(map[string]time.Time)
	}
	for id, expires := range m.relayConns {
		if now.After(expires) {
			delete(m.relayConns, id)
		}
	}
	m.relayConns[publisherID] = now.Add(relayConnectionTTL)
}

func (m *Module) takeRelayConnection(publisherID string) bool {
	m.relayMu.Lock()
	defer m.relayMu.Unlock()
	expires, ok := m.relayConns[publisherID]
	delete(m.relayConns, publisherID)
	return ok && time.Now().Before(expires)
}

// NewModule creates a new SRT module.
func NewModule() *Module {
	return &Module{
		closing: make(chan struct{}),
		pubs:    make(map[string]*Publisher),
	}
}

// Name returns the module name.
func (m *Module) Name() string { return "srt" }

// Init initializes the SRT module and starts the listener.
func (m *Module) Init(s *core.Server) error {
	m.server = s
	m.eventBus = s.GetEventBus()
	m.hub = s.StreamHub()

	cfg := s.Config()

	srtConfig := gosrt.DefaultConfig()
	srtConfig.ReceiverLatency = time.Duration(cfg.SRT.Latency) * time.Millisecond
	srtConfig.PeerLatency = time.Duration(cfg.SRT.Latency) * time.Millisecond

	if cfg.SRT.Passphrase != "" {
		srtConfig.Passphrase = cfg.SRT.Passphrase
		if cfg.SRT.PBKeyLen > 0 {
			srtConfig.PBKeylen = cfg.SRT.PBKeyLen
		}
	}

	m.srtSrv = &gosrt.Server{
		Addr:            cfg.SRT.Listen,
		Config:          &srtConfig,
		HandleConnect:   m.handleConnect,
		HandlePublish:   m.handlePublish,
		HandleSubscribe: m.handleSubscribe,
	}

	if err := m.srtSrv.Listen(); err != nil {
		return fmt.Errorf("SRT listen on %s: %w", cfg.SRT.Listen, err)
	}

	slog.Info("listening", "module", "srt", "addr", cfg.SRT.Listen, "latency_ms", cfg.SRT.Latency)

	m.wg.Add(1)
	go m.serveLoop()

	return nil
}

// Hooks returns hook registrations (none for SRT).
func (m *Module) Hooks() []core.HookRegistration { return nil }

// Close stops the SRT module.
func (m *Module) Close() error {
	select {
	case <-m.closing:
	default:
		close(m.closing)
	}
	if m.srtSrv != nil {
		m.srtSrv.Shutdown()
	}
	m.wg.Wait()
	slog.Info("stopped", "module", "srt")
	return nil
}

func (m *Module) serveLoop() {
	defer m.wg.Done()
	if err := m.srtSrv.Serve(); err != nil && err != gosrt.ErrServerClosed {
		slog.Error("serve error", "module", "srt", "error", err)
	}
}

// parseStreamID parses the SRT stream ID into mode and stream key.
// Supported formats:
//   - "publish:/live/stream1"  → publish, "live/stream1"
//   - "subscribe:/live/stream1" → subscribe, "live/stream1"
//   - "#!::r=/live/stream1,m=publish" → publish, "live/stream1"
//   - "/live/stream1" → subscribe (default), "live/stream1"
func parseStreamID(streamID string) (mode string, streamKey string) {
	// Format: "mode:path" (e.g., "publish:/live/stream1")
	if strings.HasPrefix(streamID, "publish:") {
		return "publish", normalizeStreamKey(strings.TrimPrefix(streamID, "publish:"))
	}
	if strings.HasPrefix(streamID, "subscribe:") {
		return "subscribe", normalizeStreamKey(strings.TrimPrefix(streamID, "subscribe:"))
	}

	// Format: "#!::key=value,key=value" (SRT Access Control)
	if strings.HasPrefix(streamID, "#!::") {
		params := strings.TrimPrefix(streamID, "#!::")
		var resource, modeVal string
		for _, kv := range strings.Split(params, ",") {
			parts := strings.SplitN(kv, "=", 2)
			if len(parts) != 2 {
				continue
			}
			switch parts[0] {
			case "r":
				resource = parts[1]
			case "m":
				modeVal = parts[1]
			}
		}
		if modeVal == "" {
			modeVal = "subscribe"
		}
		return modeVal, normalizeStreamKey(resource)
	}

	// Default: treat as subscribe with the streamID as path
	return "subscribe", normalizeStreamKey(streamID)
}

// streamIDParams returns the query parameters of a mode:path stream ID, such
// as "publish:/live/cam?cluster_relay=..."; other formats carry none.
func streamIDParams(streamID string) map[string]string {
	raw := streamID
	switch {
	case strings.HasPrefix(raw, "publish:"):
		raw = strings.TrimPrefix(raw, "publish:")
	case strings.HasPrefix(raw, "subscribe:"):
		raw = strings.TrimPrefix(raw, "subscribe:")
	default:
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.RawQuery == "" {
		return nil
	}
	params := make(map[string]string)
	for key, values := range u.Query() {
		if len(values) > 0 {
			params[key] = values[0]
		}
	}
	return params
}

// normalizeStreamKey strips leading slash and URL query parameters.
func normalizeStreamKey(raw string) string {
	// Parse as URL to strip query string
	if u, err := url.Parse(raw); err == nil {
		raw = u.Path
	}
	return strings.TrimPrefix(raw, "/")
}

// handleConnect is the SRT server callback for incoming connections.
func (m *Module) handleConnect(req gosrt.ConnRequest) gosrt.ConnType {
	if !m.server.AcquireConn() {
		slog.Warn("max connections reached", "module", "srt", "remote", req.RemoteAddr())
		return gosrt.REJECT
	}

	streamID := req.StreamId()
	mode, streamKey := parseStreamID(streamID)

	if streamKey == "" {
		slog.Warn("empty stream key", "module", "srt", "remote", req.RemoteAddr())
		m.server.ReleaseConn()
		return gosrt.REJECT
	}

	cfg := m.server.Config()
	if req.IsEncrypted() && cfg.SRT.Passphrase != "" {
		if err := req.SetPassphrase(cfg.SRT.Passphrase); err != nil {
			slog.Warn("passphrase mismatch", "module", "srt", "remote", req.RemoteAddr(), "error", err)
			m.server.ReleaseConn()
			return gosrt.REJECT
		}
	}

	switch mode {
	case "publish":
		// Fire EventPublish via event bus for auth check
		ctx := &core.EventContext{
			StreamKey:   streamKey,
			PublisherID: publisherID(streamKey, req.SocketId(), req.PeerSocketId()),
			Protocol:    "srt",
			RemoteAddr:  req.RemoteAddr().String(),
			Params:      streamIDParams(streamID),
		}
		if err := m.eventBus.EmitSync(core.EventPublish, ctx); err != nil {
			slog.Warn("publish auth rejected", "module", "srt", "stream", streamKey, "error", err)
			m.server.ReleaseConn()
			return gosrt.REJECT
		}
		if core.IsClusterRelayEvent(ctx) {
			m.markRelayConnection(ctx.PublisherID)
		}
		return gosrt.PUBLISH

	case "subscribe", "request":
		ctx := &core.EventContext{
			StreamKey:  streamKey,
			Protocol:   "srt",
			RemoteAddr: req.RemoteAddr().String(),
			Params:     streamIDParams(streamID),
		}
		if err := m.eventBus.EmitSync(core.EventSubscribe, ctx); err != nil {
			slog.Warn("subscribe auth rejected", "module", "srt", "stream", streamKey, "error", err)
			m.server.ReleaseConn()
			return gosrt.REJECT
		}
		if core.IsClusterRelayEvent(ctx) {
			m.markRelayConnection(subscriberRelayKey(streamKey, req.SocketId(), req.PeerSocketId()))
		}
		return gosrt.SUBSCRIBE

	default:
		slog.Warn("unknown mode", "module", "srt", "mode", mode, "remote", req.RemoteAddr())
		m.server.ReleaseConn()
		return gosrt.REJECT
	}
}

// handlePublish is the SRT server callback for publishing connections.
func (m *Module) handlePublish(conn gosrt.Conn) {
	defer m.server.ReleaseConn()
	defer conn.Close()

	_, streamKey := parseStreamID(conn.StreamId())
	if streamKey == "" {
		return
	}

	pub := NewPublisher(conn, streamKey, m.hub, m.eventBus)
	// The connect callback keys the marker by the connection-level ID; the
	// publisher ID adds a per-publisher sequence.
	pub.relay = m.takeRelayConnection(publisherID(streamKey, conn.SocketId(), conn.PeerSocketId()))

	m.pubsMu.Lock()
	if _, exists := m.pubs[streamKey]; exists {
		m.pubsMu.Unlock()
		slog.Warn("stream already publishing", "module", "srt", "stream", streamKey)
		return
	}
	m.pubs[streamKey] = pub
	m.pubsMu.Unlock()

	defer func() {
		m.pubsMu.Lock()
		delete(m.pubs, streamKey)
		m.pubsMu.Unlock()
	}()

	slog.Info("publish start", "module", "srt", "stream", streamKey, "remote", conn.RemoteAddr())
	pub.Run()
	slog.Info("publish stop", "module", "srt", "stream", streamKey)
}

// handleSubscribe is the SRT server callback for subscribing connections.
func (m *Module) handleSubscribe(conn gosrt.Conn) {
	defer m.server.ReleaseConn()
	defer conn.Close()

	_, streamKey := parseStreamID(conn.StreamId())
	if streamKey == "" {
		return
	}

	sub := NewSubscriber(conn, streamKey, m.hub, m.eventBus, m.server.Config().SRT.SkipTracker)
	sub.relay = m.takeRelayConnection(subscriberRelayKey(streamKey, conn.SocketId(), conn.PeerSocketId()))

	slog.Info("subscribe start", "module", "srt", "stream", streamKey, "remote", conn.RemoteAddr())
	sub.Run()
	slog.Info("subscribe stop", "module", "srt", "stream", streamKey)
}

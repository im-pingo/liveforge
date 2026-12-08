package voiceai

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

const (
	apiPrefix    = "/api/v1/voiceai"
	hookConsumer = "voiceai"
)

// Module bridges inbound SIP call audio to an external duplex voice backend.
// It never runs ASR, an LLM, or TTS in-process: call audio leaves as PCM16
// over WebSocket and returned PCM is encoded back into the call.
type Module struct {
	server  *core.Server
	gateway audioBridge
	cfg     atomic.Pointer[config.VoiceAIConfig]

	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	bridges map[string]*bridge
	closing bool
	wg      sync.WaitGroup

	active     atomic.Int64
	framesSent atomic.Uint64
	bytesSent  atomic.Uint64
	playback   atomic.Uint64
	clears     atomic.Uint64
	dropped    atomic.Uint64
	lastError  atomic.Value
}

// Status is the bounded operator view of the voice bridge.
type Status struct {
	Enabled        bool   `json:"enabled"`
	Endpoint       string `json:"endpoint,omitempty"`
	StreamPattern  string `json:"stream_pattern"`
	ActiveCalls    int    `json:"active_calls"`
	FramesSent     uint64 `json:"frames_sent"`
	BytesSent      uint64 `json:"bytes_sent"`
	PlaybackFrames uint64 `json:"playback_frames"`
	Clears         uint64 `json:"clears"`
	Dropped        uint64 `json:"dropped"`
	LastError      string `json:"last_error,omitempty"`
}

// NewModule creates a voice AI module bound to the SIP gateway audio bridge.
func NewModule(gateway audioBridge) *Module {
	ctx, cancel := context.WithCancel(context.Background())
	m := &Module{
		gateway: gateway,
		bridges: make(map[string]*bridge),
		ctx:     ctx,
		cancel:  cancel,
	}
	m.lastError.Store("")
	return m
}

// Name returns the module name.
func (m *Module) Name() string { return "voiceai" }

// Init binds the module to the server and publishes its status endpoint.
func (m *Module) Init(s *core.Server) error {
	m.server = s
	cfg := s.Config().VoiceAI
	m.cfg.Store(&cfg)
	s.RegisterAPIHandler("GET "+apiPrefix+"/status", core.WithAPIPermission("server:read", http.HandlerFunc(m.handleStatus)))
	slog.Info("enabled", "module", "voiceai", "endpoint", redactEndpoint(cfg.Endpoint),
		"pattern", cfg.StreamPattern, "queue", cfg.QueueSize)
	return nil
}

// Hooks returns async publish lifecycle hooks.
func (m *Module) Hooks() []core.HookRegistration {
	return []core.HookRegistration{
		{
			Event:    core.EventPublish,
			Mode:     core.HookAsync,
			Priority: 55,
			Consumer: hookConsumer,
			Handler:  m.onPublish,
		},
		{
			Event:    core.EventPublishStop,
			Mode:     core.HookAsync,
			Priority: 55,
			Consumer: hookConsumer,
			Handler:  m.onPublishStop,
		},
	}
}

// PrepareReload constructs the candidate policy before any module mutates.
func (m *Module) PrepareReload(s *core.Server) (func(), error) {
	cfg := s.Config().VoiceAI
	return func() { m.cfg.Store(&cfg) }, nil
}

// OnReload applies policy changes to new calls.
func (m *Module) OnReload(s *core.Server) error {
	commit, err := m.PrepareReload(s)
	if err != nil {
		return err
	}
	commit()
	return nil
}

// Close stops all bridges and waits for their goroutines.
func (m *Module) Close() error {
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return nil
	}
	m.closing = true
	bridges := make([]*bridge, 0, len(m.bridges))
	for _, b := range m.bridges {
		bridges = append(bridges, b)
	}
	m.mu.Unlock()

	for _, b := range bridges {
		b.stop()
	}
	for _, b := range bridges {
		b.wait()
	}
	m.wg.Wait()
	m.cancel()
	return nil
}

func (m *Module) onPublish(ctx *core.EventContext) error {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled || m.gateway == nil || !matchPattern(cfg.StreamPattern, ctx.StreamKey) {
		return nil
	}
	stream, ok := m.server.StreamHub().Find(ctx.StreamKey)
	if !ok {
		return nil
	}
	publisherID := ctx.PublisherID
	if publisherID == "" {
		if pub := stream.Publisher(); pub != nil {
			publisherID = pub.ID()
		}
	}
	if publisherID == "" {
		return nil
	}

	key := ctx.StreamKey
	for {
		m.mu.Lock()
		if m.closing {
			m.mu.Unlock()
			return nil
		}
		if existing := m.bridges[key]; existing != nil {
			if existing.publisherID == publisherID {
				m.mu.Unlock()
				return nil
			}
			existing.stop()
			m.mu.Unlock()
			existing.wait()
			continue
		}
		b := newBridge(m, stream, key, publisherID, *cfg)
		b.onDone = func() {
			m.mu.Lock()
			if m.bridges[key] == b {
				delete(m.bridges, key)
			}
			m.mu.Unlock()
			m.active.Add(-1)
		}
		m.bridges[key] = b
		m.active.Add(1)
		m.wg.Add(1)
		m.mu.Unlock()
		go func() {
			defer m.wg.Done()
			b.run()
		}()
		return nil
	}
}

func (m *Module) onPublishStop(ctx *core.EventContext) error {
	m.mu.Lock()
	b := m.bridges[ctx.StreamKey]
	if b != nil && ctx.PublisherID != "" && b.publisherID != "" && b.publisherID != ctx.PublisherID {
		b = nil
	}
	if b != nil {
		b.stop()
	}
	m.mu.Unlock()
	if b != nil {
		b.wait()
	}
	return nil
}

func (m *Module) status() Status {
	cfg := m.cfg.Load()
	st := Status{}
	if cfg != nil {
		st.Enabled = cfg.Enabled
		st.Endpoint = redactEndpoint(cfg.Endpoint)
		st.StreamPattern = cfg.StreamPattern
	}
	st.ActiveCalls = int(m.active.Load())
	st.FramesSent = m.framesSent.Load()
	st.BytesSent = m.bytesSent.Load()
	st.PlaybackFrames = m.playback.Load()
	st.Clears = m.clears.Load()
	st.Dropped = m.dropped.Load()
	if value, ok := m.lastError.Load().(string); ok {
		st.LastError = value
	}
	return st
}

func (m *Module) handleStatus(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(m.status())
}

func (m *Module) setLastError(message string) {
	if len(message) > 512 {
		message = message[:512]
	}
	m.lastError.Store(message)
}

func matchPattern(pattern, streamKey string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" || pattern == "*" {
		return true
	}
	matched, err := path.Match(pattern, streamKey)
	return err == nil && matched
}

// redactEndpoint keeps scheme, host, and path while removing userinfo, query
// strings, and fragments that may carry credentials.
func redactEndpoint(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String()
}

var (
	_ core.Reloadable     = (*Module)(nil)
	_ core.ReloadPreparer = (*Module)(nil)
)

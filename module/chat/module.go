// Package chat implements the optional viewer interaction channel: a bounded
// per-stream WebSocket chat with likes and a pinned product card, bot and
// system messages posted through the management API, and blocked-word plus
// optional external moderation. Reply generation and classification run
// outside the process; LiveForge only bounds, filters, and fans out text.
package chat

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/authtoken"
)

const (
	hookConsumer             = "chat"
	tokenAction              = "chat"
	likeFlushInterval        = time.Second
	closeWaitTimeout         = 5 * time.Second
	defaultModerationTimeout = 2 * time.Second
	maxLastErrorBytes        = 512
)

var errDisabled = errors.New("chat is disabled")

// Module is the viewer chat module.
type Module struct {
	server *core.Server
	cfg    atomic.Pointer[config.ChatConfig]
	hub    *hub
	ctx    context.Context
	cancel context.CancelFunc
	conns  sync.WaitGroup
	loops  sync.WaitGroup

	httpClient      *http.Client
	moderationSlots chan struct{}

	accepted         atomic.Uint64
	botMessages      atomic.Uint64
	rateLimited      atomic.Uint64
	rejected         atomic.Uint64
	blocked          atomic.Uint64
	moderationErrors atomic.Uint64
	redactedMessages atomic.Uint64
	deleted          atomic.Uint64
	dropped          atomic.Uint64
	likesTotal       atomic.Uint64
	connRejected     atomic.Uint64

	errMu     sync.Mutex
	lastError string

	now func() time.Time
}

// Status is returned by GET /api/v1/chat/status.
type Status struct {
	Enabled             bool   `json:"enabled"`
	StreamPattern       string `json:"stream_pattern"`
	Access              string `json:"access"`
	Moderation          bool   `json:"moderation"`
	AnnounceHighlights  bool   `json:"announce_highlights"`
	Rooms               int    `json:"rooms"`
	Clients             int    `json:"clients"`
	Accepted            uint64 `json:"accepted"`
	BotMessages         uint64 `json:"bot_messages"`
	RateLimited         uint64 `json:"rate_limited"`
	Rejected            uint64 `json:"rejected"`
	Blocked             uint64 `json:"blocked"`
	Redacted            uint64 `json:"redacted"`
	ModerationErrors    uint64 `json:"moderation_errors"`
	Deleted             uint64 `json:"deleted"`
	Dropped             uint64 `json:"dropped"`
	Likes               uint64 `json:"likes"`
	ConnectionsRejected uint64 `json:"connections_rejected"`
	LastError           string `json:"last_error,omitempty"`
}

// NewModule creates the chat module.
func NewModule() *Module {
	return &Module{now: time.Now}
}

// Name returns the module name.
func (m *Module) Name() string { return "chat" }

// Init loads configuration, registers the viewer WebSocket and management
// routes, and starts the like coalescing loop.
func (m *Module) Init(s *core.Server) error {
	m.server = s
	cfg := s.Config().Chat
	m.cfg.Store(&cfg)
	m.hub = newHub()
	m.ctx, m.cancel = context.WithCancel(context.Background())
	// The classifier endpoint is operator-configured; redirects are not
	// followed so a verdict always comes from that endpoint.
	m.httpClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	m.moderationSlots = make(chan struct{}, moderationConcurrency)
	registerAPI(s, m)
	m.loops.Add(1)
	go m.likeLoop()
	slog.Info("enabled", "module", "chat", "stream_pattern", cfg.StreamPattern, "access", accessMode(&cfg),
		"moderation", strings.TrimSpace(cfg.Moderation.Endpoint) != "")
	return nil
}

// Hooks announces ready highlights in chat when chat.announce_highlights is on.
func (m *Module) Hooks() []core.HookRegistration {
	return []core.HookRegistration{{
		Event:    core.EventHighlight,
		Mode:     core.HookAsync,
		Priority: 70,
		Consumer: hookConsumer,
		Handler:  m.onHighlight,
	}}
}

// PrepareReload validates nothing beyond the shared config validation and
// keeps chat.enabled at its startup value; every other field is hot.
func (m *Module) PrepareReload(s *core.Server) (func(), error) {
	next := s.Config().Chat
	current := m.cfg.Load()
	if current != nil {
		next.Enabled = current.Enabled
	}
	return func() { m.cfg.Store(&next) }, nil
}

// OnReload applies hot chat policy to new connections and messages.
func (m *Module) OnReload(s *core.Server) error {
	commit, err := m.PrepareReload(s)
	if err != nil {
		return err
	}
	commit()
	return nil
}

// Close disconnects every client and waits briefly for handlers to exit.
func (m *Module) Close() error {
	if m.cancel == nil {
		return nil
	}
	clients := m.hub.close()
	for _, c := range clients {
		c.cancel()
	}
	m.cancel()
	done := make(chan struct{})
	go func() {
		m.conns.Wait()
		m.loops.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(closeWaitTimeout):
		slog.Warn("chat connections did not close before timeout", "module", "chat")
	}
	slog.Info("stopped", "module", "chat")
	return nil
}

func (m *Module) status() Status {
	cfg := m.cfg.Load()
	st := Status{
		Accepted:            m.accepted.Load(),
		BotMessages:         m.botMessages.Load(),
		RateLimited:         m.rateLimited.Load(),
		Rejected:            m.rejected.Load(),
		Blocked:             m.blocked.Load(),
		Redacted:            m.redactedMessages.Load(),
		ModerationErrors:    m.moderationErrors.Load(),
		Deleted:             m.deleted.Load(),
		Dropped:             m.dropped.Load(),
		Likes:               m.likesTotal.Load(),
		ConnectionsRejected: m.connRejected.Load(),
	}
	if cfg != nil {
		st.Enabled = cfg.Enabled
		st.StreamPattern = cfg.StreamPattern
		st.Access = accessMode(cfg)
		st.Moderation = strings.TrimSpace(cfg.Moderation.Endpoint) != ""
		st.AnnounceHighlights = cfg.AnnounceHighlights
	}
	if m.hub != nil {
		st.Rooms, st.Clients = m.hub.stats()
	}
	m.errMu.Lock()
	st.LastError = m.lastError
	m.errMu.Unlock()
	return st
}

func (m *Module) setLastError(err error) {
	if err == nil {
		return
	}
	m.errMu.Lock()
	m.lastError = truncateBytes(err.Error(), maxLastErrorBytes)
	m.errMu.Unlock()
}

// handleWebSocket admits one viewer connection on GET /chat/{stream_key...}.
func (m *Module) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled || m.ctx.Err() != nil {
		http.Error(w, errDisabled.Error(), http.StatusServiceUnavailable)
		return
	}
	key := r.PathValue("stream_key")
	if !validStreamKey(key) {
		http.Error(w, "invalid stream key", http.StatusBadRequest)
		return
	}
	if !matchPattern(cfg.StreamPattern, key) {
		m.connRejected.Add(1)
		http.Error(w, "chat is not enabled for this stream", http.StatusForbidden)
		return
	}
	if accessMode(cfg) == config.ChatAccessSigned {
		token := strings.TrimSpace(r.URL.Query().Get("token"))
		if token == "" {
			m.connRejected.Add(1)
			http.Error(w, "chat token required", http.StatusUnauthorized)
			return
		}
		if _, err := authtoken.Verify(cfg.TokenSecret, token, tokenAction, key, m.now()); err != nil {
			m.connRejected.Add(1)
			http.Error(w, "invalid chat token", http.StatusUnauthorized)
			return
		}
	}
	id := newID(clientIDPrefix)
	name := m.redact(cleanName(r.URL.Query().Get("name"), cfg.MaxNameBytes))
	if name == "" {
		name = "viewer-" + id[len(id)-4:]
	}
	ctx, cancel := context.WithCancel(m.ctx)
	c := &client{id: id, name: name, key: key, send: make(chan []byte, clientQueueDepth), ctx: ctx, cancel: cancel}
	now := m.now()
	joined, err := m.hub.join(key, c, cfg.MaxStreams, cfg.MaxClientsPerStream, cfg.HistorySize, now, func(view roomView) []byte {
		return encodeEvent(map[string]any{
			"type":       "welcome",
			"client_id":  id,
			"name":       name,
			"stream_key": key,
			"viewers":    view.Viewers,
			"likes":      view.Likes,
			"product":    view.Product,
			"history":    view.Messages,
			"limits": map[string]any{
				"max_message_bytes": cfg.MaxMessageBytes,
				"rate_limit":        cfg.RateLimit,
				"burst":             cfg.Burst,
			},
		})
	})
	if err != nil {
		cancel()
		m.connRejected.Add(1)
		status := http.StatusServiceUnavailable
		if errors.Is(err, errRoomFull) || errors.Is(err, errTooManyStreams) {
			status = http.StatusTooManyRequests
		}
		http.Error(w, err.Error(), status)
		return
	}
	m.conns.Add(1)
	defer m.conns.Done()
	defer func() { m.hub.leave(joined, c, m.now()) }()
	defer cancel()

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: cfg.AllowedOrigins})
	if err != nil {
		m.connRejected.Add(1)
		return
	}
	conn.SetReadLimit(int64(cfg.MaxMessageBytes)*4 + frameOverhead)
	c.conn = conn
	writerDone := make(chan struct{})
	go m.writeLoop(c, writerDone)
	m.readLoop(c, joined)
	cancel()
	<-writerDone
	if m.ctx.Err() != nil {
		_ = conn.Close(websocket.StatusGoingAway, "server shutdown")
		return
	}
	_ = conn.Close(websocket.StatusNormalClosure, "")
}

// ChatPageConfig reports whether viewers can join streamKey's chat room and
// whether joining needs a chat token. The watch page uses it to render the
// chat panel.
func (m *Module) ChatPageConfig(streamKey string) (enabled, signed bool) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled || m.ctx == nil || m.ctx.Err() != nil {
		return false, false
	}
	if !validStreamKey(streamKey) || !matchPattern(cfg.StreamPattern, streamKey) {
		return false, false
	}
	return true, accessMode(cfg) == config.ChatAccessSigned
}

// publish stores msg and broadcasts it to the room.
func (m *Module) publish(msg Message, cfg *config.ChatConfig) error {
	recipients, err := m.hub.appendMessage(msg, cfg.HistorySize, cfg.MaxStreams, m.now())
	if err != nil {
		return err
	}
	m.broadcast(recipients, encodeEvent(map[string]any{"type": "message", "message": msg}))
	return nil
}

func (m *Module) broadcast(recipients []*client, payload []byte) {
	if payload == nil {
		return
	}
	for _, c := range recipients {
		if !c.enqueue(payload) {
			m.dropped.Add(1)
		}
	}
}

// emitMessage publishes an accepted viewer message to the event bus so
// webhooks (on_chat_message) and external bots can react.
func (m *Module) emitMessage(msg Message) {
	if m.server == nil {
		return
	}
	bus := m.server.GetEventBus()
	if bus == nil {
		return
	}
	if err := bus.EmitAsync(core.EventChatMessage, &core.EventContext{
		StreamKey: msg.StreamKey,
		Protocol:  "chat",
		Extra: map[string]any{
			"message_id": msg.ID,
			"kind":       msg.Kind,
			"name":       msg.Name,
			"text":       msg.Text,
			"created_at": msg.CreatedAt.Format(time.RFC3339Nano),
		},
	}); err != nil {
		m.setLastError(fmt.Errorf("emit chat message: %w", err))
	}
}

// accessMode returns the normalized chat access mode.
func accessMode(cfg *config.ChatConfig) string {
	if strings.EqualFold(strings.TrimSpace(cfg.Access), config.ChatAccessSigned) {
		return config.ChatAccessSigned
	}
	return config.ChatAccessOpen
}

func (m *Module) redact(text string) string {
	if text == "" || m.server == nil {
		return text
	}
	redactor, ok := m.server.ModuleByName("privacy").(core.TextRedactor)
	if !ok || redactor == nil {
		return text
	}
	cleaned, _ := redactor.Redact(text)
	return cleaned
}

// likeLoop broadcasts coalesced like totals once per interval.
func (m *Module) likeLoop() {
	defer m.loops.Done()
	ticker := time.NewTicker(likeFlushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-ticker.C:
			m.flushLikes()
		}
	}
}

func (m *Module) flushLikes() {
	for _, update := range m.hub.flushLikes() {
		m.broadcast(update.clients, encodeEvent(map[string]any{"type": "likes", "total": update.total}))
	}
}

// onHighlight posts a system message when a highlight clip becomes ready and
// chat.announce_highlights is enabled.
func (m *Module) onHighlight(ctx *core.EventContext) error {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled || !cfg.AnnounceHighlights || ctx == nil {
		return nil
	}
	if state, _ := ctx.Extra["state"].(string); state != "ready" {
		return nil
	}
	if !validStreamKey(ctx.StreamKey) || !matchPattern(cfg.StreamPattern, ctx.StreamKey) {
		return nil
	}
	if _, ok := m.hub.view(ctx.StreamKey, 1); !ok {
		return nil
	}
	label, _ := ctx.Extra["label"].(string)
	if label == "" {
		label, _ = ctx.Extra["event_type"].(string)
	}
	text := "A new highlight clip is ready."
	if label = truncateBytes(strings.TrimSpace(label), 64); label != "" {
		text = "A new highlight clip is ready: " + label + "."
	}
	msg := Message{ID: newID(messageIDPrefix), StreamKey: ctx.StreamKey, Kind: KindSystem, Text: m.redact(text), CreatedAt: m.now().UTC()}
	if err := m.publish(msg, cfg); err != nil {
		m.setLastError(err)
		return nil
	}
	m.botMessages.Add(1)
	return nil
}

func matchPattern(pattern, key string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" || pattern == "*" {
		return true
	}
	ok, err := path.Match(pattern, key)
	return err == nil && ok
}

var (
	_ core.Reloadable     = (*Module)(nil)
	_ core.ReloadPreparer = (*Module)(nil)
)

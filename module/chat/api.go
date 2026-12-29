package chat

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/authtoken"
)

const (
	apiPrefix          = "/api/v1/chat"
	wsPattern          = "GET /chat/{stream_key...}"
	requestBodyLimit   = 8 << 10
	defaultViewLimit   = 50
	tokenDefaultTTL    = 3600
	tokenMinTTL        = 30
	tokenMaxTTL        = 86400
	permissionWrite    = "chat:write"
	permissionModerate = "chat:moderate"
)

// registerAPI binds the viewer WebSocket and the management endpoints. The
// WebSocket authenticates itself with optional chat tokens; management routes
// use the shared RBAC permissions.
func registerAPI(s *core.Server, m *Module) {
	s.RegisterAPIHandler(wsPattern, core.WithSelfAuthentication(http.HandlerFunc(m.handleWebSocket)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/status",
		core.WithAPIPermission("server:read", http.HandlerFunc(m.handleStatus)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/streams/{stream_key...}",
		core.WithAPIPermission("streams:read", http.HandlerFunc(m.handleView)))
	s.RegisterAPIHandler("POST "+apiPrefix+"/streams/{stream_key...}",
		core.WithAPIPermission(permissionWrite, http.HandlerFunc(m.handlePost)))
	s.RegisterAPIHandler("DELETE "+apiPrefix+"/messages/{message_id}",
		core.WithAPIPermission(permissionModerate, http.HandlerFunc(m.handleDelete)))
	s.RegisterAPIHandler("PUT "+apiPrefix+"/products/{stream_key...}",
		core.WithAPIPermission(permissionWrite, http.HandlerFunc(m.handlePinProduct)))
	s.RegisterAPIHandler("DELETE "+apiPrefix+"/products/{stream_key...}",
		core.WithAPIPermission(permissionWrite, http.HandlerFunc(m.handleUnpinProduct)))
	s.RegisterAPIHandler("POST "+apiPrefix+"/tokens",
		core.WithAPIPermission("streams:read", http.HandlerFunc(m.handleToken)))
}

// postRequest is the body of POST /api/v1/chat/streams/{stream_key}.
type postRequest struct {
	Text string `json:"text"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// tokenRequest is the body of POST /api/v1/chat/tokens.
type tokenRequest struct {
	StreamKey  string `json:"stream_key"`
	TTLSeconds int64  `json:"ttl_seconds"`
}

func (m *Module) handleStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, m.status())
}

func (m *Module) enabledConfig(w http.ResponseWriter) bool {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled || m.hub == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errDisabled.Error()})
		return false
	}
	return true
}

func streamKeyParam(w http.ResponseWriter, r *http.Request) (string, bool) {
	key := r.PathValue("stream_key")
	if !validStreamKey(key) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid stream key"})
		return "", false
	}
	return key, true
}

func (m *Module) handleView(w http.ResponseWriter, r *http.Request) {
	if !m.enabledConfig(w) {
		return
	}
	key, ok := streamKeyParam(w, r)
	if !ok {
		return
	}
	limit := defaultViewLimit
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "limit must be a positive integer"})
			return
		}
		limit = parsed
	}
	if cfg := m.cfg.Load(); limit > cfg.HistorySize {
		limit = cfg.HistorySize
	}
	view, _ := m.hub.view(key, limit)
	writeJSON(w, http.StatusOK, view)
}

func (m *Module) handlePost(w http.ResponseWriter, r *http.Request) {
	if !m.enabledConfig(w) {
		return
	}
	key, ok := streamKeyParam(w, r)
	if !ok {
		return
	}
	cfg := m.cfg.Load()
	if !matchPattern(cfg.StreamPattern, key) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "chat is not enabled for this stream"})
		return
	}
	var req postRequest
	if !decodeBody(w, r, &req) {
		return
	}
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind == "" {
		kind = KindBot
	}
	if kind != KindBot && kind != KindSystem {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "kind must be bot or system"})
		return
	}
	text, valid := cleanText(req.Text)
	if !valid || text == "" || len(text) > maxPostedTextBytes {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "text must be non-empty UTF-8 text of at most 4096 bytes"})
		return
	}
	name := cleanName(req.Name, cfg.MaxNameBytes)
	if name == "" && kind == KindBot {
		name = defaultBotName
	}
	msg := Message{ID: newID(messageIDPrefix), StreamKey: key, Kind: kind, Name: name, Text: m.redact(text), CreatedAt: m.now().UTC()}
	if err := m.publish(msg, cfg); err != nil {
		writeJSON(w, publishErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	m.botMessages.Add(1)
	writeJSON(w, http.StatusCreated, msg)
}

func (m *Module) handleDelete(w http.ResponseWriter, r *http.Request) {
	if !m.enabledConfig(w) {
		return
	}
	id := strings.TrimSpace(r.PathValue("message_id"))
	if !strings.HasPrefix(id, messageIDPrefix) || len(id) > len(messageIDPrefix)+32 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid message id"})
		return
	}
	key, recipients, ok := m.hub.deleteMessage(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "message not found"})
		return
	}
	m.deleted.Add(1)
	m.broadcast(recipients, encodeEvent(map[string]any{"type": "delete", "id": id}))
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id, "stream_key": key})
}

func (m *Module) handlePinProduct(w http.ResponseWriter, r *http.Request) {
	if !m.enabledConfig(w) {
		return
	}
	key, ok := streamKeyParam(w, r)
	if !ok {
		return
	}
	cfg := m.cfg.Load()
	if !matchPattern(cfg.StreamPattern, key) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "chat is not enabled for this stream"})
		return
	}
	var req Product
	if !decodeBody(w, r, &req) {
		return
	}
	product, err := normalizeProduct(req)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	product.PinnedAt = m.now().UTC()
	recipients, _, err := m.hub.setProduct(key, &product, cfg.MaxStreams, m.now())
	if err != nil {
		writeJSON(w, publishErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	m.broadcast(recipients, encodeEvent(map[string]any{"type": "product", "product": product}))
	writeJSON(w, http.StatusOK, product)
}

func (m *Module) handleUnpinProduct(w http.ResponseWriter, r *http.Request) {
	if !m.enabledConfig(w) {
		return
	}
	key, ok := streamKeyParam(w, r)
	if !ok {
		return
	}
	recipients, cleared, err := m.hub.setProduct(key, nil, 0, m.now())
	if err != nil {
		writeJSON(w, publishErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	if cleared {
		m.broadcast(recipients, encodeEvent(map[string]any{"type": "product", "product": nil}))
	}
	writeJSON(w, http.StatusOK, map[string]any{"cleared": cleared, "stream_key": key})
}

func (m *Module) handleToken(w http.ResponseWriter, r *http.Request) {
	if !m.enabledConfig(w) {
		return
	}
	var req tokenRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if !validStreamKey(req.StreamKey) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "stream_key must be a valid stream key such as live/demo"})
		return
	}
	ttl := req.TTLSeconds
	if ttl == 0 {
		ttl = tokenDefaultTTL
	}
	if ttl < tokenMinTTL || ttl > tokenMaxTTL {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "ttl_seconds must be between 30 and 86400"})
		return
	}
	cfg := m.cfg.Load()
	secret := strings.TrimSpace(cfg.TokenSecret)
	if secret == "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "chat tokens require chat.token_secret"})
		return
	}
	now := m.now()
	expiresAt := now.Add(time.Duration(ttl) * time.Second)
	token, err := authtoken.Mint(secret, tokenAction, req.StreamKey, now, expiresAt)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to mint chat token"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"token":      token,
		"stream_key": req.StreamKey,
		"action":     tokenAction,
		"expires_at": expiresAt.UTC().Format(time.RFC3339),
		"expires_in": ttl,
	})
}

func decodeBody(w http.ResponseWriter, r *http.Request, target any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, requestBodyLimit)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body is too large"})
			return false
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return false
	}
	return true
}

func publishErrorStatus(err error) int {
	switch {
	case errors.Is(err, errTooManyStreams):
		return http.StatusTooManyRequests
	case errors.Is(err, errHubClosed):
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

func writeJSON(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}

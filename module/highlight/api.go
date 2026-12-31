package highlight

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/im-pingo/liveforge/core"
)

// registerAPI binds the highlight management endpoints. Highlights are derived
// from stream events, so viewers may list them for streams they can read;
// module status stays behind server:read.
func registerAPI(s *core.Server, m *Module) {
	s.RegisterAPIHandler("GET "+apiPrefix,
		core.WithAPIPermission("streams:read", http.HandlerFunc(m.handleList)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/status",
		core.WithAPIPermission("server:read", http.HandlerFunc(m.handleStatus)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/{highlight_id}",
		core.WithAPIPermission("streams:read", http.HandlerFunc(m.handleGet)))
}

func (m *Module) handleList(w http.ResponseWriter, r *http.Request) {
	params := r.URL.Query()
	streamKey := strings.TrimSpace(params.Get("stream_key"))
	state := strings.ToLower(strings.TrimSpace(params.Get("state")))
	if state != "" && state != StatePending && state != StateReady && state != StateFailed {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "state must be pending, ready, or failed"})
		return
	}
	limit := defaultListLimit
	if raw := strings.TrimSpace(params.Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "limit must be a positive integer"})
			return
		}
		limit = parsed
	}
	if limit > maxListLimit {
		limit = maxListLimit
	}
	items := []Highlight{}
	if cfg := m.cfg.Load(); cfg != nil && cfg.Enabled && m.store != nil {
		items = m.store.list(streamKey, state, limit)
	}
	writeJSON(w, http.StatusOK, map[string]any{"highlights": items})
}

func (m *Module) handleGet(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("highlight_id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing highlight id"})
		return
	}
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled || m.store == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "highlight not found"})
		return
	}
	item, ok := m.store.get(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "highlight not found"})
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (m *Module) handleStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, m.status())
}

func writeJSON(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}

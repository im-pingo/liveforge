package restream

import (
	"encoding/json"
	"net/http"

	"github.com/im-pingo/liveforge/core"
)

func registerAPI(s *core.Server, m *Module) {
	s.RegisterAPIHandler("GET "+apiPrefix+"/status",
		core.WithAPIPermission("server:read", http.HandlerFunc(m.handleStatus)))
}

func (m *Module) handleStatus(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	cfg := m.cfg.Load()
	if cfg == nil || m.manager == nil {
		writeJSON(w, http.StatusOK, Status{
			Destinations: make([]DestinationStatus, 0),
			Pushes:       make([]PushStatus, 0),
		})
		return
	}
	writeJSON(w, http.StatusOK, m.manager.status(cfg, maxStatusPushes))
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

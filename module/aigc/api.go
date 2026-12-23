package aigc

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/im-pingo/liveforge/core"
)

func registerAPI(s *core.Server, m *Module) {
	s.RegisterAPIHandler("GET "+apiPrefix+"/status",
		core.WithAPIPermission("server:read", http.HandlerFunc(m.handleStatus)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/streams",
		core.WithAPIPermission("streams:read", http.HandlerFunc(m.handleListStreams)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/streams/{stream_key...}",
		core.WithAPIPermission("streams:read", http.HandlerFunc(m.handleGetStream)))
	s.RegisterAPIHandler("PUT "+apiPrefix+"/streams/{stream_key...}",
		core.WithAPIPermission("aigc:write", http.HandlerFunc(m.handlePutStream)))
	s.RegisterAPIHandler("DELETE "+apiPrefix+"/streams/{stream_key...}",
		core.WithAPIPermission("aigc:write", http.HandlerFunc(m.handleDeleteStream)))
}

func (m *Module) handleStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, m.status())
}

func (m *Module) handleListStreams(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"streams": m.status().Streams})
}

func streamKeyFromRequest(w http.ResponseWriter, r *http.Request) (string, bool) {
	streamKey := strings.Trim(strings.TrimSpace(r.PathValue("stream_key")), "/")
	if streamKey == "" || len(streamKey) > maxStreamKeyBytes {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid stream key"})
		return "", false
	}
	return streamKey, true
}

func (m *Module) findStream(w http.ResponseWriter, streamKey string) (*core.Stream, bool) {
	stream, ok := m.server.StreamHub().Find(streamKey)
	if !ok || stream.State() == core.StreamStateDestroying {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "stream not found"})
		return nil, false
	}
	return stream, true
}

func (m *Module) handleGetStream(w http.ResponseWriter, r *http.Request) {
	streamKey, ok := streamKeyFromRequest(w, r)
	if !ok {
		return
	}
	stream, ok := m.findStream(w, streamKey)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, StreamAIGC{StreamKey: streamKey, AIGC: stream.AIGCState()})
}

func (m *Module) handlePutStream(w http.ResponseWriter, r *http.Request) {
	streamKey, ok := streamKeyFromRequest(w, r)
	if !ok {
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxDeclareBodyBytes))
	decoder.DisallowUnknownFields()
	var request struct {
		Label     string `json:"label,omitempty"`
		Generator string `json:"generator,omitempty"`
		Provider  string `json:"provider,omitempty"`
		ContentID string `json:"content_id,omitempty"`
	}
	if err := decoder.Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid AIGC declaration body"})
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid AIGC declaration body"})
		return
	}
	stream, ok := m.findStream(w, streamKey)
	if !ok {
		return
	}
	meta := &core.AIGCMetadata{
		Label:     request.Label,
		Generator: request.Generator,
		Provider:  request.Provider,
		ContentID: request.ContentID,
	}
	state := stream.SetAIGC(meta, core.AIGCDeclaredByAPI, injectionInterval(m.activeConfig()))
	stream.EmitAIGCChange(core.AIGCDeclaredByAPI)
	writeJSON(w, http.StatusOK, StreamAIGC{StreamKey: streamKey, AIGC: state})
}

func (m *Module) handleDeleteStream(w http.ResponseWriter, r *http.Request) {
	streamKey, ok := streamKeyFromRequest(w, r)
	if !ok {
		return
	}
	stream, ok := m.findStream(w, streamKey)
	if !ok {
		return
	}
	state := stream.SetAIGC(nil, core.AIGCDeclaredByAPI, injectionInterval(m.activeConfig()))
	stream.EmitAIGCChange(core.AIGCDeclaredByAPI)
	writeJSON(w, http.StatusOK, StreamAIGC{StreamKey: streamKey, AIGC: state})
}

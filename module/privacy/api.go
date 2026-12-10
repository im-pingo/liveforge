package privacy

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
	s.RegisterAPIHandler("GET "+apiPrefix+"/consent/{stream_key...}",
		core.WithAPIPermission("streams:read", http.HandlerFunc(m.handleGetConsent)))
	s.RegisterAPIHandler("PUT "+apiPrefix+"/consent/{stream_key...}",
		core.WithAPIPermission("privacy:manage", http.HandlerFunc(m.handlePutConsent)))
	s.RegisterAPIHandler("DELETE "+apiPrefix+"/consent/{stream_key...}",
		core.WithAPIPermission("privacy:manage", http.HandlerFunc(m.handleDeleteConsent)))
}

func (m *Module) handleStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, m.status())
}

func consentStreamKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	streamKey := strings.TrimSpace(r.PathValue("stream_key"))
	if streamKey == "" || len(streamKey) > maxStreamKeyBytes {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errInvalidStreamKey.Error()})
		return "", false
	}
	return streamKey, true
}

func (m *Module) handleGetConsent(w http.ResponseWriter, r *http.Request) {
	streamKey, ok := consentStreamKey(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, m.ConsentRecord(streamKey))
}

func (m *Module) handlePutConsent(w http.ResponseWriter, r *http.Request) {
	streamKey, ok := consentStreamKey(w, r)
	if !ok {
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxConsentBodyBytes))
	decoder.DisallowUnknownFields()
	var request struct {
		Status   string   `json:"status"`
		Purposes []string `json:"purposes,omitempty"`
		Note     string   `json:"note,omitempty"`
	}
	if err := decoder.Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid consent request body"})
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid consent request body"})
		return
	}
	record, err := m.SetConsent(streamKey, request.Status, request.Purposes, request.Note, consentOperator(r))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, record)
}

func (m *Module) handleDeleteConsent(w http.ResponseWriter, r *http.Request) {
	streamKey, ok := consentStreamKey(w, r)
	if !ok {
		return
	}
	record, err := m.WithdrawConsent(streamKey, "withdrawn via API", consentOperator(r))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, record)
}

func consentOperator(r *http.Request) string {
	if principal, ok := core.PrincipalFrom(r.Context()); ok && principal.Name != "" {
		return principal.Name
	}
	return "api"
}

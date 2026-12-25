package privacy

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/im-pingo/liveforge/core"
)

func registerAPI(s *core.Server, m *Module) {
	s.RegisterAPIHandler("GET "+apiPrefix+"/status",
		core.WithAPIPermission("server:read", http.HandlerFunc(m.handleStatus)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/consent",
		core.WithAPIPermission("privacy:manage", http.HandlerFunc(m.handleListConsent)))
	s.RegisterAPIHandler("DELETE "+apiPrefix+"/consent",
		core.WithAPIPermission("privacy:manage", http.HandlerFunc(m.handleEraseAllConsent)))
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
		writeConsentError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, record)
}

func writeConsentError(w http.ResponseWriter, err error) {
	if errors.Is(err, errConsentPersist) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errConsentPersist.Error()})
		return
	}
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
}

func (m *Module) handleListConsent(w http.ResponseWriter, r *http.Request) {
	records := m.ConsentRecords()
	switch format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format"))); format {
	case "", "json":
		writeJSON(w, http.StatusOK, map[string]any{"count": len(records), "records": records})
	case "ndjson":
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		enc := json.NewEncoder(w)
		for _, record := range records {
			if err := enc.Encode(record); err != nil {
				return
			}
		}
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "format must be json or ndjson"})
	}
}

func (m *Module) handleDeleteConsent(w http.ResponseWriter, r *http.Request) {
	streamKey, ok := consentStreamKey(w, r)
	if !ok {
		return
	}
	erase, valid := consentEraseFlag(r)
	if !valid {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "erase must be true or false"})
		return
	}
	if erase {
		erased, err := m.eraseConsent(streamKey)
		if err != nil {
			writeConsentError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"stream_key": streamKey, "erased": erased})
		return
	}
	record, err := m.WithdrawConsent(streamKey, "withdrawn via API", consentOperator(r))
	if err != nil {
		writeConsentError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, record)
}

func (m *Module) handleEraseAllConsent(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(r.URL.Query().Get("confirm")) != "erase_all" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "erasing every consent record requires confirm=erase_all"})
		return
	}
	erased, err := m.eraseAllConsent()
	if err != nil {
		writeConsentError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"erased": erased})
}

func consentEraseFlag(r *http.Request) (bool, bool) {
	raw := strings.TrimSpace(r.URL.Query().Get("erase"))
	if raw == "" {
		return false, true
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, false
	}
	return value, true
}

func consentOperator(r *http.Request) string {
	if principal, ok := core.PrincipalFrom(r.Context()); ok && principal.Name != "" {
		return principal.Name
	}
	return "api"
}

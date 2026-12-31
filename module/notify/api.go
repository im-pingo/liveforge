package notify

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

const (
	webhookTestAPIPath         = "/api/v1/notify/test"
	maxWebhookTestRequestBytes = 64 << 10
)

type webhookTestRequest struct {
	Index   *int   `json:"index"`
	URL     string `json:"url"`
	Format  string `json:"format"`
	Secret  string `json:"secret"`
	Timeout string `json:"timeout"`
}

func registerAPI(s *core.Server, m *Module) {
	s.RegisterAPIHandler("POST "+webhookTestAPIPath,
		core.WithAPIPermission("config:reload", http.HandlerFunc(m.handleWebhookTest)))
}

// handleWebhookTest sends one sample event to either a configured webhook
// endpoint (by index) or an unsaved endpoint definition from the console form.
func (m *Module) handleWebhookTest(w http.ResponseWriter, r *http.Request) {
	req, err := decodeWebhookTestRequest(w, r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	ep, status, err := m.resolveWebhookTestEndpoint(req)
	if err != nil {
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, SendTestWebhook(r.Context(), ep))
}

func decodeWebhookTestRequest(w http.ResponseWriter, r *http.Request) (webhookTestRequest, error) {
	var req webhookTestRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxWebhookTestRequestBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		return req, fmt.Errorf("invalid request body: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return req, errors.New("invalid request body: unexpected trailing data")
	}
	return req, nil
}

func (m *Module) resolveWebhookTestEndpoint(req webhookTestRequest) (config.NotifyEndpointConfig, int, error) {
	hasURL := strings.TrimSpace(req.URL) != ""
	if req.Index != nil {
		if hasURL || req.Format != "" || req.Secret != "" || req.Timeout != "" {
			return config.NotifyEndpointConfig{}, http.StatusBadRequest,
				errors.New("index cannot be combined with url, format, secret, or timeout")
		}
		index := *req.Index
		if index < 0 {
			return config.NotifyEndpointConfig{}, http.StatusBadRequest, errors.New("index must not be negative")
		}
		if m.server == nil {
			return config.NotifyEndpointConfig{}, http.StatusServiceUnavailable, errors.New("notify module is not initialized")
		}
		endpoints := m.server.Config().Notify.HTTP.Endpoints
		if index >= len(endpoints) {
			return config.NotifyEndpointConfig{}, http.StatusNotFound, errors.New("webhook endpoint not found")
		}
		ep := endpoints[index]
		if err := config.ValidateNotifyEndpoint(ep); err != nil {
			return config.NotifyEndpointConfig{}, http.StatusBadRequest,
				fmt.Errorf("configured webhook endpoint is invalid: %w", err)
		}
		return ep, http.StatusOK, nil
	}
	if !hasURL {
		return config.NotifyEndpointConfig{}, http.StatusBadRequest,
			errors.New("specify an index of a configured endpoint or a url to test")
	}
	ep := config.NotifyEndpointConfig{
		URL:    strings.TrimSpace(req.URL),
		Format: req.Format,
		Secret: req.Secret,
	}
	if raw := strings.TrimSpace(req.Timeout); raw != "" {
		timeout, err := time.ParseDuration(raw)
		if err != nil {
			return config.NotifyEndpointConfig{}, http.StatusBadRequest,
				errors.New("timeout must be a duration such as 5s")
		}
		if timeout <= 0 || timeout > MaxWebhookTestTimeout {
			return config.NotifyEndpointConfig{}, http.StatusBadRequest, errors.New("timeout must be greater than 0s and at most 30s")
		}
		ep.Timeout = timeout
	}
	if err := config.ValidateNotifyEndpoint(ep); err != nil {
		return config.NotifyEndpointConfig{}, http.StatusBadRequest, err
	}
	return ep, http.StatusOK, nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

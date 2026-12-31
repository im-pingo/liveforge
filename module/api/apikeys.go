package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

const (
	apiKeyMaxBodyBytes = 16 << 10
	// apiKeyMaxLifetime bounds expires_in so a key cannot live effectively
	// forever while still claiming an expiry.
	apiKeyMaxLifetime = 10 * 365 * 24 * time.Hour
)

// apiKeyListResponse is the response body for GET /api/v1/auth/api-keys.
type apiKeyListResponse struct {
	Enabled bool         `json:"enabled"`
	MaxKeys int          `json:"max_keys"`
	Keys    []apiKeyView `json:"keys"`
}

// apiKeyCreateRequest is the body for POST /api/v1/auth/api-keys.
type apiKeyCreateRequest struct {
	Name      string   `json:"name"`
	Role      string   `json:"role"`
	Scopes    []string `json:"scopes"`
	Tenant    string   `json:"tenant"`
	ExpiresIn string   `json:"expires_in"`
}

// apiKeyCreateResponse returns the plaintext token exactly once.
type apiKeyCreateResponse struct {
	Token string     `json:"token"`
	Key   apiKeyView `json:"key"`
}

func (h *Handlers) handleAPIKeyList(w http.ResponseWriter, r *http.Request) {
	cfg := h.server.Config().API
	maxKeys := cfg.Auth.APIKeys.MaxKeys
	if maxKeys <= 0 {
		maxKeys = defaultAPIKeyMax
	}
	p, _ := principalFromContext(r.Context())
	keys := []apiKeyView{}
	if h.auth != nil {
		for _, key := range h.auth.listAPIKeys(time.Now()) {
			if p.Tenant != "" && key.Tenant != p.Tenant {
				continue
			}
			keys = append(keys, key)
		}
	}
	writeJSON(w, http.StatusOK, apiKeyListResponse{
		Enabled: cfg.Auth.APIKeys.Enabled && h.auth.enabled(),
		MaxKeys: maxKeys,
		Keys:    keys,
	})
}

func (h *Handlers) handleAPIKeyCreate(w http.ResponseWriter, r *http.Request) {
	cfg := h.server.Config().API
	if !cfg.Auth.APIKeys.Enabled || !h.auth.enabled() {
		writeError(w, http.StatusForbidden, "api key management is disabled")
		return
	}
	var body apiKeyCreateRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, apiKeyMaxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	p, _ := principalFromContext(r.Context())
	role := strings.TrimSpace(body.Role)
	if role == "" {
		role = "viewer"
	}
	spec, err := normalizeAPIKeySpec(apiKeySpec{
		Name:   body.Name,
		Role:   role,
		Scopes: body.Scopes,
		Tenant: body.Tenant,
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if roleRank(spec.Role) > roleRank(p.Role) {
		writeError(w, http.StatusForbidden, "cannot create an api key with a role above your own")
		return
	}
	if p.Tenant != "" {
		if spec.Tenant == "" {
			spec.Tenant = p.Tenant
		} else if spec.Tenant != p.Tenant {
			writeError(w, http.StatusForbidden, "cannot create an api key for another tenant")
			return
		}
	}
	if len(p.Scopes) > 0 {
		for _, scope := range spec.Scopes {
			if !scopeAllowed(p.Scopes, scope) {
				writeError(w, http.StatusForbidden, "cannot grant a scope above your own")
				return
			}
		}
	}
	if strings.TrimSpace(body.ExpiresIn) != "" {
		ttl, parseErr := time.ParseDuration(strings.TrimSpace(body.ExpiresIn))
		if parseErr != nil || ttl <= 0 || ttl > apiKeyMaxLifetime {
			writeError(w, http.StatusBadRequest, "expires_in must be a positive duration of at most 87600h")
			return
		}
		expires := time.Now().Add(ttl).UTC()
		spec.ExpiresAt = &expires
	}
	token, view, err := h.auth.createAPIKey(spec, p.Name, cfg.Auth.APIKeys.MaxKeys, time.Now())
	if err != nil {
		switch {
		case errors.Is(err, errAPIKeyLimit):
			writeError(w, http.StatusConflict, "api key limit reached")
		case errors.Is(err, errAuthDisabled):
			writeError(w, http.StatusForbidden, "api key management is disabled")
		default:
			writeError(w, http.StatusInternalServerError, "failed to create api key")
		}
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, apiKeyCreateResponse{Token: token, Key: view})
}

func (h *Handlers) handleAPIKeyRevoke(w http.ResponseWriter, r *http.Request) {
	cfg := h.server.Config().API
	if !cfg.Auth.APIKeys.Enabled || !h.auth.enabled() {
		writeError(w, http.StatusForbidden, "api key management is disabled")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if !validAPIKeyID(id) {
		writeError(w, http.StatusNotFound, "api key not found")
		return
	}
	p, _ := principalFromContext(r.Context())
	record, ok := h.auth.apiKey(id)
	if !ok {
		writeError(w, http.StatusNotFound, "api key not found")
		return
	}
	if roleRank(record.Role) > roleRank(p.Role) {
		writeError(w, http.StatusForbidden, "cannot revoke an api key with a role above your own")
		return
	}
	if p.Tenant != "" && record.Tenant != p.Tenant {
		writeError(w, http.StatusForbidden, "cannot revoke an api key of another tenant")
		return
	}
	if err := h.auth.revokeAPIKey(id, time.Now()); err != nil {
		switch {
		case errors.Is(err, errAPIKeyNotFound):
			writeError(w, http.StatusNotFound, "api key not found")
		case errors.Is(err, errAPIKeyRevoked):
			writeError(w, http.StatusConflict, "api key already revoked")
		case errors.Is(err, errAuthDisabled):
			writeError(w, http.StatusForbidden, "api key management is disabled")
		default:
			writeError(w, http.StatusInternalServerError, "failed to revoke api key")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "revoked": true})
}

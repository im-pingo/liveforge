package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
)

func TestAPIKeyHTTPLifecycle(t *testing.T) {
	_, audit, _, handler := newAuthAPITestServer(t, nil)

	w := authRequest(t, handler, http.MethodPost, "/api/v1/auth/api-keys", "root-token", map[string]any{
		"name":       "ci",
		"role":       "operator",
		"scopes":     []string{"streams:read"},
		"expires_in": "24h",
	})
	if w.Code != http.StatusCreated {
		t.Fatalf("create status = %d body = %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), `"hash"`) {
		t.Fatalf("create response leaked key hash: %s", w.Body.String())
	}
	var created apiKeyCreateResponse
	decodeAPIEnvelope(t, w, &created)
	if !strings.HasPrefix(created.Token, apiKeyTokenPrefix) || !strings.Contains(created.Token, "_") {
		t.Fatalf("token = %q, want lfk_<id>_<secret>", created.Token)
	}
	if created.Key.ID == "" || created.Key.Role != "operator" || created.Key.Name != "ci" || !created.Key.Active {
		t.Fatalf("created key = %#v", created.Key)
	}
	if len(created.Key.Scopes) != 1 || created.Key.Scopes[0] != "streams:read" {
		t.Fatalf("created scopes = %#v", created.Key.Scopes)
	}
	if created.Key.ExpiresAt == nil || time.Until(*created.Key.ExpiresAt) < 23*time.Hour || time.Until(*created.Key.ExpiresAt) > 25*time.Hour {
		t.Fatalf("expires_at = %v", created.Key.ExpiresAt)
	}
	if created.Key.CreatedBy != "root" {
		t.Fatalf("created_by = %q, want root", created.Key.CreatedBy)
	}

	// The new key authenticates within its scope.
	if w := authRequest(t, handler, http.MethodGet, "/api/v1/streams", created.Token, nil); w.Code != http.StatusOK {
		t.Fatalf("scoped read status = %d body = %s", w.Code, w.Body.String())
	}
	// Scope narrowing denies the kick permission the operator role would have.
	if w := authRequest(t, handler, http.MethodPost, "/api/v1/streams/live/test/kick", created.Token, nil); w.Code != http.StatusForbidden {
		t.Fatalf("scoped kick status = %d body = %s", w.Code, w.Body.String())
	}
	// The key cannot reach endpoints outside its scope even when the role allows them.
	if w := authRequest(t, handler, http.MethodGet, "/api/v1/server/info", created.Token, nil); w.Code != http.StatusForbidden {
		t.Fatalf("out-of-scope status = %d body = %s", w.Code, w.Body.String())
	}

	denied := false
	for _, entry := range audit.Entries() {
		if entry.Action == "streams:kick" && entry.Result == "denied" && strings.Contains(entry.Principal, "ci") {
			denied = true
		}
	}
	if !denied {
		t.Fatalf("scoped denial was not audited: %#v", audit.Entries())
	}

	w = authRequest(t, handler, http.MethodGet, "/api/v1/auth/api-keys", "root-token", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("list status = %d", w.Code)
	}
	if strings.Contains(w.Body.String(), `"hash"`) || strings.Contains(w.Body.String(), created.Token) {
		t.Fatalf("list leaked secret material: %s", w.Body.String())
	}
	var list apiKeyListResponse
	decodeAPIEnvelope(t, w, &list)
	if !list.Enabled || list.MaxKeys != defaultAPIKeyMax || len(list.Keys) != 1 || list.Keys[0].ID != created.Key.ID {
		t.Fatalf("list = %#v", list)
	}

	if w := authRequest(t, handler, http.MethodDelete, "/api/v1/auth/api-keys/"+created.Key.ID, "root-token", nil); w.Code != http.StatusOK {
		t.Fatalf("revoke status = %d body = %s", w.Code, w.Body.String())
	}
	if w := authRequest(t, handler, http.MethodGet, "/api/v1/streams", created.Token, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("revoked key status = %d body = %s", w.Code, w.Body.String())
	}
	if w := authRequest(t, handler, http.MethodDelete, "/api/v1/auth/api-keys/"+created.Key.ID, "root-token", nil); w.Code != http.StatusConflict {
		t.Fatalf("second revoke status = %d body = %s", w.Code, w.Body.String())
	}
	if w := authRequest(t, handler, http.MethodDelete, "/api/v1/auth/api-keys/0000000000000000", "root-token", nil); w.Code != http.StatusNotFound {
		t.Fatalf("unknown revoke status = %d body = %s", w.Code, w.Body.String())
	}

	audited := false
	for _, entry := range audit.Entries() {
		if entry.Action == "apikeys:write" && entry.Result == "success" && entry.Principal == "root" {
			audited = true
		}
	}
	if !audited {
		t.Fatalf("api key mutation was not audited: %#v", audit.Entries())
	}
}

func TestAPIKeyHTTPValidationLimitsAndDisabledState(t *testing.T) {
	_, _, _, handler := newAuthAPITestServer(t, func(cfg *config.Config) {
		cfg.API.Auth.APIKeys.MaxKeys = 1
	})

	if w := authRequest(t, handler, http.MethodPost, "/api/v1/auth/api-keys", "root-token", map[string]any{"name": "x", "role": "superadmin"}); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid role status = %d body = %s", w.Code, w.Body.String())
	}
	if w := authRequest(t, handler, http.MethodPost, "/api/v1/auth/api-keys", "root-token", map[string]any{"role": "viewer"}); w.Code != http.StatusCreated {
		t.Fatalf("first create status = %d body = %s", w.Code, w.Body.String())
	}
	// The single allowed active key is taken now.
	if w := authRequest(t, handler, http.MethodPost, "/api/v1/auth/api-keys", "root-token", map[string]any{"role": "viewer"}); w.Code != http.StatusConflict {
		t.Fatalf("limit status = %d body = %s", w.Code, w.Body.String())
	}

	// Validation failures run against a fresh server without a full key store.
	_, _, _, fresh := newAuthAPITestServer(t, nil)
	bad := []struct {
		name string
		body any
	}{
		{"bad duration", map[string]any{"expires_in": "soon"}},
		{"negative duration", map[string]any{"expires_in": "-1h"}},
		{"excessive duration", map[string]any{"expires_in": "90000h"}},
		{"bad scope", map[string]any{"scopes": []string{"read streams"}}},
		{"long name", map[string]any{"name": strings.Repeat("a", 65)}},
		{"long tenant", map[string]any{"tenant": strings.Repeat("t", 65)}},
		{"unknown field", map[string]any{"role": "viewer", "root": true}},
	}
	for _, tc := range bad {
		w := authRequest(t, fresh, http.MethodPost, "/api/v1/auth/api-keys", "root-token", tc.body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d want 400 body = %s", tc.name, w.Code, w.Body.String())
		}
	}
	if w := rawAuthRequest(t, fresh, http.MethodPost, "/api/v1/auth/api-keys", "root-token", "{not json"); w.Code != http.StatusBadRequest {
		t.Fatalf("malformed body status = %d body = %s", w.Code, w.Body.String())
	}

	// Disabled feature refuses creation but still lists metadata.
	_, _, _, disabled := newAuthAPITestServer(t, func(cfg *config.Config) {
		cfg.API.Auth.APIKeys.Enabled = false
	})
	if w := authRequest(t, disabled, http.MethodPost, "/api/v1/auth/api-keys", "root-token", map[string]any{"role": "viewer"}); w.Code != http.StatusForbidden {
		t.Fatalf("disabled create status = %d body = %s", w.Code, w.Body.String())
	}
	w := authRequest(t, disabled, http.MethodGet, "/api/v1/auth/api-keys", "root-token", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("disabled list status = %d", w.Code)
	}
	var list apiKeyListResponse
	decodeAPIEnvelope(t, w, &list)
	if list.Enabled {
		t.Fatalf("disabled list reported enabled: %#v", list)
	}
}

func TestAPIKeyAuthenticationRequiresEnabledFeature(t *testing.T) {
	server, audit, state, _ := newAuthAPITestServer(t, nil)
	token := tokenForTest(t, state)
	updated := *server.Config()
	updated.API.Auth.APIKeys.Enabled = false
	server.UpdateConfig(&updated)
	handler := buildSecurityHandlerWithAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), server, audit, state)
	if w := authRequest(t, handler, http.MethodGet, "/api/v1/streams", token, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("disabled key auth status = %d body = %s", w.Code, w.Body.String())
	}
}

func TestAPIKeyRoleEscalationAndTenantBinding(t *testing.T) {
	_, _, _, handler := newAuthAPITestServer(t, func(cfg *config.Config) {
		cfg.API.Auth.Tokens = []config.APIAuthToken{
			{Name: "root", Token: "root-token", Role: "admin"},
			{Name: "ops", Token: "operator-token", Role: "operator"},
			{Name: "viewer", Token: "viewer-token", Role: "viewer"},
			{Name: "tenant-ops", Token: "tenant-operator-token", Role: "operator", Tenant: "team-a"},
			{Name: "tenant-admin", Token: "tenant-admin-token", Role: "admin", Tenant: "team-a"},
		}
		cfg.Quota.Tenants = []config.QuotaTenantConfig{
			{Name: "team-a", StreamPattern: "team-a/*"},
			{Name: "team-b", StreamPattern: "team-b/*"},
		}
	})

	if w := authRequest(t, handler, http.MethodPost, "/api/v1/auth/api-keys", "operator-token", map[string]any{"role": "admin"}); w.Code != http.StatusForbidden {
		t.Fatalf("operator creating admin key status = %d body = %s", w.Code, w.Body.String())
	}
	if w := authRequest(t, handler, http.MethodPost, "/api/v1/auth/api-keys", "operator-token", map[string]any{"role": "operator"}); w.Code != http.StatusCreated {
		t.Fatalf("operator creating operator key status = %d body = %s", w.Code, w.Body.String())
	}
	// A viewer cannot create keys at all, but can list key metadata.
	if w := authRequest(t, handler, http.MethodPost, "/api/v1/auth/api-keys", "viewer-token", map[string]any{"role": "viewer"}); w.Code != http.StatusForbidden {
		t.Fatalf("viewer creating key status = %d body = %s", w.Code, w.Body.String())
	}
	if w := authRequest(t, handler, http.MethodGet, "/api/v1/auth/api-keys", "viewer-token", nil); w.Code != http.StatusOK {
		t.Fatalf("viewer listing keys status = %d", w.Code)
	}

	adminKey := mustCreateAPIKey(t, handler, "root-token", map[string]any{"name": "admin-key", "role": "admin"})
	if w := authRequest(t, handler, http.MethodDelete, "/api/v1/auth/api-keys/"+adminKey.Key.ID, "operator-token", nil); w.Code != http.StatusForbidden {
		t.Fatalf("operator revoking admin key status = %d body = %s", w.Code, w.Body.String())
	}

	// A tenant-bound caller cannot mint keys for another tenant.
	if w := authRequest(t, handler, http.MethodPost, "/api/v1/auth/api-keys", "tenant-operator-token", map[string]any{"role": "viewer", "tenant": "team-b"}); w.Code != http.StatusForbidden {
		t.Fatalf("cross-tenant key status = %d body = %s", w.Code, w.Body.String())
	}
	tenantKey := mustCreateAPIKey(t, handler, "tenant-operator-token", map[string]any{"role": "viewer"})
	if tenantKey.Key.Tenant != "team-a" {
		t.Fatalf("tenant key = %#v, want tenant team-a", tenantKey.Key)
	}
	// The tenant-bound key inherits the tenant boundary.
	if w := authRequest(t, handler, http.MethodGet, "/api/v1/server/info", tenantKey.Token, nil); w.Code != http.StatusForbidden {
		t.Fatalf("tenant key reading server info status = %d body = %s", w.Code, w.Body.String())
	}
	w := authRequest(t, handler, http.MethodGet, "/api/v1/auth/api-keys", "tenant-operator-token", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("tenant list status = %d", w.Code)
	}
	var list apiKeyListResponse
	decodeAPIEnvelope(t, w, &list)
	if len(list.Keys) == 0 {
		t.Fatalf("tenant list returned no keys")
	}
	for _, key := range list.Keys {
		if key.Tenant != "team-a" {
			t.Fatalf("tenant-bound listing leaked another tenant's key: %#v", key)
		}
	}

	// Tenant-bound admin can only touch streams owned by the tenant.
	if w := authRequest(t, handler, http.MethodDelete, "/api/v1/streams/team-b/live", "tenant-admin-token", nil); w.Code != http.StatusForbidden {
		t.Fatalf("cross-tenant stream delete status = %d body = %s", w.Code, w.Body.String())
	}
	if w := authRequest(t, handler, http.MethodDelete, "/api/v1/streams/team-a/live", "tenant-admin-token", nil); w.Code != http.StatusNotFound {
		t.Fatalf("own-tenant stream delete status = %d body = %s, want handler 404", w.Code, w.Body.String())
	}
	// A tenant-bound caller cannot revoke another tenant's key.
	if w := authRequest(t, handler, http.MethodDelete, "/api/v1/auth/api-keys/"+adminKey.Key.ID, "tenant-admin-token", nil); w.Code != http.StatusForbidden {
		t.Fatalf("cross-tenant revoke status = %d body = %s", w.Code, w.Body.String())
	}
}

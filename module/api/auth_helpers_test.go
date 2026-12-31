package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

// stubQuotaModule implements core.QuotaStatusReader and core.TenantResolver so
// tenant-scoped tests do not depend on the quota module.
type stubQuotaModule struct {
	tenants  map[string]string // stream key prefix -> tenant name
	snapshot core.QuotaSnapshot
}

func (m *stubQuotaModule) Name() string                   { return "quota" }
func (m *stubQuotaModule) Init(*core.Server) error        { return nil }
func (m *stubQuotaModule) Hooks() []core.HookRegistration { return nil }
func (m *stubQuotaModule) Close() error                   { return nil }

func (m *stubQuotaModule) TenantForStream(streamKey string) string {
	for prefix, tenant := range m.tenants {
		if strings.HasPrefix(streamKey, prefix) {
			return tenant
		}
	}
	return core.DefaultTenantName
}

func (m *stubQuotaModule) QuotaStatus() core.QuotaSnapshot { return m.snapshot }

func defaultStubQuotaModule() *stubQuotaModule {
	return &stubQuotaModule{
		tenants: map[string]string{"team-a/": "team-a", "team-b/": "team-b"},
		snapshot: core.QuotaSnapshot{
			Enabled: true,
			Window:  "1h0m0s",
			Scope:   "local",
			Tenants: []core.QuotaTenantStatus{
				{Name: "team-a", StreamPattern: "team-a/*", Limits: core.QuotaLimits{MaxPublishers: 5}},
				{Name: "team-b", StreamPattern: "team-b/*"},
			},
		},
	}
}

// newAuthAPITestServer builds a management API server backed by a private auth
// state file and a stub quota module. It returns the handler chain including
// the security middleware.
func newAuthAPITestServer(t *testing.T, mutate func(*config.Config)) (*core.Server, *AuditStore, *authState, http.Handler) {
	t.Helper()
	cfg := config.Defaults()
	cfg.API.Auth.StatePath = filepath.Join(t.TempDir(), "auth-state.json")
	cfg.API.Auth.APIKeys.Enabled = true
	cfg.API.Auth.Tokens = []config.APIAuthToken{{Name: "root", Token: "root-token", Role: "admin"}}
	if mutate != nil {
		mutate(cfg)
	}
	state, err := openAuthState(cfg.API.Auth)
	if err != nil {
		t.Fatalf("openAuthState: %v", err)
	}
	server := core.NewServer(cfg)
	server.RegisterModule(defaultStubQuotaModule())
	audit := NewAuditStore(128)
	mux := http.NewServeMux()
	registerRoutesWithAuth(mux, server, audit, state)
	handler := buildSecurityHandlerWithAuth(mux, server, audit, state)
	return server, audit, state, handler
}

func authRequest(t *testing.T, handler http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(data)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w
}

// rawAuthRequest sends a raw request body without JSON encoding.
func rawAuthRequest(t *testing.T, handler http.Handler, method, path, token, raw string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(raw))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w
}

// tokenForTest mints a viewer API key directly in the auth state.
func tokenForTest(t *testing.T, state *authState) string {
	t.Helper()
	token, _, err := state.createAPIKey(apiKeySpec{Role: "viewer"}, "test", 10, time.Now())
	if err != nil {
		t.Fatalf("createAPIKey: %v", err)
	}
	return token
}

func decodeAPIEnvelope(t *testing.T, w *httptest.ResponseRecorder, target any) {
	t.Helper()
	var envelope struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode envelope %q: %v", w.Body.String(), err)
	}
	if target != nil && len(envelope.Data) > 0 {
		if err := json.Unmarshal(envelope.Data, target); err != nil {
			t.Fatalf("decode data %s: %v", string(envelope.Data), err)
		}
	}
}

func mustCreateAPIKey(t *testing.T, handler http.Handler, token string, body map[string]any) apiKeyCreateResponse {
	t.Helper()
	w := authRequest(t, handler, http.MethodPost, "/api/v1/auth/api-keys", token, body)
	if w.Code != http.StatusCreated {
		t.Fatalf("create api key status = %d body = %s", w.Code, w.Body.String())
	}
	var created apiKeyCreateResponse
	decodeAPIEnvelope(t, w, &created)
	return created
}

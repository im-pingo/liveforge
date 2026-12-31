package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func TestBillingRolePermissions(t *testing.T) {
	tests := []struct {
		role, permission string
		want             bool
	}{
		{"viewer", "billing:read", true},
		{"operator", "billing:read", true},
		{"admin", "billing:read", true},
		{"unknown", "billing:read", false},
		{"viewer", "billing:write", false},
	}
	for _, tt := range tests {
		if got := roleAllows(tt.role, tt.permission); got != tt.want {
			t.Errorf("roleAllows(%q, %q) = %v, want %v", tt.role, tt.permission, got, tt.want)
		}
	}
}

func TestBillingPermissionForRequest(t *testing.T) {
	tests := []struct {
		method, path, want string
	}{
		{http.MethodGet, "/api/v1/billing/status", "billing:read"},
		{http.MethodGet, "/api/v1/billing/usage", "billing:read"},
		{http.MethodGet, "/api/v1/billing/usage.csv", "billing:read"},
		{http.MethodHead, "/api/v1/billing/usage", "billing:read"},
		{http.MethodPost, "/api/v1/billing/usage", "server:mutate"},
	}
	for _, tt := range tests {
		if got := permissionForRequest(httptest.NewRequest(tt.method, tt.path, nil)); got != tt.want {
			t.Errorf("permissionForRequest(%s %s) = %q, want %q", tt.method, tt.path, got, tt.want)
		}
	}
	if isAuditedOperation("billing:read") {
		t.Error("isAuditedOperation(billing:read) = true, want false")
	}
}

func TestBillingTenantAllowsRequest(t *testing.T) {
	server := core.NewServer(config.Defaults())
	tests := []struct {
		method, target string
		want           bool
	}{
		{http.MethodGet, "/api/v1/billing/status", true},
		{http.MethodHead, "/api/v1/billing/status", true},
		{http.MethodPost, "/api/v1/billing/status", false},
		{http.MethodGet, "/api/v1/billing/usage?tenant=acme", true},
		{http.MethodGet, "/api/v1/billing/usage?tenant=acme&period=2026-12", true},
		{http.MethodHead, "/api/v1/billing/usage.csv?tenant=acme", true},
		{http.MethodGet, "/api/v1/billing/usage", false},
		{http.MethodGet, "/api/v1/billing/usage?tenant=other", false},
		{http.MethodGet, "/api/v1/billing/usage.csv", false},
		{http.MethodGet, "/api/v1/billing/usage.csv?tenant=other", false},
		{http.MethodPost, "/api/v1/billing/usage?tenant=acme", false},
	}
	for _, tt := range tests {
		r := httptest.NewRequest(tt.method, tt.target, nil)
		if got := tenantAllowsRequest(server, "acme", r); got != tt.want {
			t.Errorf("tenantAllowsRequest(%s %s) = %v, want %v", tt.method, tt.target, got, tt.want)
		}
	}
}

func TestBillingMiddlewareAllowsViewerReadAndScopesTenantUsage(t *testing.T) {
	cfg := config.Defaults()
	cfg.API.Auth.Tokens = []config.APIAuthToken{
		{Name: "viewer", Token: "viewer-token", Role: "viewer"},
		{Name: "acme-viewer", Token: "acme-token", Role: "viewer", Tenant: "acme"},
	}
	server := core.NewServer(cfg)
	audit := NewAuditStore(16)
	handler := buildSecurityHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), server, audit)

	status := func(method, target, token string) int {
		t.Helper()
		req := httptest.NewRequest(method, target, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w.Code
	}
	if code := status(http.MethodGet, "/api/v1/billing/status", "viewer-token"); code != http.StatusNoContent {
		t.Fatalf("viewer GET billing status = %d, want 204", code)
	}
	if code := status(http.MethodGet, "/api/v1/billing/usage.csv?tenant=acme", "acme-token"); code != http.StatusNoContent {
		t.Fatalf("tenant GET own usage = %d, want 204", code)
	}
	if code := status(http.MethodGet, "/api/v1/billing/usage", "acme-token"); code != http.StatusForbidden {
		t.Fatalf("tenant GET unscoped usage = %d, want 403", code)
	}
	if code := status(http.MethodGet, "/api/v1/billing/usage?tenant=globex", "acme-token"); code != http.StatusForbidden {
		t.Fatalf("tenant GET other usage = %d, want 403", code)
	}
	if code := status(http.MethodGet, "/api/v1/billing/status", "acme-token"); code != http.StatusNoContent {
		t.Fatalf("tenant GET billing status = %d, want 204", code)
	}
}

type stubBillingReader struct {
	summaries map[string]core.BillingSummary
}

func (s *stubBillingReader) Name() string                   { return "billing" }
func (s *stubBillingReader) Init(*core.Server) error        { return nil }
func (s *stubBillingReader) Hooks() []core.HookRegistration { return nil }
func (s *stubBillingReader) Close() error                   { return nil }
func (s *stubBillingReader) BillingTenantSummary(tenant string) (core.BillingSummary, bool) {
	summary, ok := s.summaries[tenant]
	return summary, ok
}

func TestTenantsEndpointIncludesBillingSummary(t *testing.T) {
	server, _, _, handler := newAuthAPITestServer(t, func(cfg *config.Config) {
		withTenantTokens(cfg, tenantTestToken("team-a-viewer", "viewer", "team-a"))
	})
	server.RegisterModule(&stubBillingReader{summaries: map[string]core.BillingSummary{
		"team-a": {Currency: "USD", Period: "2026-12", Plan: "pro", Usage: core.BillingUsage{PublisherSeconds: 60}, BaseFeeMicros: 49_000_000, TotalMicros: 49_000_060},
	}})

	w := authRequest(t, handler, http.MethodGet, "/api/v1/tenants", "root-token", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("tenants status = %d body = %s", w.Code, w.Body.String())
	}
	var resp TenantsResponse
	decodeAPIEnvelope(t, w, &resp)
	if len(resp.Tenants) != 2 {
		t.Fatalf("tenants = %+v, want 2", resp.Tenants)
	}
	byName := make(map[string]TenantSummary, len(resp.Tenants))
	for _, tenant := range resp.Tenants {
		byName[tenant.Name] = tenant
	}
	billing := byName["team-a"].Billing
	if billing == nil {
		t.Fatalf("team-a missing billing summary: %+v", byName["team-a"])
	}
	if billing.Plan != "pro" || billing.Usage.PublisherSeconds != 60 || billing.TotalMicros != 49_000_060 {
		t.Fatalf("billing summary = %+v", billing)
	}
	if byName["team-b"].Billing != nil {
		t.Fatalf("team-b unexpectedly has billing summary: %+v", byName["team-b"])
	}
}

func TestTenantsEndpointIncludeConfiguredBillingBindings(t *testing.T) {
	cfg := config.Defaults()
	cfg.Quota.Tenants = []config.QuotaTenantConfig{{Name: "team-a", StreamPattern: "team-a/*"}}
	cfg.Billing.Tenants = []config.BillingTenantConfig{{Name: "team-b", Plan: "pro"}}
	server := core.NewServer(cfg)
	h := &Handlers{server: server}
	summaries := h.tenantSummaries(time.Now())
	names := make(map[string]TenantSummary, len(summaries))
	for _, summary := range summaries {
		names[summary.Name] = summary
	}
	if _, ok := names["team-b"]; !ok {
		t.Fatalf("configured billing tenant team-b missing from summaries: %+v", names)
	}
}

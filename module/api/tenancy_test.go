package api

import (
	"net/http"
	"testing"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func withTenantTokens(cfg *config.Config, tokens ...config.APIAuthToken) {
	cfg.API.Auth.Tokens = append(cfg.API.Auth.Tokens, tokens...)
}

func tenantTestToken(name, role, tenant string) config.APIAuthToken {
	return config.APIAuthToken{Name: name, Token: name + "-token", Role: role, Tenant: tenant}
}

func TestTenantsEndpointAggregatesTenantResources(t *testing.T) {
	_, _, _, handler := newAuthAPITestServer(t, func(cfg *config.Config) {
		cfg.Quota.Tenants = []config.QuotaTenantConfig{
			{Name: "team-a", StreamPattern: "team-a/*", MaxPublishers: 9},
			{Name: "team-b", StreamPattern: "team-b/*"},
			{Name: "team-c", StreamPattern: "team-c/*", MaxCaptureBytes: 1024},
		}
		withTenantTokens(cfg,
			tenantTestToken("team-a-admin", "admin", "team-a"),
			tenantTestToken("team-b-viewer", "viewer", "team-b"),
		)
	})

	// Root admin creates a key bound to team-a; the audit entry is recorded
	// under root (no tenant) and must not count toward team-a.
	mustCreateAPIKey(t, handler, "root-token", map[string]any{"name": "ci", "role": "viewer", "tenant": "team-a"})
	// team-a admin creates a second, tenant-forced key for its own tenant.
	mustCreateAPIKey(t, handler, "team-a-admin-token", map[string]any{"name": "agent", "role": "viewer"})
	// team-a admin performs an audited mutation that fails on a missing stream.
	if w := authRequest(t, handler, http.MethodDelete, "/api/v1/streams/team-a/missing", "team-a-admin-token", nil); w.Code != http.StatusNotFound {
		t.Fatalf("tenant delete missing stream status = %d body = %s", w.Code, w.Body.String())
	}
	// team-b viewer must not create keys (role check), which produces a denied
	// audit entry attributed to team-b.
	if w := authRequest(t, handler, http.MethodPost, "/api/v1/auth/api-keys", "team-b-viewer-token", map[string]any{"name": "nope"}); w.Code != http.StatusForbidden {
		t.Fatalf("viewer create key status = %d body = %s", w.Code, w.Body.String())
	}

	w := authRequest(t, handler, http.MethodGet, "/api/v1/tenants", "root-token", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("tenants status = %d body = %s", w.Code, w.Body.String())
	}
	var resp TenantsResponse
	decodeAPIEnvelope(t, w, &resp)
	if len(resp.Tenants) != 3 {
		t.Fatalf("tenants = %#v", resp.Tenants)
	}
	byName := make(map[string]TenantSummary, len(resp.Tenants))
	order := make([]string, 0, len(resp.Tenants))
	for _, summary := range resp.Tenants {
		byName[summary.Name] = summary
		order = append(order, summary.Name)
	}
	if order[0] != "team-a" || order[1] != "team-b" || order[2] != "team-c" {
		t.Fatalf("tenant order = %v, want sorted", order)
	}

	teamA := byName["team-a"]
	if teamA.StreamPattern != "team-a/*" || teamA.Limits == nil || teamA.Limits.MaxPublishers != 5 {
		t.Fatalf("team-a quota = %#v limits = %#v", teamA, teamA.Limits)
	}
	if teamA.Usage == nil || teamA.Counters == nil {
		t.Fatalf("team-a missing usage/counters: %#v", teamA)
	}
	if len(teamA.Tokens) != 1 || teamA.Tokens[0] != "team-a-admin" {
		t.Fatalf("team-a tokens = %v", teamA.Tokens)
	}
	if teamA.APIKeys != 2 {
		t.Fatalf("team-a api keys = %d, want 2", teamA.APIKeys)
	}
	if teamA.AuditEntries != 2 {
		t.Fatalf("team-a audit entries = %d, want 2", teamA.AuditEntries)
	}

	teamB := byName["team-b"]
	if len(teamB.Tokens) != 1 || teamB.Tokens[0] != "team-b-viewer" || teamB.APIKeys != 0 || teamB.AuditEntries != 1 {
		t.Fatalf("team-b = %#v", teamB)
	}

	teamC := byName["team-c"]
	if teamC.Limits == nil || teamC.Limits.MaxCaptureBytes != 1024 {
		t.Fatalf("team-c limits = %#v", teamC.Limits)
	}
	if teamC.Usage != nil || teamC.Counters != nil || len(teamC.Tokens) != 0 || teamC.APIKeys != 0 {
		t.Fatalf("team-c should only carry config metadata: %#v", teamC)
	}

	// A tenant-bound principal only sees its own tenant summary.
	w = authRequest(t, handler, http.MethodGet, "/api/v1/tenants", "team-a-admin-token", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("tenant-scoped tenants status = %d body = %s", w.Code, w.Body.String())
	}
	var scoped TenantsResponse
	decodeAPIEnvelope(t, w, &scoped)
	if len(scoped.Tenants) != 1 || scoped.Tenants[0].Name != "team-a" {
		t.Fatalf("tenant-scoped tenants = %#v", scoped.Tenants)
	}
}

func TestTenantPrincipalStreamIsolationAndEndpointAllowlist(t *testing.T) {
	server, _, _, handler := newAuthAPITestServer(t, func(cfg *config.Config) {
		withTenantTokens(cfg,
			tenantTestToken("team-a-admin", "admin", "team-a"),
			tenantTestToken("team-b-viewer", "viewer", "team-b"),
		)
	})
	for _, key := range []string{"team-a/live", "team-b/live", "live/other"} {
		if _, err := server.StreamHub().GetOrCreate(key); err != nil {
			t.Fatalf("GetOrCreate(%s): %v", key, err)
		}
	}

	streamKeys := func(token, path string) []string {
		t.Helper()
		w := authRequest(t, handler, http.MethodGet, path, token, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d body = %s", path, w.Code, w.Body.String())
		}
		var resp StreamsResponse
		decodeAPIEnvelope(t, w, &resp)
		keys := make([]string, 0, len(resp.Streams))
		for _, stream := range resp.Streams {
			keys = append(keys, stream.Key)
		}
		return keys
	}

	if got := streamKeys("team-a-admin-token", "/api/v1/streams"); len(got) != 1 || got[0] != "team-a/live" {
		t.Fatalf("team-a streams = %v", got)
	}
	if got := streamKeys("team-b-viewer-token", "/api/v1/streams"); len(got) != 1 || got[0] != "team-b/live" {
		t.Fatalf("team-b streams = %v", got)
	}
	if got := streamKeys("root-token", "/api/v1/streams"); len(got) != 3 {
		t.Fatalf("root streams = %v, want all three", got)
	}

	for _, tc := range []struct {
		name   string
		method string
		path   string
		token  string
		want   int
	}{
		{"own stream detail", http.MethodGet, "/api/v1/streams/team-a/live", "team-a-admin-token", http.StatusOK},
		{"other tenant stream detail", http.MethodGet, "/api/v1/streams/team-b/live", "team-a-admin-token", http.StatusForbidden},
		{"default tenant stream detail", http.MethodGet, "/api/v1/streams/live/other", "team-a-admin-token", http.StatusForbidden},
		{"other tenant delete", http.MethodDelete, "/api/v1/streams/team-b/live", "team-a-admin-token", http.StatusForbidden},
		{"other tenant kick", http.MethodPost, "/api/v1/streams/team-b/live/kick", "team-a-admin-token", http.StatusForbidden},
		{"viewer own delete", http.MethodDelete, "/api/v1/streams/team-b/live", "team-b-viewer-token", http.StatusForbidden},
		{"server info", http.MethodGet, "/api/v1/server/info", "team-a-admin-token", http.StatusForbidden},
		{"server config", http.MethodGet, "/api/v1/server/config", "team-a-admin-token", http.StatusForbidden},
		{"audit", http.MethodGet, "/api/v1/audit", "team-a-admin-token", http.StatusForbidden},
		{"security status", http.MethodGet, "/api/v1/security/status", "team-a-admin-token", http.StatusForbidden},
		{"qoe other tenant", http.MethodGet, "/api/v1/qoe/summary?tenant=team-b", "team-a-admin-token", http.StatusForbidden},
		{"qoe own tenant", http.MethodGet, "/api/v1/qoe/summary?tenant=team-a", "team-a-admin-token", http.StatusOK},
		{"qoe implicit tenant", http.MethodGet, "/api/v1/qoe/summary", "team-a-admin-token", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := authRequest(t, handler, tc.method, tc.path, tc.token, nil)
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d, body = %s", w.Code, tc.want, w.Body.String())
			}
		})
	}

	if _, ok := server.StreamHub().Find("team-b/live"); !ok {
		t.Fatal("cross-tenant delete removed team-b stream")
	}

	if w := authRequest(t, handler, http.MethodDelete, "/api/v1/streams/team-a/live", "team-a-admin-token", nil); w.Code != http.StatusOK {
		t.Fatalf("own stream delete status = %d body = %s", w.Code, w.Body.String())
	}
}

func TestTenantQoESummaryScopesToPrincipalTenant(t *testing.T) {
	_, _, _, handler := newAuthAPITestServer(t, func(cfg *config.Config) {
		withTenantTokens(cfg,
			tenantTestToken("team-a-admin", "admin", "team-a"),
			tenantTestToken("team-b-admin", "admin", "team-b"),
		)
	})

	for _, report := range []map[string]any{
		{"stream_key": "team-a/live", "session_id": "sa", "protocol": "hls", "event": "start"},
		{"stream_key": "team-b/live", "session_id": "sb", "protocol": "hls", "event": "start"},
	} {
		if w := authRequest(t, handler, http.MethodPost, "/api/v1/qoe", "", report); w.Code != http.StatusOK {
			t.Fatalf("qoe report status = %d body = %s", w.Code, w.Body.String())
		}
	}

	getSummary := func(token, query string) core.QoESummary {
		t.Helper()
		w := authRequest(t, handler, http.MethodGet, "/api/v1/qoe/summary"+query, token, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("qoe summary status = %d body = %s", w.Code, w.Body.String())
		}
		var summary core.QoESummary
		decodeAPIEnvelope(t, w, &summary)
		return summary
	}

	teamASummary := getSummary("team-a-admin-token", "")
	if len(teamASummary.Streams) != 1 || teamASummary.Streams[0].StreamKey != "team-a/live" || teamASummary.Streams[0].Tenant != "team-a" {
		t.Fatalf("team-a qoe summary streams = %#v", teamASummary.Streams)
	}

	teamBSummary := getSummary("team-a-admin-token", "?tenant=team-a")
	if len(teamBSummary.Streams) != 1 || teamBSummary.Streams[0].StreamKey != "team-a/live" {
		t.Fatalf("team-a explicit qoe summary streams = %#v", teamBSummary.Streams)
	}

	filtered := getSummary("root-token", "?tenant=team-b")
	if len(filtered.Streams) != 1 || filtered.Streams[0].StreamKey != "team-b/live" || filtered.Streams[0].Tenant != "team-b" {
		t.Fatalf("root tenant-filtered qoe summary streams = %#v", filtered.Streams)
	}

	all := getSummary("root-token", "")
	if len(all.Streams) != 2 {
		t.Fatalf("root qoe summary streams = %#v, want 2", all.Streams)
	}
}

func TestAuditRecordsTenantAndFiltersByTenant(t *testing.T) {
	_, _, _, handler := newAuthAPITestServer(t, func(cfg *config.Config) {
		withTenantTokens(cfg,
			tenantTestToken("team-a-admin", "admin", "team-a"),
			tenantTestToken("team-b-admin", "admin", "team-b"),
		)
	})

	mustCreateAPIKey(t, handler, "team-a-admin-token", map[string]any{"name": "ci", "role": "viewer"})
	mustCreateAPIKey(t, handler, "team-b-admin-token", map[string]any{"name": "ops", "role": "viewer"})
	mustCreateAPIKey(t, handler, "root-token", map[string]any{"name": "ops-root", "role": "viewer"})

	auditFor := func(query string) []AuditEntry {
		t.Helper()
		w := authRequest(t, handler, http.MethodGet, "/api/v1/audit"+query, "root-token", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("audit status = %d body = %s", w.Code, w.Body.String())
		}
		var entries []AuditEntry
		decodeAPIEnvelope(t, w, &entries)
		return entries
	}

	for _, tc := range []struct {
		tenant    string
		principal string
	}{
		{"team-a", "team-a-admin"},
		{"team-b", "team-b-admin"},
	} {
		entries := auditFor("?tenant=" + tc.tenant)
		if len(entries) == 0 {
			t.Fatalf("no audit entries for tenant %s", tc.tenant)
		}
		for _, entry := range entries {
			if entry.Tenant != tc.tenant || entry.Principal != tc.principal {
				t.Fatalf("audit entry = %#v, want tenant %s principal %s", entry, tc.tenant, tc.principal)
			}
			if entry.Action != "apikeys:write" || entry.Result != "success" {
				t.Fatalf("audit entry action/result = %#v", entry)
			}
		}
	}

	all := auditFor("")
	var sawRoot, sawTenant bool
	for _, entry := range all {
		if entry.Tenant != "" {
			sawTenant = true
		}
		if entry.Principal == "root" && entry.Tenant == "" {
			sawRoot = true
		}
	}
	if !sawTenant || !sawRoot {
		t.Fatalf("expected both tenant and root entries in %#v", all)
	}
}

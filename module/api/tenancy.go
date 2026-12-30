package api

import (
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/core"
)

// TenantSummary is the tenant resource returned by GET /api/v1/tenants. It
// aggregates quota limits and usage, the management tokens and API keys bound
// to the tenant, and the number of audit entries recorded for it.
type TenantSummary struct {
	Name          string               `json:"name"`
	StreamPattern string               `json:"stream_pattern,omitempty"`
	Limits        *core.QuotaLimits    `json:"limits,omitempty"`
	Usage         *core.QuotaUsage     `json:"usage,omitempty"`
	Counters      *core.QuotaCounters  `json:"counters,omitempty"`
	Tokens        []string             `json:"tokens,omitempty"`
	APIKeys       int                  `json:"api_keys"`
	AuditEntries  int                  `json:"audit_entries"`
	Billing       *core.BillingSummary `json:"billing,omitempty"`
}

// TenantsResponse is the response body for GET /api/v1/tenants.
type TenantsResponse struct {
	Tenants []TenantSummary `json:"tenants"`
}

// tenantAllowsRequest reports whether a tenant-bound principal may reach the
// request. Tenant principals are limited to listing streams, reading or
// managing streams the tenant owns, listing their tenant, and reading QoE
// summaries for their tenant.
func tenantAllowsRequest(server *core.Server, tenant string, r *http.Request) bool {
	path := r.URL.Path
	switch {
	case path == "/api/v1/streams" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		return true
	case path == "/api/v1/tenants" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		return true
	case strings.HasPrefix(path, "/api/v1/auth/api-keys"):
		// Handlers restrict tenant principals to their own tenant's keys.
		return true
	case path == "/api/v1/qoe/summary" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		requested := r.URL.Query().Get("tenant")
		return requested == "" || requested == tenant
	case path == "/api/v1/billing/status" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		return true
	case (path == "/api/v1/billing/usage" || path == "/api/v1/billing/usage.csv") && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		requested := r.URL.Query().Get("tenant")
		return requested != "" && requested == tenant
	}
	key, ok := tenantRequestStreamKey(r)
	if !ok {
		return false
	}
	return server.StreamTenant(key) == tenant
}

// tenantRequestStreamKey extracts the stream key from stream detail, delete,
// and kick requests.
func tenantRequestStreamKey(r *http.Request) (string, bool) {
	const prefix = "/api/v1/streams/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		return "", false
	}
	key := strings.TrimPrefix(r.URL.Path, prefix)
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodDelete:
	case http.MethodPost:
		if !strings.HasSuffix(key, "/kick") {
			return "", false
		}
		key = strings.TrimSuffix(key, "/kick")
	default:
		return "", false
	}
	if key == "" {
		return "", false
	}
	return key, true
}

// filterStreamsByTenant keeps only streams owned by tenant.
func filterStreamsByTenant(server *core.Server, streams []*core.Stream, tenant string) []*core.Stream {
	if tenant == "" {
		return streams
	}
	filtered := make([]*core.Stream, 0, len(streams))
	for _, stream := range streams {
		if server.StreamTenant(stream.Key()) == tenant {
			filtered = append(filtered, stream)
		}
	}
	return filtered
}

func (h *Handlers) handleTenants(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	summaries := h.tenantSummaries(time.Now())
	if p.Tenant != "" {
		scoped := make([]TenantSummary, 0, 1)
		for _, summary := range summaries {
			if summary.Name == p.Tenant {
				scoped = append(scoped, summary)
			}
		}
		if len(scoped) == 0 {
			scoped = append(scoped, TenantSummary{Name: p.Tenant})
		}
		summaries = scoped
	}
	writeJSON(w, http.StatusOK, TenantsResponse{Tenants: summaries})
}

func (h *Handlers) tenantSummaries(now time.Time) []TenantSummary {
	cfg := h.server.Config()
	byName := make(map[string]*TenantSummary)
	ensure := func(name string) *TenantSummary {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil
		}
		if existing, ok := byName[name]; ok {
			return existing
		}
		summary := &TenantSummary{Name: name}
		byName[name] = summary
		return summary
	}
	for _, tenant := range cfg.Billing.Tenants {
		ensure(tenant.Name)
	}
	for _, tenant := range cfg.Quota.Tenants {
		summary := ensure(tenant.Name)
		if summary == nil {
			continue
		}
		summary.StreamPattern = tenant.StreamPattern
		limits := core.QuotaLimits{
			MaxPublishers:           tenant.MaxPublishers,
			MaxSubscribers:          tenant.MaxSubscribers,
			MaxAnalyzeSessions:      tenant.MaxAnalyzeSessions,
			MaxVoiceCalls:           tenant.MaxVoiceCalls,
			MaxCaptureBytes:         tenant.MaxCaptureBytes,
			MaxRestreamDestinations: tenant.MaxRestreamDestinations,
		}
		summary.Limits = &limits
	}
	if m := h.server.ModuleByName("quota"); m != nil {
		if reader, ok := m.(core.QuotaStatusReader); ok {
			snapshot := reader.QuotaStatus()
			for i := range snapshot.Tenants {
				tenant := snapshot.Tenants[i]
				summary := ensure(tenant.Name)
				if summary == nil {
					continue
				}
				summary.StreamPattern = tenant.StreamPattern
				limits := tenant.Limits
				usage := tenant.Usage
				counters := tenant.Counters
				summary.Limits = &limits
				summary.Usage = &usage
				summary.Counters = &counters
			}
		}
	}
	for _, binding := range cfg.API.Auth.Tokens {
		summary := ensure(binding.Tenant)
		if summary == nil {
			continue
		}
		name := binding.Name
		if name == "" {
			name = "bearer"
		}
		summary.Tokens = append(summary.Tokens, name)
	}
	if h.auth != nil {
		for _, key := range h.auth.listAPIKeys(now) {
			if !key.Active {
				continue
			}
			summary := ensure(key.Tenant)
			if summary == nil {
				continue
			}
			summary.APIKeys++
		}
	}
	if h.audit != nil {
		for _, entry := range h.audit.Entries() {
			if entry.Tenant == "" {
				continue
			}
			if summary, ok := byName[entry.Tenant]; ok {
				summary.AuditEntries++
			}
		}
	}
	if m := h.server.ModuleByName("billing"); m != nil {
		if reader, ok := m.(core.BillingReader); ok {
			for _, summary := range byName {
				if bill, ok := reader.BillingTenantSummary(summary.Name); ok {
					billing := bill
					summary.Billing = &billing
				}
			}
		}
	}
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	sort.Strings(names)
	summaries := make([]TenantSummary, 0, len(names))
	for _, name := range names {
		summary := byName[name]
		sort.Strings(summary.Tokens)
		summaries = append(summaries, *summary)
	}
	return summaries
}

package quota

import (
	"path"
	"strings"

	"github.com/im-pingo/liveforge/config"
)

// tenantPolicy is one compiled tenant entry. Policies keep the config struct
// so status output can echo the operator's limits verbatim.
type tenantPolicy struct {
	limits config.QuotaTenantConfig
}

// matches reports whether the tenant's stream glob covers the stream key. A
// bare "*" matches every stream, following the convention used by analyze,
// moderation, and transcript.
func (p tenantPolicy) matches(streamKey string) bool {
	pattern := strings.TrimSpace(p.limits.StreamPattern)
	if pattern == "" || pattern == "*" {
		return true
	}
	matched, err := path.Match(pattern, streamKey)
	return err == nil && matched
}

// tenantSet is an ordered tenant list; the first matching tenant wins.
type tenantSet struct {
	tenants []tenantPolicy
}

func compileTenants(cfg config.QuotaConfig) *tenantSet {
	set := &tenantSet{tenants: make([]tenantPolicy, 0, len(cfg.Tenants))}
	for _, tenant := range cfg.Tenants {
		set.tenants = append(set.tenants, tenantPolicy{limits: tenant})
	}
	return set
}

func (s *tenantSet) match(streamKey string) (tenantPolicy, bool) {
	if s == nil {
		return tenantPolicy{}, false
	}
	for _, tenant := range s.tenants {
		if tenant.matches(streamKey) {
			return tenant, true
		}
	}
	return tenantPolicy{}, false
}

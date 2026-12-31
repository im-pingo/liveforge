package quota

import (
	"errors"
	"testing"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func TestAllowRestreamTenantLimit(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	tenant.MaxRestreamDestinations = 2
	m, _ := testModule(t, config.QuotaConfig{Enabled: true, Tenants: []config.QuotaTenantConfig{tenant}})

	if err := m.AllowRestream("live/cam", 0); err != nil {
		t.Fatalf("zero destinations: %v", err)
	}
	if err := m.AllowRestream("live/cam", 2); err != nil {
		t.Fatalf("destinations at limit: %v", err)
	}
	if err := m.AllowRestream("live/cam", 3); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("destinations over limit error = %v, want ErrQuotaExceeded", err)
	}
	// Streams outside the tenant pattern and unlimited tenants are admitted.
	if err := m.AllowRestream("other/cam", 3); err != nil {
		t.Fatalf("unmanaged stream: %v", err)
	}

	status := m.status()
	if status.Tenants[0].Limits.MaxRestreamDestinations != 2 {
		t.Fatalf("status limit = %d, want 2", status.Tenants[0].Limits.MaxRestreamDestinations)
	}
	if status.Tenants[0].Counters.RejectedRestream != 1 {
		t.Fatalf("rejected restream = %d, want 1", status.Tenants[0].Counters.RejectedRestream)
	}
	if status.Totals.RejectedRestream != 1 {
		t.Fatalf("totals rejected restream = %d, want 1", status.Totals.RejectedRestream)
	}

	unlimited := quotaTenant("b", "live/*")
	m2, _ := testModule(t, config.QuotaConfig{Enabled: true, Tenants: []config.QuotaTenantConfig{unlimited}})
	if err := m2.AllowRestream("live/cam", 64); err != nil {
		t.Fatalf("unlimited tenant rejected: %v", err)
	}
	if err := m2.AllowRestream("live/cam", 0); err != nil {
		t.Fatalf("zero destinations on unlimited tenant: %v", err)
	}
}

func TestAllowRestreamDisabledModule(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	tenant.MaxRestreamDestinations = 1
	m, _ := testModule(t, config.QuotaConfig{Enabled: false, Tenants: []config.QuotaTenantConfig{tenant}})
	if err := m.AllowRestream("live/cam", 5); err != nil {
		t.Fatalf("disabled module rejected restream: %v", err)
	}
}

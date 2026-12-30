package billing

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func persistBillingConfig(path string) config.BillingConfig {
	cfg := billingConfig(proPlan())
	cfg.Tenants = []config.BillingTenantConfig{{Name: "tenant-a", Plan: "pro"}}
	cfg.Persist = config.BillingPersistConfig{
		Enabled:  true,
		Path:     path,
		Interval: config.BillingDefaultPersistInterval,
	}
	return cfg
}

func newPersistModule(t *testing.T, cfg config.BillingConfig, quotaTenants []config.QuotaTenantConfig, clock *fakeClock) (*Module, *core.Server) {
	t.Helper()
	full := config.Defaults()
	full.Stream.IdleTimeout = time.Hour
	full.Stream.NoPublisherTimeout = time.Hour
	full.Quota.Enabled = false
	full.Quota.Tenants = quotaTenants
	full.Billing = cfg
	server := core.NewServer(full)
	if len(quotaTenants) > 0 {
		server.RegisterModule(&quotaResolverStub{tenants: append([]config.QuotaTenantConfig(nil), quotaTenants...)})
	}
	m := NewModule()
	m.now = clock.Now
	server.RegisterModule(m)
	if err := m.Init(server); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return m, server
}

func initPersistBillingErr(t *testing.T, cfg config.BillingConfig, clock *fakeClock) error {
	t.Helper()
	full := config.Defaults()
	full.Stream.IdleTimeout = time.Hour
	full.Stream.NoPublisherTimeout = time.Hour
	full.Quota.Enabled = false
	full.Billing = cfg
	server := core.NewServer(full)
	m := NewModule()
	m.now = clock.Now
	if err := m.Init(server); err != nil {
		return err
	}
	_ = m.Close()
	t.Fatal("Init succeeded, want error")
	return nil
}

func TestPersistSavesAndRestoresUsage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "billing", "state.json")
	clock := newFakeClock(time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC))
	cfg := persistBillingConfig(path)

	m1, server1 := newPersistModule(t, cfg, quotaTenantsAB(), clock)
	stream, pub := attachPublisher(t, server1, "a/live", "p1")
	clock.Advance(120 * time.Second)
	stream.RemovePublisherIf(pub)
	server1.RecordAnalyzeBytes("a/live", 42)
	if err := m1.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat state file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("state file mode = %o, want 600", info.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read state file: %v", err)
	}
	var state persistedBillingState
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatalf("decode state file: %v", err)
	}
	if state.Version != billingStateVersion || state.Period != "2026-12" {
		t.Fatalf("state header = %+v", state)
	}
	if got := state.Usage["tenant-a"]; got.PublisherSeconds != 120 || got.AnalyzeBytes != 42 {
		t.Fatalf("saved usage = %+v", got)
	}

	clock.Advance(time.Hour)
	m2, _ := newPersistModule(t, cfg, quotaTenantsAB(), clock)
	t.Cleanup(func() { _ = m2.Close() })
	summary, ok := m2.BillingTenantSummary("tenant-a")
	if !ok {
		t.Fatal("restored tenant-a summary missing")
	}
	want := core.BillingUsage{PublisherSeconds: 120, AnalyzeBytes: 42}
	if summary.Usage != want {
		t.Fatalf("restored usage = %+v, want %+v", summary.Usage, want)
	}
	st := m2.Status()
	if st.Persist == nil || !st.Persist.Enabled || !st.Persist.Healthy {
		t.Fatalf("persist status = %+v", st.Persist)
	}
	if st.Persist.LastSavedAt == nil {
		t.Fatal("restored persist status has no last_saved_at")
	}
}

func TestPersistRestoresPeriodAcrossMonthBoundary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "billing", "state.json")
	clock := newFakeClock(time.Date(2026, 12, 31, 23, 59, 0, 0, time.UTC))
	cfg := persistBillingConfig(path)

	m1, server1 := newPersistModule(t, cfg, quotaTenantsAB(), clock)
	stream, pub := attachPublisher(t, server1, "a/live", "p1")
	clock.Advance(2 * time.Minute)
	stream.RemovePublisherIf(pub)
	if err := m1.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	clock.Advance(time.Hour)
	m2, _ := newPersistModule(t, cfg, quotaTenantsAB(), clock)
	t.Cleanup(func() { _ = m2.Close() })
	summary, ok := m2.BillingTenantSummary("tenant-a")
	if !ok || summary.Period != "2027-01" || summary.Usage.PublisherSeconds != 60 {
		t.Fatalf("current summary = %+v, ok=%v", summary, ok)
	}
	previous, err := m2.queryPeriodView(httptestRequest("/api/v1/billing/usage?period=2026-12"))
	if err != nil {
		t.Fatalf("queryPeriodView: %v", err)
	}
	if len(previous.Statements) != 1 || previous.Statements[0].Usage.PublisherSeconds != 60 {
		t.Fatalf("previous statements = %+v", previous.Statements)
	}
	st := m2.Status()
	if len(st.HistoryPeriods) != 1 || st.HistoryPeriods[0] != "2026-12" {
		t.Fatalf("history periods = %+v", st.HistoryPeriods)
	}
}

func TestPersistMovesEndedPeriodIntoHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "billing", "state.json")
	clock := newFakeClock(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	cfg := persistBillingConfig(path)

	m1, server1 := newPersistModule(t, cfg, quotaTenantsAB(), clock)
	stream, pub := attachPublisher(t, server1, "a/live", "p1")
	clock.Advance(30 * time.Second)
	stream.RemovePublisherIf(pub)
	if err := m1.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	clock.Set(time.Date(2027, 1, 5, 0, 0, 0, 0, time.UTC))
	m2, _ := newPersistModule(t, cfg, quotaTenantsAB(), clock)
	t.Cleanup(func() { _ = m2.Close() })
	summary, ok := m2.BillingTenantSummary("tenant-a")
	if !ok || summary.Period != "2027-01" || summary.Usage != (core.BillingUsage{}) {
		t.Fatalf("current summary = %+v, ok=%v", summary, ok)
	}
	previous, err := m2.queryPeriodView(httptestRequest("/api/v1/billing/usage?period=2026-12"))
	if err != nil {
		t.Fatalf("queryPeriodView: %v", err)
	}
	if len(previous.Statements) != 1 || previous.Statements[0].Usage.PublisherSeconds != 30 {
		t.Fatalf("previous statements = %+v", previous.Statements)
	}
	st := m2.Status()
	if len(st.HistoryPeriods) != 1 || st.HistoryPeriods[0] != "2026-12" {
		t.Fatalf("history periods = %+v", st.HistoryPeriods)
	}
}

func TestPersistRejectsInvalidState(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	valid := `{"version":1,"saved_at":"2026-12-01T00:00:00Z","period":"2026-12"}`
	writeFile := func(t *testing.T, content string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "state.json")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write state file: %v", err)
		}
		return path
	}
	tests := []struct {
		name string
		path func(t *testing.T) string
		want string
	}{
		{"corrupt json", func(t *testing.T) string { return writeFile(t, "not json") }, "decode billing state file"},
		{"unsupported version", func(t *testing.T) string {
			return writeFile(t, `{"version":99,"period":"2026-12"}`)
		}, "unsupported billing state version 99"},
		{"invalid period", func(t *testing.T) string {
			return writeFile(t, `{"version":1,"saved_at":"2026-12-01T00:00:00Z","period":"2026-13"}`)
		}, "YYYY-MM"},
		{"negative usage", func(t *testing.T) string {
			return writeFile(t, `{"version":1,"saved_at":"2026-12-01T00:00:00Z","period":"2026-12","usage":{"tenant-a":{"publisher_seconds":-1}}}`)
		}, "negative usage"},
		{"empty tenant", func(t *testing.T) string {
			return writeFile(t, `{"version":1,"saved_at":"2026-12-01T00:00:00Z","period":"2026-12","usage":{"":{"publisher_seconds":1}}}`)
		}, "empty tenant"},
		{"duplicate history", func(t *testing.T) string {
			return writeFile(t, `{"version":1,"saved_at":"2026-12-01T00:00:00Z","period":"2026-12","history":[{"period":"2026-11","tenants":{"tenant-a":{"publisher_seconds":1}}},{"period":"2026-11","tenants":{}}]}`)
		}, "duplicate"},
		{"history negative usage", func(t *testing.T) string {
			return writeFile(t, `{"version":1,"saved_at":"2026-12-01T00:00:00Z","period":"2026-12","history":[{"period":"2026-11","tenants":{"tenant-a":{"capture_bytes":-5}}}]}`)
		}, "negative usage"},
		{"regular file required", func(t *testing.T) string {
			path := filepath.Join(t.TempDir(), "state.json")
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
			return path
		}, "regular file"},
		{"oversized file", func(t *testing.T) string {
			return writeFile(t, strings.Repeat(" ", billingStateFileMaxBytes+1))
		}, "exceeds"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := persistBillingConfig(tt.path(t))
			err := initPersistBillingErr(t, cfg, clock)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Init error = %v, want substring %q", err, tt.want)
			}
		})
	}
	// The baseline fixture is valid when loaded.
	path := writeFile(t, valid)
	m, _ := newPersistModule(t, persistBillingConfig(path), quotaTenantsAB(), clock)
	t.Cleanup(func() { _ = m.Close() })
}

func TestPersistDropsFutureHistoryAndTrimsRetention(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	state := persistedBillingState{
		Version: billingStateVersion,
		SavedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		Period:  "2026-12",
		History: []persistedBillingPeriod{
			{Period: "2027-05", Tenants: map[string]core.BillingUsage{"tenant-a": {PublisherSeconds: 20}}},
		},
	}
	for i := 0; i < 14; i++ {
		month := time.Date(2025, time.Month(10+i), 1, 0, 0, 0, 0, time.UTC)
		period := month.Format(periodLayout)
		state.History = append(state.History, persistedBillingPeriod{
			Period:  period,
			Tenants: map[string]core.BillingUsage{"tenant-a": {PublisherSeconds: int64(i + 1)}},
		})
	}
	path := filepath.Join(t.TempDir(), "state.json")
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write state: %v", err)
	}

	m, _ := newPersistModule(t, persistBillingConfig(path), quotaTenantsAB(), clock)
	t.Cleanup(func() { _ = m.Close() })
	st := m.Status()
	if len(st.HistoryPeriods) != billingMaxHistoryPeriods {
		t.Fatalf("history periods = %+v", st.HistoryPeriods)
	}
	if st.HistoryPeriods[0] != "2025-12" || st.HistoryPeriods[len(st.HistoryPeriods)-1] != "2026-11" {
		t.Fatalf("history range = %s .. %s", st.HistoryPeriods[0], st.HistoryPeriods[len(st.HistoryPeriods)-1])
	}
	for _, period := range st.HistoryPeriods {
		if period == "2027-05" {
			t.Fatal("future history period was retained")
		}
	}
	if _, ok := m.history["2027-05"]; ok {
		t.Fatal("future history period present in memory")
	}
}

func TestPersistPeriodicFlush(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	clock := newFakeClock(time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC))
	cfg := persistBillingConfig(path)
	cfg.Persist.Interval = 5 * time.Millisecond
	m, server := newPersistModule(t, cfg, quotaTenantsAB(), clock)
	t.Cleanup(func() { _ = m.Close() })

	stream, pub := attachPublisher(t, server, "a/live", "p1")
	clock.Advance(5 * time.Second)
	stream.RemovePublisherIf(pub)

	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("periodic flush did not write the state file")
		}
		time.Sleep(10 * time.Millisecond)
	}
	st := m.Status()
	if st.Persist == nil || !st.Persist.Healthy || st.Persist.LastSavedAt == nil {
		t.Fatalf("persist status after flush = %+v", st.Persist)
	}
}

func TestPersistStatusReportsFailures(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	clock := newFakeClock(time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC))
	m, _ := newPersistModule(t, persistBillingConfig(path), quotaTenantsAB(), clock)
	t.Cleanup(func() { _ = m.Close() })

	st := m.Status()
	if st.Persist == nil || !st.Persist.Enabled || !st.Persist.Healthy || st.Persist.LastSavedAt != nil || st.Persist.LastError != "" {
		t.Fatalf("initial persist status = %+v", st.Persist)
	}
	if err := m.persist.save(m); err != nil {
		t.Fatalf("save: %v", err)
	}
	st = m.Status()
	if !st.Persist.Healthy || st.Persist.LastSavedAt == nil {
		t.Fatalf("persist status after save = %+v", st.Persist)
	}

	if err := os.Remove(path); err != nil {
		t.Fatalf("remove state: %v", err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatalf("mkdir at state path: %v", err)
	}
	if err := m.persist.save(m); err == nil {
		t.Fatal("save succeeded with a directory at the state path")
	}
	st = m.Status()
	if st.Persist.Healthy || st.Persist.LastError == "" {
		t.Fatalf("persist status after failure = %+v", st.Persist)
	}
	if !strings.Contains(st.Persist.LastError, "regular file") {
		t.Fatalf("persist last_error = %q", st.Persist.LastError)
	}
}

func TestPersistDisabledStatusOmitted(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC))
	cfg := billingConfig(proPlan())
	cfg.Tenants = []config.BillingTenantConfig{{Name: "tenant-a", Plan: "pro"}}
	h := newBillingHarness(t, cfg, quotaTenantsAB(), clock)
	if st := h.module.Status(); st.Persist != nil {
		t.Fatalf("persist status = %+v, want nil", st.Persist)
	}
}

func httptestRequest(target string) *http.Request {
	return httptest.NewRequest(http.MethodGet, target, nil)
}

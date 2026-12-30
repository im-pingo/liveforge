package billing

import (
	"encoding/csv"
	"encoding/json"
	"math"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock(t time.Time) *fakeClock { return &fakeClock{t: t} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func (c *fakeClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

// quotaResolverStub stands in for the quota module's tenant resolver. It reads
// the tenant list from the config it is reloaded with, mirroring how the real
// quota module re-matches tenants on reload.
type quotaResolverStub struct {
	mu      sync.Mutex
	tenants []config.QuotaTenantConfig
}

func (s *quotaResolverStub) Name() string                   { return "quota" }
func (s *quotaResolverStub) Init(*core.Server) error        { return nil }
func (s *quotaResolverStub) Hooks() []core.HookRegistration { return nil }
func (s *quotaResolverStub) Close() error                   { return nil }

func (s *quotaResolverStub) OnReload(server *core.Server) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tenants = append([]config.QuotaTenantConfig(nil), server.Config().Quota.Tenants...)
	return nil
}

func (s *quotaResolverStub) TenantForStream(streamKey string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, tenant := range s.tenants {
		pattern := strings.TrimSpace(tenant.StreamPattern)
		if pattern == "" || pattern == "*" {
			return tenant.Name
		}
		if matched, err := path.Match(pattern, streamKey); err == nil && matched {
			return tenant.Name
		}
	}
	return ""
}

type testPublisher struct {
	id string
}

func (p *testPublisher) ID() string                    { return p.id }
func (p *testPublisher) MediaInfo() *avframe.MediaInfo { return &avframe.MediaInfo{} }
func (p *testPublisher) Close() error                  { return nil }

type relayPublisher struct{ testPublisher }

func (*relayPublisher) ClusterRelay() bool { return true }

type billingHarness struct {
	module *Module
	server *core.Server
	clock  *fakeClock
}

func newBillingHarness(t *testing.T, cfg config.BillingConfig, quotaTenants []config.QuotaTenantConfig, clock *fakeClock) *billingHarness {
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
	if clock != nil {
		m.now = clock.Now
	}
	server.RegisterModule(m)
	if err := m.Init(server); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return &billingHarness{module: m, server: server, clock: clock}
}

func attachPublisher(t *testing.T, server *core.Server, streamKey, id string) (*core.Stream, core.Publisher) {
	t.Helper()
	stream, err := server.StreamHub().GetOrCreate(streamKey)
	if err != nil {
		t.Fatalf("GetOrCreate(%s): %v", streamKey, err)
	}
	pub := &testPublisher{id: id}
	if err := stream.SetPublisher(pub); err != nil {
		t.Fatalf("SetPublisher(%s): %v", id, err)
	}
	return stream, pub
}

func attachSubscriber(t *testing.T, stream *core.Stream, protocol string) func() {
	t.Helper()
	snapshot := stream.StartupSnapshot()
	release, err := stream.AddSubscriberForGeneration(protocol, snapshot.Generation)
	if err != nil {
		t.Fatalf("AddSubscriberForGeneration: %v", err)
	}
	return release
}

func proPlan() config.BillingPlanConfig {
	return config.BillingPlanConfig{
		Name:                    "pro",
		BaseFeeMicros:           49_000_000,
		IncludedPublisherHours:  100,
		IncludedSubscriberHours: 1000,
		IncludedVoiceHours:      0,
		IncludedAnalyzeGiB:      5,
		IncludedCaptureGiB:      2,
		PublisherHourMicros:     20_000,
		SubscriberHourMicros:    1_000,
		VoiceHourMicros:         50_000,
		AnalyzeGiBMicros:        100_000,
		CaptureGiBMicros:        10_000,
	}
}

func freePlan() config.BillingPlanConfig {
	return config.BillingPlanConfig{
		Name:                    "free",
		IncludedPublisherHours:  1,
		IncludedSubscriberHours: 2,
		IncludedVoiceHours:      0,
		IncludedAnalyzeGiB:      0,
		IncludedCaptureGiB:      0,
		PublisherHourMicros:     10_000,
		SubscriberHourMicros:    500,
		VoiceHourMicros:         20_000,
		AnalyzeGiBMicros:        50_000,
		CaptureGiBMicros:        5_000,
	}
}

func billingConfig(plans ...config.BillingPlanConfig) config.BillingConfig {
	return config.BillingConfig{
		Enabled:  true,
		Currency: config.BillingDefaultCurrency,
		Timezone: config.BillingDefaultTimezone,
		Plans:    plans,
	}
}

func quotaTenantsAB() []config.QuotaTenantConfig {
	return []config.QuotaTenantConfig{
		{Name: "tenant-a", StreamPattern: "a/*"},
		{Name: "tenant-b", StreamPattern: "b/*"},
	}
}

func TestDisabledModuleIsInert(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
	cfg := billingConfig(proPlan())
	cfg.Enabled = false
	cfg.Currency = ""
	cfg.Timezone = ""
	cfg.Tenants = []config.BillingTenantConfig{{Name: "tenant-a", Plan: "pro"}}
	h := newBillingHarness(t, cfg, quotaTenantsAB(), clock)

	stream, pub := attachPublisher(t, h.server, "a/live", "p1")
	clock.Advance(90 * time.Second)
	release := attachSubscriber(t, stream, "rtmp")
	clock.Advance(30 * time.Second)
	release()
	stream.RemovePublisherIf(pub)
	h.server.RecordAnalyzeBytes("a/live", 1024)
	h.server.RecordCaptureBytes("a/live", 1024)
	h.server.RecordVoiceSeconds("a/live", 30)

	if got := len(h.module.publishers); got != 0 {
		t.Fatalf("disabled module tracked %d publishers", got)
	}
	if got := len(h.module.subscribers); got != 0 {
		t.Fatalf("disabled module tracked %d subscriber streams", got)
	}
	if _, ok := h.module.BillingTenantSummary("tenant-a"); ok {
		t.Fatal("disabled module reported a tenant summary")
	}
	st := h.module.Status()
	if st.Enabled {
		t.Fatal("status enabled = true")
	}
	if st.Currency != config.BillingDefaultCurrency || st.Timezone != config.BillingDefaultTimezone {
		t.Fatalf("status currency/timezone = %q/%q", st.Currency, st.Timezone)
	}
	if st.CurrentPeriod != "2026-12" || st.HistoryLimit != billingMaxHistoryPeriods {
		t.Fatalf("status period/limit = %q/%d", st.CurrentPeriod, st.HistoryLimit)
	}
	view, err := h.module.queryPeriodView(httptest.NewRequest(http.MethodGet, "/api/v1/billing/usage", nil))
	if err != nil {
		t.Fatalf("queryPeriodView: %v", err)
	}
	if view.Enabled || view.Period != "2026-12" || !view.Current {
		t.Fatalf("view = %+v", view)
	}
	if len(view.Statements) != 0 || view.Totals != (core.BillingTotals{}) {
		t.Fatalf("disabled view statements = %+v totals = %+v", view.Statements, view.Totals)
	}
}

func TestMetersPublisherAndSubscriberSeconds(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	cfg := billingConfig(proPlan())
	cfg.Tenants = []config.BillingTenantConfig{{Name: "tenant-a", Plan: "pro"}}
	h := newBillingHarness(t, cfg, quotaTenantsAB(), clock)

	stream, pub := attachPublisher(t, h.server, "a/live", "p1")
	clock.Advance(90 * time.Second)
	release := attachSubscriber(t, stream, "rtmp")
	clock.Advance(30 * time.Second)
	release()
	clock.Advance(10 * time.Second)
	stream.RemovePublisherIf(pub)

	summary, ok := h.module.BillingTenantSummary("tenant-a")
	if !ok {
		t.Fatal("tenant-a summary missing")
	}
	want := core.BillingUsage{PublisherSeconds: 130, SubscriberSeconds: 30}
	if summary.Usage != want {
		t.Fatalf("usage = %+v, want %+v", summary.Usage, want)
	}
	if summary.Plan != "pro" || summary.Period != "2026-12" || summary.Currency != "USD" {
		t.Fatalf("summary = %+v", summary)
	}
	if summary.BaseFeeMicros != 49_000_000 || summary.UsageMicros != 0 || summary.TotalMicros != 49_000_000 {
		t.Fatalf("summary charges = %+v", summary)
	}
}

func TestAccrualKeepsSubSecondRemainder(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	cfg := billingConfig(proPlan())
	cfg.Tenants = []config.BillingTenantConfig{{Name: "tenant-a", Plan: "pro"}}
	h := newBillingHarness(t, cfg, quotaTenantsAB(), clock)

	_, _ = attachPublisher(t, h.server, "a/live", "p1")
	wantSeconds := int64(0)
	for i, want := range []int64{0, 0, 1, 1, 2} {
		clock.Advance(400 * time.Millisecond)
		summary, ok := h.module.BillingTenantSummary("tenant-a")
		if !ok {
			t.Fatalf("step %d: summary missing", i)
		}
		if summary.Usage.PublisherSeconds != want {
			t.Fatalf("step %d: publisher seconds = %d, want %d", i, summary.Usage.PublisherSeconds, want)
		}
		wantSeconds = want
	}
	_ = wantSeconds
}

func TestMeteringSkipsRelayTraffic(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	cfg := billingConfig(proPlan())
	cfg.Tenants = []config.BillingTenantConfig{{Name: "tenant-a", Plan: "pro"}}
	h := newBillingHarness(t, cfg, quotaTenantsAB(), clock)

	relayStream, err := h.server.StreamHub().GetOrCreate("a/relay")
	if err != nil {
		t.Fatalf("GetOrCreate: %v", err)
	}
	relayPub := &relayPublisher{testPublisher{id: "relay"}}
	if err := relayStream.SetPublisher(relayPub); err != nil {
		t.Fatalf("SetPublisher relay: %v", err)
	}
	clock.Advance(60 * time.Second)
	relayStream.RemovePublisherIf(relayPub)

	stream, pub := attachPublisher(t, h.server, "a/live", "p1")
	relaySub := attachSubscriber(t, stream, core.RelaySubscriberProtocol("rtp"))
	clock.Advance(30 * time.Second)
	relaySub()
	stream.RemovePublisherIf(pub)

	summary, ok := h.module.BillingTenantSummary("tenant-a")
	if !ok {
		t.Fatal("tenant-a summary missing")
	}
	want := core.BillingUsage{PublisherSeconds: 30}
	if summary.Usage != want {
		t.Fatalf("usage = %+v, want %+v", summary.Usage, want)
	}
}

func TestUnmeteredTenantIsNotBilled(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	cfg := billingConfig(proPlan())
	cfg.Tenants = []config.BillingTenantConfig{{Name: "tenant-a", Plan: "pro"}}
	quota := []config.QuotaTenantConfig{
		{Name: "tenant-a", StreamPattern: "a/*"},
		{Name: "tenant-c", StreamPattern: "c/*"},
	}
	h := newBillingHarness(t, cfg, quota, clock)

	streamC, pubC := attachPublisher(t, h.server, "c/cam", "p1")
	clock.Advance(120 * time.Second)
	streamC.RemovePublisherIf(pubC)
	streamA, pubA := attachPublisher(t, h.server, "a/live", "p2")
	clock.Advance(10 * time.Second)
	streamA.RemovePublisherIf(pubA)

	if _, ok := h.module.BillingTenantSummary("tenant-c"); ok {
		t.Fatal("unmetered tenant-c reported a summary")
	}
	if _, tracked := h.module.meters["tenant-c"]; tracked {
		t.Fatal("unmetered tenant-c has a meter")
	}
	view, err := h.module.queryPeriodView(httptest.NewRequest(http.MethodGet, "/api/v1/billing/usage", nil))
	if err != nil {
		t.Fatalf("queryPeriodView: %v", err)
	}
	if len(view.Statements) != 1 || view.Statements[0].Tenant != "tenant-a" {
		t.Fatalf("statements = %+v", view.Statements)
	}
	if view.Statements[0].Usage.PublisherSeconds != 10 {
		t.Fatalf("tenant-a usage = %+v", view.Statements[0].Usage)
	}
}

func TestDefaultPlanBillsUnboundTenants(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	cfg := billingConfig(proPlan(), freePlan())
	cfg.DefaultPlan = "free"
	cfg.Tenants = []config.BillingTenantConfig{{Name: "tenant-b", Plan: "pro"}}
	h := newBillingHarness(t, cfg, []config.QuotaTenantConfig{{Name: "tenant-a", StreamPattern: "a/*"}}, clock)

	streamA, pubA := attachPublisher(t, h.server, "a/live", "p1")
	clock.Advance(10 * time.Second)
	streamA.RemovePublisherIf(pubA)
	streamOther, pubOther := attachPublisher(t, h.server, "other/cam", "p2")
	clock.Advance(20 * time.Second)
	streamOther.RemovePublisherIf(pubOther)

	view, err := h.module.queryPeriodView(httptest.NewRequest(http.MethodGet, "/api/v1/billing/usage", nil))
	if err != nil {
		t.Fatalf("queryPeriodView: %v", err)
	}
	got := map[string]core.BillingStatement{}
	for _, stmt := range view.Statements {
		got[stmt.Tenant] = stmt
	}
	if len(got) != 3 {
		t.Fatalf("statements = %+v", view.Statements)
	}
	if stmt := got[core.DefaultTenantName]; stmt.Plan != "free" || stmt.Usage.PublisherSeconds != 20 {
		t.Fatalf("default statement = %+v", stmt)
	}
	if stmt := got["tenant-a"]; stmt.Plan != "free" || stmt.Usage.PublisherSeconds != 10 {
		t.Fatalf("tenant-a statement = %+v", stmt)
	}
	if stmt := got["tenant-b"]; stmt.Plan != "pro" || stmt.Usage != (core.BillingUsage{}) || stmt.BaseFeeMicros != 49_000_000 {
		t.Fatalf("tenant-b statement = %+v", stmt)
	}
}

func TestStatementPricingAppliesIncludedAllowancesAndRates(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	cfg := billingConfig(proPlan())
	cfg.Tenants = []config.BillingTenantConfig{{Name: "tenant-a", Plan: "pro"}}
	h := newBillingHarness(t, cfg, quotaTenantsAB(), clock)

	stream, pub := attachPublisher(t, h.server, "a/live", "p1")
	clock.Advance(361_800 * time.Second) // 100 included hours plus 1800 seconds
	stream.RemovePublisherIf(pub)
	h.server.RecordVoiceSeconds("a/live", 3600)
	h.server.RecordAnalyzeBytes("a/live", 5<<30+(1<<29))
	h.server.RecordCaptureBytes("a/live", 1<<30)
	h.server.RecordCaptureBytes("a/live", 0)
	h.server.RecordCaptureBytes("a/live", -5)

	view, err := h.module.queryPeriodView(httptest.NewRequest(http.MethodGet, "/api/v1/billing/usage", nil))
	if err != nil {
		t.Fatalf("queryPeriodView: %v", err)
	}
	if len(view.Statements) != 1 {
		t.Fatalf("statements = %+v", view.Statements)
	}
	stmt := view.Statements[0]
	wantUsage := core.BillingUsage{
		PublisherSeconds: 361_800,
		VoiceSeconds:     3600,
		AnalyzeBytes:     5<<30 + 1<<29,
		CaptureBytes:     1 << 30,
	}
	if stmt.Usage != wantUsage {
		t.Fatalf("usage = %+v, want %+v", stmt.Usage, wantUsage)
	}
	wantCharges := core.BillingCharges{
		PublisherHours:  core.BillingCharge{Quantity: 361_800, Included: 360_000, Billable: 1_800, Micros: 10_000},
		SubscriberHours: core.BillingCharge{},
		VoiceHours:      core.BillingCharge{Quantity: 3600, Included: 0, Billable: 3600, Micros: 50_000},
		AnalyzeGiB:      core.BillingCharge{Quantity: 5<<30 + 1<<29, Included: 5 << 30, Billable: 1 << 29, Micros: 50_000},
		CaptureGiB:      core.BillingCharge{Quantity: 1 << 30, Included: 2 << 30, Billable: 0, Micros: 0},
	}
	if stmt.Charges != wantCharges {
		t.Fatalf("charges = %+v, want %+v", stmt.Charges, wantCharges)
	}
	if stmt.BaseFeeMicros != 49_000_000 || stmt.UsageMicros != 110_000 || stmt.TotalMicros != 49_110_000 {
		t.Fatalf("statement totals = %+v", stmt)
	}
	if view.Totals != (core.BillingTotals{BaseFeeMicros: 49_000_000, UsageMicros: 110_000, TotalMicros: 49_110_000}) {
		t.Fatalf("view totals = %+v", view.Totals)
	}
	summary, ok := h.module.BillingTenantSummary("tenant-a")
	if !ok {
		t.Fatal("tenant-a summary missing")
	}
	if summary.UsageMicros != 110_000 || summary.TotalMicros != 49_110_000 || summary.Usage != wantUsage {
		t.Fatalf("summary = %+v", summary)
	}
}

func TestChargeRoundsDownToWholeMicros(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	plan := config.BillingPlanConfig{
		Name:                 "meter",
		PublisherHourMicros:  20_000,
		SubscriberHourMicros: 1_000,
	}
	cfg := billingConfig(plan)
	cfg.Tenants = []config.BillingTenantConfig{{Name: "tenant-b", Plan: "meter"}}
	h := newBillingHarness(t, cfg, quotaTenantsAB(), clock)

	stream, pub := attachPublisher(t, h.server, "b/live", "p1")
	release := attachSubscriber(t, stream, "rtmp")
	clock.Advance(time.Second)
	release()
	stream.RemovePublisherIf(pub)

	view, err := h.module.queryPeriodView(httptest.NewRequest(http.MethodGet, "/api/v1/billing/usage", nil))
	if err != nil {
		t.Fatalf("queryPeriodView: %v", err)
	}
	if len(view.Statements) != 1 {
		t.Fatalf("statements = %+v", view.Statements)
	}
	charges := view.Statements[0].Charges
	if charges.PublisherHours.Micros != 5 || charges.PublisherHours.Billable != 1 {
		t.Fatalf("publisher charge = %+v, want 5 micros", charges.PublisherHours)
	}
	if charges.SubscriberHours.Micros != 0 || charges.SubscriberHours.Billable != 1 {
		t.Fatalf("subscriber charge = %+v, want 0 micros", charges.SubscriberHours)
	}
}

func TestMulDivFloorHandlesLargeProducts(t *testing.T) {
	a := int64(math.MaxInt64 / 1000)
	b := int64(1_000_000_000_000)
	exact := new(big.Int).Quo(new(big.Int).Mul(big.NewInt(a), big.NewInt(b)), big.NewInt(3600))
	if exact.IsInt64() {
		t.Fatalf("test product %s should exceed int64", exact.String())
	}
	if got := mulDivFloor(a, b, 3600); got != math.MaxInt64 {
		t.Fatalf("mulDivFloor large = %d, want MaxInt64", got)
	}
	if got := mulDivFloor(1800, 20_000, 3600); got != 10_000 {
		t.Fatalf("mulDivFloor(1800, 20000, 3600) = %d, want 10000", got)
	}
	if got := mulDivFloor(1, 20_000, 3600); got != 5 {
		t.Fatalf("mulDivFloor(1, 20000, 3600) = %d, want 5", got)
	}
	if got := mulDivFloor(0, 20_000, 3600); got != 0 {
		t.Fatalf("mulDivFloor(0) = %d, want 0", got)
	}
	if got := mulDivFloor(-5, 20_000, 3600); got != 0 {
		t.Fatalf("mulDivFloor(-5) = %d, want 0", got)
	}
	if got := mulDivFloor(100, 100, 0); got != 0 {
		t.Fatalf("mulDivFloor zero divisor = %d, want 0", got)
	}
}

func TestPeriodRollsAtCalendarMonthBoundaryInTimezone(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	clock := newFakeClock(time.Date(2026, 12, 31, 23, 59, 0, 0, loc))
	cfg := billingConfig(proPlan())
	cfg.Timezone = "Asia/Shanghai"
	cfg.Tenants = []config.BillingTenantConfig{{Name: "tenant-a", Plan: "pro"}}
	h := newBillingHarness(t, cfg, quotaTenantsAB(), clock)

	stream, pub := attachPublisher(t, h.server, "a/live", "p1")
	clock.Advance(2 * time.Minute)

	summary, ok := h.module.BillingTenantSummary("tenant-a")
	if !ok {
		t.Fatal("tenant-a summary missing")
	}
	if summary.Period != "2027-01" || summary.Usage.PublisherSeconds != 60 {
		t.Fatalf("summary after roll = %+v", summary)
	}

	current, err := h.module.queryPeriodView(httptest.NewRequest(http.MethodGet, "/api/v1/billing/usage", nil))
	if err != nil {
		t.Fatalf("queryPeriodView current: %v", err)
	}
	if current.Period != "2027-01" || !current.Current {
		t.Fatalf("current view = %+v", current)
	}
	if !current.Start.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, loc)) || !current.End.Equal(time.Date(2027, 2, 1, 0, 0, 0, 0, loc)) {
		t.Fatalf("current bounds = %s .. %s", current.Start, current.End)
	}
	if current.Timezone != "Asia/Shanghai" || len(current.Statements) != 1 || current.Statements[0].Usage.PublisherSeconds != 60 {
		t.Fatalf("current statements = %+v", current)
	}

	previous, err := h.module.queryPeriodView(httptest.NewRequest(http.MethodGet, "/api/v1/billing/usage?period=2026-12", nil))
	if err != nil {
		t.Fatalf("queryPeriodView previous: %v", err)
	}
	if previous.Period != "2026-12" || previous.Current {
		t.Fatalf("previous view = %+v", previous)
	}
	if !previous.Start.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, loc)) || !previous.End.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, loc)) {
		t.Fatalf("previous bounds = %s .. %s", previous.Start, previous.End)
	}
	if len(previous.Statements) != 1 || previous.Statements[0].Usage.PublisherSeconds != 60 {
		t.Fatalf("previous statements = %+v", previous.Statements)
	}

	stream.RemovePublisherIf(pub)
	st := h.module.Status()
	if st.CurrentPeriod != "2027-01" || !st.PeriodStart.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, loc)) ||
		!st.PeriodEnd.Equal(time.Date(2027, 2, 1, 0, 0, 0, 0, loc)) {
		t.Fatalf("status period = %+v", st)
	}
	if len(st.HistoryPeriods) != 1 || st.HistoryPeriods[0] != "2026-12" {
		t.Fatalf("history periods = %+v", st.HistoryPeriods)
	}
}

func TestPeriodBoundsRespectDaylightSavingTime(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	// 2026-03-31 23:30 EDT is 2026-04-01 03:30 UTC.
	clock := newFakeClock(time.Date(2026, 3, 31, 23, 30, 0, 0, loc))
	cfg := billingConfig(proPlan())
	cfg.Timezone = "America/New_York"
	cfg.Tenants = []config.BillingTenantConfig{{Name: "tenant-a", Plan: "pro"}}
	h := newBillingHarness(t, cfg, quotaTenantsAB(), clock)

	stream, pub := attachPublisher(t, h.server, "a/live", "p1")
	clock.Advance(time.Hour)

	st := h.module.Status()
	if st.CurrentPeriod != "2026-04" {
		t.Fatalf("current period = %q, want 2026-04", st.CurrentPeriod)
	}
	if want := time.Date(2026, 4, 1, 0, 0, 0, 0, loc); !st.PeriodStart.Equal(want) {
		t.Fatalf("period start = %s, want %s", st.PeriodStart, want)
	}
	if want := time.Date(2026, 5, 1, 0, 0, 0, 0, loc); !st.PeriodEnd.Equal(want) {
		t.Fatalf("period end = %s, want %s", st.PeriodEnd, want)
	}

	previous, err := h.module.queryPeriodView(httptest.NewRequest(http.MethodGet, "/api/v1/billing/usage?period=2026-03", nil))
	if err != nil {
		t.Fatalf("queryPeriodView: %v", err)
	}
	wantDuration := 31*24*time.Hour - time.Hour
	if got := previous.End.Sub(previous.Start); got != wantDuration {
		t.Fatalf("march span = %s, want %s", got, wantDuration)
	}
	if len(previous.Statements) != 1 || previous.Statements[0].Usage.PublisherSeconds != 1800 {
		t.Fatalf("march statements = %+v", previous.Statements)
	}
	stream.RemovePublisherIf(pub)
}

func TestHistoryRetentionKeepsTwelvePeriods(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC))
	cfg := billingConfig(proPlan())
	cfg.Tenants = []config.BillingTenantConfig{{Name: "tenant-a", Plan: "pro"}}
	h := newBillingHarness(t, cfg, quotaTenantsAB(), clock)

	stream, pub := attachPublisher(t, h.server, "a/live", "p1")
	for i := 0; i < 15; i++ {
		clock.Advance(30 * 24 * time.Hour)
	}
	stream.RemovePublisherIf(pub)

	st := h.module.Status()
	if st.CurrentPeriod != "2027-04" {
		t.Fatalf("current period = %q, want 2027-04", st.CurrentPeriod)
	}
	if len(st.HistoryPeriods) != billingMaxHistoryPeriods {
		t.Fatalf("history periods = %+v", st.HistoryPeriods)
	}
	if st.HistoryPeriods[0] != "2026-04" || st.HistoryPeriods[len(st.HistoryPeriods)-1] != "2027-03" {
		t.Fatalf("history range = %s .. %s", st.HistoryPeriods[0], st.HistoryPeriods[len(st.HistoryPeriods)-1])
	}
	if len(h.module.history) != billingMaxHistoryPeriods {
		t.Fatalf("history map size = %d", len(h.module.history))
	}
	dropped, err := h.module.queryPeriodView(httptest.NewRequest(http.MethodGet, "/api/v1/billing/usage?period=2026-01", nil))
	if err != nil {
		t.Fatalf("queryPeriodView dropped: %v", err)
	}
	if len(dropped.Statements) != 0 || dropped.Totals != (core.BillingTotals{}) {
		t.Fatalf("dropped period statements = %+v", dropped.Statements)
	}
	kept, err := h.module.queryPeriodView(httptest.NewRequest(http.MethodGet, "/api/v1/billing/usage?period=2026-04", nil))
	if err != nil {
		t.Fatalf("queryPeriodView kept: %v", err)
	}
	if len(kept.Statements) != 1 || kept.Statements[0].Usage.PublisherSeconds != 30*24*3600 {
		t.Fatalf("kept statements = %+v", kept.Statements)
	}
}

func TestReloadRebindsPlanAndReconcilesLiveUsage(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	cfg := billingConfig(proPlan())
	cfg.Tenants = []config.BillingTenantConfig{{Name: "tenant-a", Plan: "pro"}}
	h := newBillingHarness(t, cfg, quotaTenantsAB(), clock)

	stream, pub := attachPublisher(t, h.server, "a/live", "p1")
	clock.Advance(60 * time.Second)

	// Reload without tenant-a's binding: live usage stops accruing and the
	// tenant's accrued period usage is kept.
	unbound := *h.server.Config()
	unbound.Billing = config.BillingConfig{
		Enabled:  true,
		Currency: "USD",
		Timezone: "UTC",
		Plans:    []config.BillingPlanConfig{proPlan()},
	}
	h.server.UpdateConfig(&unbound)
	if _, ok := h.module.BillingTenantSummary("tenant-a"); ok {
		t.Fatal("unbound tenant-a still reported a summary")
	}
	clock.Advance(60 * time.Second)
	stream.RemovePublisherIf(pub)

	// Rebind tenant-a: earlier usage is kept and accrual resumes from the
	// reload time only.
	rebound := *h.server.Config()
	rebound.Billing = config.BillingConfig{
		Enabled:  true,
		Currency: "USD",
		Timezone: "UTC",
		Plans:    []config.BillingPlanConfig{proPlan()},
		Tenants:  []config.BillingTenantConfig{{Name: "tenant-a", Plan: "pro"}},
	}
	h.server.UpdateConfig(&rebound)
	summary, ok := h.module.BillingTenantSummary("tenant-a")
	if !ok {
		t.Fatal("rebound tenant-a summary missing")
	}
	if summary.Usage.PublisherSeconds != 60 {
		t.Fatalf("usage after unbind = %d, want 60", summary.Usage.PublisherSeconds)
	}

	stream2, pub2 := attachPublisher(t, h.server, "a/live", "p2")
	clock.Advance(30 * time.Second)
	stream2.RemovePublisherIf(pub2)
	summary, _ = h.module.BillingTenantSummary("tenant-a")
	if summary.Usage.PublisherSeconds != 90 {
		t.Fatalf("usage after rebind = %d, want 90", summary.Usage.PublisherSeconds)
	}

	// A reload that changes restart-only settings keeps the running ones and
	// applies the new rate card.
	retariff := *h.server.Config()
	cheaper := proPlan()
	cheaper.BaseFeeMicros = 1_000_000
	retariff.Billing = config.BillingConfig{
		Enabled:  false,
		Currency: "EUR",
		Timezone: "Asia/Shanghai",
		Plans:    []config.BillingPlanConfig{cheaper},
		Tenants:  []config.BillingTenantConfig{{Name: "tenant-a", Plan: "pro"}},
	}
	h.server.UpdateConfig(&retariff)
	status := h.module.Status()
	if !status.Enabled || status.Currency != "USD" || status.Timezone != "UTC" {
		t.Fatalf("restart-only settings changed: %+v", status)
	}
	summary, ok = h.module.BillingTenantSummary("tenant-a")
	if !ok || summary.BaseFeeMicros != 1_000_000 {
		t.Fatalf("reloaded rate card not applied: %+v", summary)
	}
}

func TestReloadReconcilesQuotaTenantChanges(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	cfg := billingConfig(proPlan())
	cfg.Tenants = []config.BillingTenantConfig{
		{Name: "tenant-a", Plan: "pro"},
		{Name: "tenant-b", Plan: "pro"},
	}
	h := newBillingHarness(t, cfg, quotaTenantsAB(), clock)

	stream, pub := attachPublisher(t, h.server, "a/live", "p1")
	clock.Advance(60 * time.Second)

	next := *h.server.Config()
	next.Quota.Tenants = []config.QuotaTenantConfig{{Name: "tenant-b", StreamPattern: "a/*"}}
	h.server.UpdateConfig(&next)

	clock.Advance(30 * time.Second)
	stream.RemovePublisherIf(pub)

	summaryA, ok := h.module.BillingTenantSummary("tenant-a")
	if !ok || summaryA.Usage.PublisherSeconds != 60 {
		t.Fatalf("tenant-a summary = %+v, ok=%v", summaryA, ok)
	}
	summaryB, _ := h.module.BillingTenantSummary("tenant-b")
	if summaryB.Usage.PublisherSeconds != 30 {
		t.Fatalf("tenant-b summary = %+v", summaryB)
	}
}

func TestStatusAndRoutes(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	cfg := billingConfig(proPlan(), freePlan())
	cfg.DefaultPlan = "pro"
	cfg.Tenants = []config.BillingTenantConfig{
		{Name: "tenant-b", Plan: "free"},
		{Name: "tenant-a", Plan: "pro"},
	}
	h := newBillingHarness(t, cfg, quotaTenantsAB(), clock)

	handlers := h.server.APIHandlers()
	for pattern, wantPerm := range map[string]string{
		"GET /api/v1/billing/status":    "billing:read",
		"GET /api/v1/billing/usage":     "billing:read",
		"GET /api/v1/billing/usage.csv": "billing:read",
	} {
		handler, ok := handlers[pattern]
		if !ok {
			t.Fatalf("handler %q not registered", pattern)
		}
		permissioned, ok := handler.(core.APIPermissionHandler)
		if !ok || permissioned.APIPermission() != wantPerm {
			t.Fatalf("handler %q permission = %v, want %q", pattern, ok, wantPerm)
		}
	}

	w := httptest.NewRecorder()
	handlers["GET /api/v1/billing/status"].ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/billing/status", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status code = %d", w.Code)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}
	if got := w.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q", got)
	}
	var status core.BillingStatus
	if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if !status.Enabled || status.Currency != "USD" || status.Timezone != "UTC" || status.DefaultPlan != "pro" {
		t.Fatalf("status = %+v", status)
	}
	if status.CurrentPeriod != "2026-12" || !status.PeriodStart.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) ||
		!status.PeriodEnd.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("status period = %+v", status)
	}
	if len(status.Plans) != 2 || status.Plans[0].Name != "free" || status.Plans[1].Name != "pro" {
		t.Fatalf("plans = %+v", status.Plans)
	}
	pro := proPlan()
	wantPro := core.BillingPlan{
		Name:                    pro.Name,
		BaseFeeMicros:           pro.BaseFeeMicros,
		IncludedPublisherHours:  pro.IncludedPublisherHours,
		IncludedSubscriberHours: pro.IncludedSubscriberHours,
		IncludedVoiceHours:      pro.IncludedVoiceHours,
		IncludedAnalyzeGiB:      pro.IncludedAnalyzeGiB,
		IncludedCaptureGiB:      pro.IncludedCaptureGiB,
		PublisherHourMicros:     pro.PublisherHourMicros,
		SubscriberHourMicros:    pro.SubscriberHourMicros,
		VoiceHourMicros:         pro.VoiceHourMicros,
		AnalyzeGiBMicros:        pro.AnalyzeGiBMicros,
		CaptureGiBMicros:        pro.CaptureGiBMicros,
	}
	if status.Plans[1] != wantPro {
		t.Fatalf("pro plan = %+v, want %+v", status.Plans[1], wantPro)
	}
	if len(status.Tenants) != 2 || status.Tenants[0] != (core.BillingTenantBinding{Tenant: "tenant-a", Plan: "pro"}) ||
		status.Tenants[1] != (core.BillingTenantBinding{Tenant: "tenant-b", Plan: "free"}) {
		t.Fatalf("tenants = %+v", status.Tenants)
	}
	if status.HistoryPeriods == nil || len(status.HistoryPeriods) != 0 {
		t.Fatalf("history periods = %#v", status.HistoryPeriods)
	}
	if status.HistoryLimit != billingMaxHistoryPeriods || status.Persist != nil {
		t.Fatalf("status limit/persist = %+v", status)
	}
	if !strings.Contains(w.Body.String(), `"history_periods":[]`) {
		t.Fatalf("status body history_periods = %s", w.Body.String())
	}
}

func TestUsageEndpointReturnsPeriodView(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	cfg := billingConfig(proPlan())
	cfg.Tenants = []config.BillingTenantConfig{{Name: "tenant-a", Plan: "pro"}}
	h := newBillingHarness(t, cfg, quotaTenantsAB(), clock)

	stream, pub := attachPublisher(t, h.server, "a/live", "p1")
	clock.Advance(90 * time.Second)
	release := attachSubscriber(t, stream, "rtmp")
	clock.Advance(30 * time.Second)
	release()
	clock.Advance(10 * time.Second)
	stream.RemovePublisherIf(pub)

	handler := h.server.APIHandlers()["GET /api/v1/billing/usage"]
	if handler == nil {
		t.Fatal("usage handler not registered")
	}

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/billing/usage", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status code = %d body = %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}
	if got := w.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q", got)
	}
	var view core.BillingPeriodView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode view: %v", err)
	}
	if !view.Enabled || view.Currency != "USD" || view.Timezone != "UTC" || view.Period != "2026-12" || !view.Current {
		t.Fatalf("view = %+v", view)
	}
	if !view.Start.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) || !view.End.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("view bounds = %s .. %s", view.Start, view.End)
	}
	if len(view.Statements) != 1 {
		t.Fatalf("statements = %+v", view.Statements)
	}
	stmt := view.Statements[0]
	if stmt.Tenant != "tenant-a" || stmt.Plan != "pro" {
		t.Fatalf("statement = %+v", stmt)
	}
	if stmt.Usage != (core.BillingUsage{PublisherSeconds: 130, SubscriberSeconds: 30}) {
		t.Fatalf("statement usage = %+v", stmt.Usage)
	}
	if view.Totals != (core.BillingTotals{BaseFeeMicros: 49_000_000, TotalMicros: 49_000_000}) {
		t.Fatalf("totals = %+v", view.Totals)
	}

	for _, tc := range []struct {
		query string
		want  int
		text  string
	}{
		{"?period=2026-13", http.StatusBadRequest, "YYYY-MM"},
		{"?period=2026-1", http.StatusBadRequest, "YYYY-MM"},
		{"?period=2027-01", http.StatusBadRequest, "future"},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/billing/usage"+tc.query, nil))
		if w.Code != tc.want {
			t.Fatalf("query %q status = %d, want %d", tc.query, w.Code, tc.want)
		}
		var body map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("query %q decode error body: %v", tc.query, err)
		}
		if !strings.Contains(body["error"], tc.text) {
			t.Fatalf("query %q error = %q, want %q", tc.query, body["error"], tc.text)
		}
	}

	unknown := httptest.NewRecorder()
	handler.ServeHTTP(unknown, httptest.NewRequest(http.MethodGet, "/api/v1/billing/usage?period=2020-01", nil))
	if unknown.Code != http.StatusOK {
		t.Fatalf("unknown period status = %d", unknown.Code)
	}
	var unknownView core.BillingPeriodView
	if err := json.Unmarshal(unknown.Body.Bytes(), &unknownView); err != nil {
		t.Fatalf("decode unknown view: %v", err)
	}
	if unknownView.Current || unknownView.Period != "2020-01" || len(unknownView.Statements) != 0 || unknownView.Totals != (core.BillingTotals{}) {
		t.Fatalf("unknown view = %+v", unknownView)
	}

	other := httptest.NewRecorder()
	handler.ServeHTTP(other, httptest.NewRequest(http.MethodGet, "/api/v1/billing/usage?tenant=tenant-b", nil))
	var otherView core.BillingPeriodView
	if err := json.Unmarshal(other.Body.Bytes(), &otherView); err != nil {
		t.Fatalf("decode other view: %v", err)
	}
	if len(otherView.Statements) != 0 || otherView.Totals != (core.BillingTotals{}) {
		t.Fatalf("filtered view = %+v", otherView)
	}

	// Move into the next period: the closed period is served from history.
	clock.Set(time.Date(2027, 1, 5, 0, 0, 0, 0, time.UTC))
	next := httptest.NewRecorder()
	handler.ServeHTTP(next, httptest.NewRequest(http.MethodGet, "/api/v1/billing/usage", nil))
	var nextView core.BillingPeriodView
	if err := json.Unmarshal(next.Body.Bytes(), &nextView); err != nil {
		t.Fatalf("decode next view: %v", err)
	}
	if nextView.Period != "2027-01" || !nextView.Current || len(nextView.Statements) != 1 {
		t.Fatalf("next view = %+v", nextView)
	}
	if nextView.Statements[0].Usage != (core.BillingUsage{}) || nextView.Statements[0].BaseFeeMicros != 49_000_000 {
		t.Fatalf("next statement = %+v", nextView.Statements[0])
	}

	closed := httptest.NewRecorder()
	handler.ServeHTTP(closed, httptest.NewRequest(http.MethodGet, "/api/v1/billing/usage?period=2026-12&tenant=tenant-a", nil))
	var closedView core.BillingPeriodView
	if err := json.Unmarshal(closed.Body.Bytes(), &closedView); err != nil {
		t.Fatalf("decode closed view: %v", err)
	}
	if closedView.Current || closedView.Period != "2026-12" || len(closedView.Statements) != 1 {
		t.Fatalf("closed view = %+v", closedView)
	}
	if closedView.Statements[0].Usage != (core.BillingUsage{PublisherSeconds: 130, SubscriberSeconds: 30}) {
		t.Fatalf("closed statement = %+v", closedView.Statements[0])
	}
}

func TestUsageCSVEndpoint(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	cfg := billingConfig(proPlan())
	cfg.Tenants = []config.BillingTenantConfig{{Name: "tenant-a", Plan: "pro"}}
	h := newBillingHarness(t, cfg, quotaTenantsAB(), clock)
	_, _ = attachPublisher(t, h.server, "a/live", "p1")
	h.server.RecordVoiceSeconds("a/live", 3600)
	h.server.RecordAnalyzeBytes("a/live", 5<<30+(1<<29))

	handler := h.server.APIHandlers()["GET /api/v1/billing/usage.csv"]
	if handler == nil {
		t.Fatal("usage.csv handler not registered")
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/billing/usage.csv", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status code = %d body = %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Content-Type"); got != "text/csv; charset=utf-8" {
		t.Fatalf("Content-Type = %q", got)
	}
	if got := w.Header().Get("Content-Disposition"); got != `attachment; filename="billing-2026-12.csv"` {
		t.Fatalf("Content-Disposition = %q", got)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}
	records, err := csv.NewReader(strings.NewReader(w.Body.String())).ReadAll()
	if err != nil {
		t.Fatalf("parse csv: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("csv rows = %#v", records)
	}
	wantHeader := []string{
		"period", "currency", "tenant", "plan",
		"publisher_seconds", "subscriber_seconds", "voice_seconds", "analyze_bytes", "capture_bytes",
		"publisher_charge_micros", "subscriber_charge_micros", "voice_charge_micros", "analyze_charge_micros", "capture_charge_micros",
		"base_fee_micros", "usage_micros", "total_micros",
	}
	if strings.Join(records[0], ",") != strings.Join(wantHeader, ",") {
		t.Fatalf("csv header = %#v, want %#v", records[0], wantHeader)
	}
	wantRow := []string{
		"2026-12", "USD", "tenant-a", "pro",
		"0", "0", "3600", "5905580032", "0",
		"0", "0", "50000", "50000", "0",
		"49000000", "100000", "49100000",
	}
	if strings.Join(records[1], ",") != strings.Join(wantRow, ",") {
		t.Fatalf("csv row = %#v, want %#v", records[1], wantRow)
	}

	bad := httptest.NewRecorder()
	handler.ServeHTTP(bad, httptest.NewRequest(http.MethodGet, "/api/v1/billing/usage.csv?period=bad", nil))
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("bad period status = %d", bad.Code)
	}
	if got := bad.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("bad period Content-Type = %q", got)
	}
	var body map[string]string
	if err := json.Unmarshal(bad.Body.Bytes(), &body); err != nil || !strings.Contains(body["error"], "YYYY-MM") {
		t.Fatalf("bad period body = %s err=%v", bad.Body.String(), err)
	}
}

package quota

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func testModule(t *testing.T, cfg config.QuotaConfig) (*Module, *core.Server) {
	t.Helper()
	full := config.Defaults()
	full.Quota = cfg
	server := core.NewServer(full)
	m := NewModule()
	if err := m.Init(server); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return m, server
}

func quotaTenant(name, pattern string) config.QuotaTenantConfig {
	return config.QuotaTenantConfig{Name: name, StreamPattern: pattern}
}

func publishEvent(streamKey, publisherID string) *core.EventContext {
	return &core.EventContext{StreamKey: streamKey, PublisherID: publisherID}
}

func subscribeEvent(subscriberID string) *core.EventContext {
	return &core.EventContext{StreamKey: "live/cam", SubscriberID: subscriberID}
}

func TestDisabledModuleIsInert(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	tenant.MaxPublishers = 1
	m, _ := testModule(t, config.QuotaConfig{Enabled: false, Tenants: []config.QuotaTenantConfig{tenant}})

	if hooks := m.Hooks(); len(hooks) != 0 {
		t.Fatalf("disabled module registered %d hooks", len(hooks))
	}
	for i := 0; i < 3; i++ {
		if err := m.onPublish(publishEvent("live/cam", "pub")); err != nil {
			t.Fatalf("disabled publish %d: %v", i, err)
		}
		if err := m.AcquireAnalyzeSession("live/cam", "sess"); err != nil {
			t.Fatalf("disabled analyze admission: %v", err)
		}
	}
	if err := m.AllowCapture("live/cam"); err != nil {
		t.Fatalf("disabled capture admission: %v", err)
	}
}

func TestPublishLimitAndRelease(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	tenant.MaxPublishers = 2
	m, _ := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}})

	if err := m.onPublish(publishEvent("live/cam", "p1")); err != nil {
		t.Fatalf("publish p1: %v", err)
	}
	if err := m.onPublish(publishEvent("live/cam", "p2")); err != nil {
		t.Fatalf("publish p2: %v", err)
	}
	err := m.onPublish(publishEvent("live/cam", "p3"))
	if !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("publish p3 error = %v, want ErrQuotaExceeded", err)
	}
	// Streams outside every tenant glob are unmanaged.
	if err := m.onPublish(publishEvent("other/cam", "p4")); err != nil {
		t.Fatalf("unmanaged publish: %v", err)
	}
	if err := m.onPublishStop(publishEvent("live/cam", "p1")); err != nil {
		t.Fatalf("stop p1: %v", err)
	}
	if err := m.onPublish(publishEvent("live/cam", "p3")); err != nil {
		t.Fatalf("publish after release: %v", err)
	}

	st := m.status()
	if len(st.Tenants) != 1 {
		t.Fatalf("tenants = %d", len(st.Tenants))
	}
	if st.Tenants[0].Usage.Publishers != 2 {
		t.Fatalf("usage publishers = %d, want 2", st.Tenants[0].Usage.Publishers)
	}
	if st.Tenants[0].Counters.RejectedPublishers != 1 {
		t.Fatalf("rejected publishers = %d, want 1", st.Tenants[0].Counters.RejectedPublishers)
	}
	if st.Tenants[0].Counters.AdmittedPublishers != 3 {
		t.Fatalf("admitted publishers = %d, want 3", st.Tenants[0].Counters.AdmittedPublishers)
	}
}

func TestSubscribeLimitAndRelease(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	tenant.MaxSubscribers = 1
	m, _ := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}})

	if err := m.onSubscribe(subscribeEvent("s1")); err != nil {
		t.Fatalf("subscribe s1: %v", err)
	}
	if err := m.onSubscribe(subscribeEvent("s2")); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("subscribe s2 error = %v, want ErrQuotaExceeded", err)
	}
	if err := m.onSubscribeStop(subscribeEvent("s1")); err != nil {
		t.Fatalf("stop s1: %v", err)
	}
	if err := m.onSubscribe(subscribeEvent("s2")); err != nil {
		t.Fatalf("subscribe after release: %v", err)
	}
}

func TestRepeatAdmissionsAreIdempotent(t *testing.T) {
	tenant := quotaTenant("a", "*")
	tenant.MaxPublishers = 1
	tenant.MaxSubscribers = 1
	m, _ := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}})

	if err := m.onPublish(publishEvent("live/cam", "p1")); err != nil {
		t.Fatal(err)
	}
	if err := m.onPublish(publishEvent("live/cam", "p1")); err != nil {
		t.Fatalf("duplicate publish: %v", err)
	}
	if err := m.onSubscribe(subscribeEvent("s1")); err != nil {
		t.Fatal(err)
	}
	if err := m.onSubscribe(subscribeEvent("s1")); err != nil {
		t.Fatalf("duplicate subscribe: %v", err)
	}
	st := m.status()
	if st.Tenants[0].Usage.Publishers != 1 || st.Tenants[0].Usage.Subscribers != 1 {
		t.Fatalf("usage = %+v", st.Tenants[0].Usage)
	}
}

func TestAnalyzeAndVoiceAdmission(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	tenant.MaxAnalyzeSessions = 1
	tenant.MaxVoiceCalls = 1
	m, _ := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}})

	if err := m.AcquireAnalyzeSession("live/cam", "sess1"); err != nil {
		t.Fatalf("analyze sess1: %v", err)
	}
	if err := m.AcquireAnalyzeSession("live/cam", "sess1"); err != nil {
		t.Fatalf("repeat analyze sess1: %v", err)
	}
	if err := m.AcquireAnalyzeSession("live/cam", "sess2"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("analyze sess2 error = %v, want ErrQuotaExceeded", err)
	}
	m.ReleaseAnalyzeSession("sess1")
	m.ReleaseAnalyzeSession("sess1")
	if err := m.AcquireAnalyzeSession("live/cam", "sess2"); err != nil {
		t.Fatalf("analyze sess2 after release: %v", err)
	}

	if err := m.AcquireVoiceCall("live/cam", "call1"); err != nil {
		t.Fatalf("voice call1: %v", err)
	}
	if err := m.AcquireVoiceCall("live/cam", "call2"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("voice call2 error = %v, want ErrQuotaExceeded", err)
	}
	m.ReleaseVoiceCall("call1")
	if err := m.AcquireVoiceCall("live/cam", "call2"); err != nil {
		t.Fatalf("voice call2 after release: %v", err)
	}

	// Unmanaged streams are admitted without tracking.
	if err := m.AcquireAnalyzeSession("other/cam", "unmanaged"); err != nil {
		t.Fatalf("unmanaged analyze: %v", err)
	}
}

func TestCaptureByteWindow(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	tenant := quotaTenant("a", "live/*")
	tenant.MaxCaptureBytes = 1000
	m, _ := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}})
	m.now = func() time.Time { return now }

	if err := m.AllowCapture("live/cam"); err != nil {
		t.Fatalf("initial capture admission: %v", err)
	}
	m.RecordCaptureBytes("live/cam", 600)
	if err := m.AllowCapture("live/cam"); err != nil {
		t.Fatalf("capture admission under limit: %v", err)
	}
	m.RecordCaptureBytes("live/cam", 500)
	if err := m.AllowCapture("live/cam"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("capture admission over limit error = %v, want ErrQuotaExceeded", err)
	}
	if got := m.status().Tenants[0].Usage.CaptureBytes; got != 1100 {
		t.Fatalf("capture bytes = %d, want 1100", got)
	}

	now = now.Add(2 * time.Minute)
	if err := m.AllowCapture("live/cam"); err != nil {
		t.Fatalf("capture admission after window expiry: %v", err)
	}
	if got := m.status().Tenants[0].Usage.CaptureBytes; got != 0 {
		t.Fatalf("capture bytes after expiry = %d, want 0", got)
	}
}

func TestAnalysisAndVoiceMetrics(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	m, _ := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}})

	m.RecordAnalyzeBytes("live/cam", 4096)
	m.RecordAnalyzeBytes("live/cam", 2048)
	m.RecordVoiceSeconds("live/cam", 30)
	m.RecordCaptureBytes("live/cam", 0) // ignored
	m.RecordAnalyzeBytes("other/cam", 1024)

	usage := m.status().Tenants[0].Usage
	if usage.AnalyzeBytes != 6144 {
		t.Fatalf("analyze bytes = %d, want 6144", usage.AnalyzeBytes)
	}
	if usage.VoiceSeconds != 30 {
		t.Fatalf("voice seconds = %d, want 30", usage.VoiceSeconds)
	}
}

func TestFirstMatchingTenantWins(t *testing.T) {
	specific := quotaTenant("specific", "live/cam*")
	specific.MaxPublishers = 1
	fallback := quotaTenant("fallback", "*")
	fallback.MaxPublishers = 2
	m, _ := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{specific, fallback}})

	if err := m.onPublish(publishEvent("live/camera", "p1")); err != nil {
		t.Fatal(err)
	}
	if err := m.onPublish(publishEvent("live/camera", "p2")); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("specific tenant limit not applied: %v", err)
	}
	if err := m.onPublish(publishEvent("live/other", "p3")); err != nil {
		t.Fatal(err)
	}
	if err := m.onPublish(publishEvent("live/other", "p4")); err != nil {
		t.Fatal(err)
	}
	if err := m.onPublish(publishEvent("live/other", "p5")); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("fallback tenant limit not applied: %v", err)
	}
}

func TestReloadUpdatesLimitsAndPreservesState(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	tenant.MaxPublishers = 1
	m, server := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}})

	if err := m.onPublish(publishEvent("live/cam", "p1")); err != nil {
		t.Fatal(err)
	}
	if err := m.onPublish(publishEvent("live/cam", "p2")); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatal("limit was not enforced before reload")
	}

	next := *server.Config()
	next.Quota = config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}}
	next.Quota.Tenants[0].MaxPublishers = 2
	server.UpdateConfig(&next)
	if err := m.OnReload(server); err != nil {
		t.Fatal(err)
	}
	if err := m.onPublish(publishEvent("live/cam", "p2")); err != nil {
		t.Fatalf("publish after limit increase: %v", err)
	}

	// Removing the tenant keeps its stored admission; the stop becomes a no-op.
	next.Quota.Tenants = nil
	server.UpdateConfig(&next)
	if err := m.OnReload(server); err != nil {
		t.Fatal(err)
	}
	if err := m.onPublishStop(publishEvent("live/cam", "p1")); err != nil {
		t.Fatalf("stop after tenant removal: %v", err)
	}
	if st := m.status(); len(st.Tenants) != 0 {
		t.Fatalf("removed tenant still reported: %+v", st.Tenants)
	}
}

func TestStatusEndpoint(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	tenant.MaxPublishers = 2
	m, _ := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}})
	if err := m.onPublish(publishEvent("live/cam", "p1")); err != nil {
		t.Fatal(err)
	}

	recorder := httptest.NewRecorder()
	m.handleStatus(recorder, httptest.NewRequest(http.MethodGet, apiPrefix+"/status", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status code = %d", recorder.Code)
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}
	var body Status
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if !body.Enabled || body.Window != "1m0s" {
		t.Fatalf("status = %+v", body)
	}
	if len(body.Tenants) != 1 || body.Tenants[0].Usage.Publishers != 1 {
		t.Fatalf("tenants = %+v", body.Tenants)
	}
	if body.Totals.AdmittedPublishers != 1 {
		t.Fatalf("totals = %+v", body.Totals)
	}
}

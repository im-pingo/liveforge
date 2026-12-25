package quota

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

func testModule(t *testing.T, cfg config.QuotaConfig) (*Module, *core.Server) {
	t.Helper()
	full := config.Defaults()
	full.Stream.IdleTimeout = time.Hour
	full.Stream.NoPublisherTimeout = time.Hour
	full.Quota = cfg
	server := core.NewServer(full)
	m := NewModule()
	if err := m.Init(server); err != nil {
		t.Fatalf("Init: %v", err)
	}
	for _, hook := range m.Hooks() {
		server.GetEventBus().Register(hook)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m, server
}

func quotaTenant(name, pattern string) config.QuotaTenantConfig {
	return config.QuotaTenantConfig{Name: name, StreamPattern: pattern}
}

type testPublisher struct {
	id    string
	relay bool
}

func (p *testPublisher) ID() string                    { return p.id }
func (p *testPublisher) MediaInfo() *avframe.MediaInfo { return &avframe.MediaInfo{} }
func (p *testPublisher) Close() error                  { return nil }

type relayPublisher struct{ testPublisher }

func (*relayPublisher) ClusterRelay() bool { return true }

// publish runs the synchronous admission hook and then attaches a publisher
// the way protocol adapters do.
func publish(t *testing.T, server *core.Server, streamKey, id string) (*core.Stream, core.Publisher, error) {
	t.Helper()
	ctx := &core.EventContext{StreamKey: streamKey, PublisherID: id, Protocol: "rtmp"}
	if err := server.GetEventBus().EmitSync(core.EventPublish, ctx); err != nil {
		return nil, nil, err
	}
	stream, err := server.StreamHub().GetOrCreate(streamKey)
	if err != nil {
		t.Fatalf("GetOrCreate(%s): %v", streamKey, err)
	}
	pub := &testPublisher{id: id}
	if err := stream.SetPublisher(pub); err != nil {
		t.Fatalf("SetPublisher(%s): %v", id, err)
	}
	return stream, pub, nil
}

func mustPublish(t *testing.T, server *core.Server, streamKey, id string) (*core.Stream, core.Publisher) {
	t.Helper()
	stream, pub, err := publish(t, server, streamKey, id)
	if err != nil {
		t.Fatalf("publish %s on %s: %v", id, streamKey, err)
	}
	return stream, pub
}

// subscribe runs the subscriber admission hook and attaches a subscriber.
func subscribe(t *testing.T, server *core.Server, stream *core.Stream, protocol string) (func(), error) {
	t.Helper()
	ctx := &core.EventContext{StreamKey: stream.Key(), Protocol: protocol}
	if err := server.GetEventBus().EmitSync(core.EventSubscribe, ctx); err != nil {
		return nil, err
	}
	snapshot := stream.StartupSnapshot()
	release, err := stream.AddSubscriberForGeneration(protocol, snapshot.Generation)
	if err != nil {
		t.Fatalf("AddSubscriberForGeneration: %v", err)
	}
	return release, nil
}

func usage(t *testing.T, m *Module, tenant string) core.QuotaUsage {
	t.Helper()
	for _, status := range m.status().Tenants {
		if status.Name == tenant {
			return status.Usage
		}
	}
	t.Fatalf("tenant %q missing from status", tenant)
	return core.QuotaUsage{}
}

func TestDisabledModuleIsInert(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	tenant.MaxPublishers = 1
	m, server := testModule(t, config.QuotaConfig{Enabled: false, Tenants: []config.QuotaTenantConfig{tenant}})

	if hooks := m.Hooks(); len(hooks) != 0 {
		t.Fatalf("disabled module registered %d hooks", len(hooks))
	}
	for i := 0; i < 3; i++ {
		if err := m.onPublish(&core.EventContext{StreamKey: "live/cam"}); err != nil {
			t.Fatalf("disabled publish %d: %v", i, err)
		}
		if err := m.AcquireAnalyzeSession("live/cam", "sess"); err != nil {
			t.Fatalf("disabled analyze admission: %v", err)
		}
	}
	if err := m.AllowCapture("live/cam"); err != nil {
		t.Fatalf("disabled capture admission: %v", err)
	}
	// A disabled module never observes stream usage.
	mustPublish(t, server, "live/cam", "p1")
	if got := len(m.publishers); got != 0 {
		t.Fatalf("disabled module tracked %d publishers", got)
	}
}

func TestPublishLimitReleasesOnPublisherDetach(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	tenant.MaxPublishers = 2
	m, server := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}})

	first, firstPub := mustPublish(t, server, "live/one", "p1")
	mustPublish(t, server, "live/two", "p2")
	if _, _, err := publish(t, server, "live/three", "p3"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("third publish error = %v, want ErrQuotaExceeded", err)
	}
	// Streams outside every tenant glob are unmanaged.
	mustPublish(t, server, "other/cam", "p4")

	// Protocol adapters deliver PublishStop asynchronously; quota must not
	// depend on it. Detaching the publisher is what frees the slot.
	if err := server.GetEventBus().EmitAsync(core.EventPublishStop, &core.EventContext{StreamKey: "live/one", PublisherID: "p1"}); err != nil {
		t.Fatal(err)
	}
	if !first.RemovePublisherIf(firstPub) {
		t.Fatal("RemovePublisherIf failed")
	}
	mustPublish(t, server, "live/three", "p3")

	st := m.status()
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

func TestPublishSlotReleasedWhenStreamIsDestroyed(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	tenant.MaxPublishers = 1
	m, server := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}})

	mustPublish(t, server, "live/one", "p1")
	// Removing the stream without any stop event still releases the slot.
	server.StreamHub().Remove("live/one")
	if got := usage(t, m, "a").Publishers; got != 0 {
		t.Fatalf("publishers after stream removal = %d, want 0", got)
	}
	mustPublish(t, server, "live/two", "p2")
}

func TestConcurrentPublishAdmissionCannotOvershootLimit(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	tenant.MaxPublishers = 1
	m, server := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}})

	// Two different streams pass admission before either publisher attaches.
	if err := server.GetEventBus().EmitSync(core.EventPublish, &core.EventContext{StreamKey: "live/one", PublisherID: "p1"}); err != nil {
		t.Fatalf("first admission: %v", err)
	}
	if err := server.GetEventBus().EmitSync(core.EventPublish, &core.EventContext{StreamKey: "live/two", PublisherID: "p2"}); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("second admission error = %v, want ErrQuotaExceeded while the first is reserved", err)
	}
	// A retry on the reserved stream is admitted without a second slot.
	if err := server.GetEventBus().EmitSync(core.EventPublish, &core.EventContext{StreamKey: "live/one", PublisherID: "p1-retry"}); err != nil {
		t.Fatalf("retry on reserved stream: %v", err)
	}
	stream, err := server.StreamHub().GetOrCreate("live/one")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.SetPublisher(&testPublisher{id: "p1"}); err != nil {
		t.Fatal(err)
	}
	if got := usage(t, m, "a").Publishers; got != 1 {
		t.Fatalf("publishers = %d, want 1", got)
	}
	if got := len(m.reservations); got != 0 {
		t.Fatalf("reservations after attach = %d, want 0", got)
	}
}

func TestExpiredPublishReservationIsReleased(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	tenant := quotaTenant("a", "live/*")
	tenant.MaxPublishers = 1
	m, server := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}})
	m.now = func() time.Time { return now }

	// The publish is admitted but its publisher never attaches.
	if err := server.GetEventBus().EmitSync(core.EventPublish, &core.EventContext{StreamKey: "live/one", PublisherID: "p1"}); err != nil {
		t.Fatal(err)
	}
	if err := server.GetEventBus().EmitSync(core.EventPublish, &core.EventContext{StreamKey: "live/two", PublisherID: "p2"}); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("admission during reservation = %v, want ErrQuotaExceeded", err)
	}
	now = now.Add(publishReservationTTL + time.Second)
	if err := server.GetEventBus().EmitSync(core.EventPublish, &core.EventContext{StreamKey: "live/two", PublisherID: "p2"}); err != nil {
		t.Fatalf("admission after the reservation expired: %v", err)
	}
}

func TestRepublishOnOccupiedStreamDoesNotConsumeSecondSlot(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	tenant.MaxPublishers = 1
	m, server := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}})

	stream, pub := mustPublish(t, server, "live/one", "p1")
	// A competing publish for the same stream passes quota; the stream itself
	// rejects the second publisher, and no slot is leaked.
	if err := server.GetEventBus().EmitSync(core.EventPublish, &core.EventContext{StreamKey: "live/one", PublisherID: "p2"}); err != nil {
		t.Fatalf("same-stream admission: %v", err)
	}
	if err := stream.SetPublisher(&testPublisher{id: "p2"}); err == nil {
		t.Fatal("stream accepted a second publisher")
	}
	stream.RemovePublisherIf(pub)
	if got := usage(t, m, "a").Publishers; got != 0 {
		t.Fatalf("publishers = %d, want 0", got)
	}
	mustPublish(t, server, "live/two", "p3")
}

func TestClusterRelaysAreNotTenantUsage(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	tenant.MaxPublishers = 1
	tenant.MaxSubscribers = 1
	m, server := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}})

	// A verified relay publish is admitted even when the tenant is full.
	mustPublish(t, server, "live/local", "p1")
	relayCtx := &core.EventContext{StreamKey: "live/relayed", PublisherID: "relay", Extra: map[string]any{core.ExtraClusterRelay: true}}
	if err := server.GetEventBus().EmitSync(core.EventPublish, relayCtx); err != nil {
		t.Fatalf("relay admission: %v", err)
	}
	relayStream, err := server.StreamHub().GetOrCreate("live/relayed")
	if err != nil {
		t.Fatal(err)
	}
	if err := relayStream.SetPublisher(&relayPublisher{testPublisher{id: "relay"}}); err != nil {
		t.Fatal(err)
	}
	// Relay legs that feed other nodes are not viewers.
	snapshot := relayStream.StartupSnapshot()
	release, err := relayStream.AddSubscriberForGeneration(core.RelaySubscriberProtocol("rtp"), snapshot.Generation)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	got := usage(t, m, "a")
	if got.Publishers != 1 || got.Subscribers != 0 {
		t.Fatalf("usage = %+v, want 1 publisher and 0 subscribers", got)
	}
	viewer, err := subscribe(t, server, relayStream, "hls")
	if err != nil {
		t.Fatalf("viewer on relayed stream: %v", err)
	}
	defer viewer()
	if got := usage(t, m, "a").Subscribers; got != 1 {
		t.Fatalf("subscribers = %d, want 1", got)
	}
}

func TestSubscribeLimitReleasesOnSubscriberDetach(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	tenant.MaxSubscribers = 1
	m, server := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}})

	stream, _ := mustPublish(t, server, "live/cam", "p1")
	release, err := subscribe(t, server, stream, "rtmp")
	if err != nil {
		t.Fatalf("first subscriber: %v", err)
	}
	if _, err := subscribe(t, server, stream, "hls"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("second subscriber error = %v, want ErrQuotaExceeded", err)
	}
	// SubscribeStop is asynchronous in every protocol; releasing the stream
	// attachment is what frees the slot.
	release()
	again, err := subscribe(t, server, stream, "hls")
	if err != nil {
		t.Fatalf("subscriber after release: %v", err)
	}
	again()
	counters := m.status().Tenants[0].Counters
	if counters.AdmittedSubscribers != 2 || counters.RejectedSubscribers != 1 {
		t.Fatalf("counters = %+v", counters)
	}
}

func TestSubscriberAdmissionDoesNotLeakWithoutAttachment(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	tenant.MaxSubscribers = 1
	m, server := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}})

	// HLS and DASH authorize every playlist and segment request through the
	// same synchronous hook without attaching a subscriber. Admission alone
	// must never consume a slot.
	for i := 0; i < 5; i++ {
		if err := server.GetEventBus().EmitSync(core.EventSubscribe, &core.EventContext{StreamKey: "live/cam", Protocol: "hls"}); err != nil {
			t.Fatalf("authorization %d: %v", i, err)
		}
	}
	if got := usage(t, m, "a").Subscribers; got != 0 {
		t.Fatalf("subscribers = %d, want 0", got)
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

	got := m.status().Tenants[0].Usage
	if got.AnalyzeBytes != 6144 {
		t.Fatalf("analyze bytes = %d, want 6144", got.AnalyzeBytes)
	}
	if got.VoiceSeconds != 30 {
		t.Fatalf("voice seconds = %d, want 30", got.VoiceSeconds)
	}
}

func TestFirstMatchingTenantWins(t *testing.T) {
	specific := quotaTenant("specific", "live/cam*")
	specific.MaxPublishers = 1
	fallback := quotaTenant("fallback", "*")
	fallback.MaxPublishers = 2
	_, server := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{specific, fallback}})

	mustPublish(t, server, "live/camera1", "p1")
	if _, _, err := publish(t, server, "live/camera2", "p2"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("specific tenant limit not applied: %v", err)
	}
	mustPublish(t, server, "live/other1", "p3")
	mustPublish(t, server, "live/other2", "p4")
	if _, _, err := publish(t, server, "live/other3", "p5"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("fallback tenant limit not applied: %v", err)
	}
}

func TestReloadUpdatesLimitsAndPreservesState(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	tenant.MaxPublishers = 1
	m, server := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}})

	first, firstPub := mustPublish(t, server, "live/one", "p1")
	if _, _, err := publish(t, server, "live/two", "p2"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatal("limit was not enforced before reload")
	}

	next := *server.Config()
	next.Quota = config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}}
	next.Quota.Tenants[0].MaxPublishers = 2
	server.UpdateConfig(&next)
	if err := m.OnReload(server); err != nil {
		t.Fatal(err)
	}
	mustPublish(t, server, "live/two", "p2")

	// Removing the tenant keeps its live attachment; the detach becomes a
	// no-op and the tenant disappears from status.
	next.Quota.Tenants = nil
	server.UpdateConfig(&next)
	if err := m.OnReload(server); err != nil {
		t.Fatal(err)
	}
	first.RemovePublisherIf(firstPub)
	if st := m.status(); len(st.Tenants) != 0 {
		t.Fatalf("removed tenant still reported: %+v", st.Tenants)
	}
}

func TestReloadKeepsSubscriberReleaseOnAdmittingTenant(t *testing.T) {
	first := quotaTenant("first", "live/*")
	m, server := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{first}})

	stream, _ := mustPublish(t, server, "live/cam", "p1")
	release, err := subscribe(t, server, stream, "rtmp")
	if err != nil {
		t.Fatal(err)
	}
	// After the reload a different tenant matches the stream; the release
	// must still decrement the tenant that admitted the subscriber.
	second := quotaTenant("second", "live/cam")
	next := *server.Config()
	next.Quota = config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{second, first}}
	server.UpdateConfig(&next)
	if err := m.OnReload(server); err != nil {
		t.Fatal(err)
	}
	release()
	if got := usage(t, m, "first").Subscribers; got != 0 {
		t.Fatalf("first tenant subscribers = %d, want 0", got)
	}
	if got := usage(t, m, "second").Subscribers; got != 0 {
		t.Fatalf("second tenant subscribers = %d, want 0", got)
	}
}

func TestReloadKeepsRestartOnlySettings(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	m, server := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Scope: config.QuotaScopeLocal, Tenants: []config.QuotaTenantConfig{tenant}})

	next := *server.Config()
	next.Quota = config.QuotaConfig{Enabled: true, Window: 2 * time.Hour, Scope: config.QuotaScopeCluster, Tenants: []config.QuotaTenantConfig{tenant}}
	server.UpdateConfig(&next)
	if err := m.OnReload(server); err != nil {
		t.Fatal(err)
	}
	st := m.status()
	if st.Window != "1m0s" || st.Scope != config.QuotaScopeLocal {
		t.Fatalf("restart-only settings changed on reload: window=%s scope=%s", st.Window, st.Scope)
	}
}

type fakePeerSource struct {
	mu      sync.Mutex
	usage   map[string]core.QuotaUsage
	status  []core.ClusterPeerStatus
	enabled bool
}

func (f *fakePeerSource) ClusterPeersEnabled() bool { return f.enabled }

func (f *fakePeerSource) PeerTenantUsage(tenant string) core.QuotaUsage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.usage[tenant]
}

func (f *fakePeerSource) PeerSyncStatus() []core.ClusterPeerStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]core.ClusterPeerStatus(nil), f.status...)
}

func withPeers(m *Module, peers core.ClusterQuotaSource) {
	m.peersOnce.Do(func() {})
	m.peers = peers
}

func TestClusterScopeCountsPeerUsage(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	tenant.MaxPublishers = 3
	tenant.MaxSubscribers = 2
	tenant.MaxAnalyzeSessions = 1
	tenant.MaxVoiceCalls = 1
	tenant.MaxCaptureBytes = 1000
	m, server := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Scope: config.QuotaScopeCluster, Tenants: []config.QuotaTenantConfig{tenant}})
	success := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	peers := &fakePeerSource{
		enabled: true,
		usage: map[string]core.QuotaUsage{"a": {
			Publishers: 2, Subscribers: 2, AnalyzeSessions: 1, VoiceCalls: 1, CaptureBytes: 1000,
		}},
		status: []core.ClusterPeerStatus{{Peer: "10.0.0.2:8090", Node: "edge-2", Fresh: true, LastSuccess: &success}},
	}
	withPeers(m, peers)

	stream, _ := mustPublish(t, server, "live/one", "p1")
	if _, _, err := publish(t, server, "live/two", "p2"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("publish with peer usage = %v, want ErrQuotaExceeded", err)
	}
	if _, err := subscribe(t, server, stream, "rtmp"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("subscribe with peer usage = %v, want ErrQuotaExceeded", err)
	}
	if err := m.AcquireAnalyzeSession("live/one", "sess"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("analyze with peer usage = %v, want ErrQuotaExceeded", err)
	}
	if err := m.AcquireVoiceCall("live/one", "call"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("voice with peer usage = %v, want ErrQuotaExceeded", err)
	}
	if err := m.AllowCapture("live/one"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("capture with peer usage = %v, want ErrQuotaExceeded", err)
	}

	st := m.status()
	if st.Scope != config.QuotaScopeCluster || len(st.Peers) != 1 || st.Peers[0].Node != "edge-2" {
		t.Fatalf("status scope/peers = %s %+v", st.Scope, st.Peers)
	}
	cluster := st.Tenants[0].ClusterUsage
	if cluster == nil || cluster.Publishers != 3 || cluster.Subscribers != 2 || cluster.CaptureBytes != 1000 {
		t.Fatalf("cluster usage = %+v", cluster)
	}
	if st.Tenants[0].Usage.Publishers != 1 {
		t.Fatalf("local usage = %+v", st.Tenants[0].Usage)
	}
	local := m.LocalQuotaUsage()
	if len(local) != 1 || local[0].Name != "a" || local[0].Usage.Publishers != 1 {
		t.Fatalf("local usage report = %+v", local)
	}

	// Peers that go stale stop counting.
	peers.mu.Lock()
	peers.usage = nil
	peers.mu.Unlock()
	mustPublish(t, server, "live/two", "p2")
}

func TestLocalScopeReportsButIgnoresPeerUsage(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	tenant.MaxPublishers = 1
	m, server := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Scope: config.QuotaScopeLocal, Tenants: []config.QuotaTenantConfig{tenant}})
	withPeers(m, &fakePeerSource{enabled: true, usage: map[string]core.QuotaUsage{"a": {Publishers: 5}}})

	mustPublish(t, server, "live/one", "p1")
	cluster := m.status().Tenants[0].ClusterUsage
	if cluster == nil || cluster.Publishers != 6 {
		t.Fatalf("cluster usage = %+v, want 6 publishers", cluster)
	}
}

func TestPeerSourceResolvedFromClusterModule(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	m, server := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}})
	if m.peerSource() != nil {
		t.Fatal("peer source resolved without a cluster module")
	}
	// A cluster module registered after quota is still found on first use.
	m2 := NewModule()
	if err := m2.Init(server); err != nil {
		t.Fatal(err)
	}
	server.RegisterModule(&clusterStub{fakePeerSource{enabled: true}})
	if m2.peerSource() == nil {
		t.Fatal("peer source not resolved from the cluster module")
	}
	disabled := NewModule()
	if err := disabled.Init(core.NewServer(server.Config())); err != nil {
		t.Fatal(err)
	}
	disabled.server.RegisterModule(&clusterStub{fakePeerSource{enabled: false}})
	if disabled.peerSource() != nil {
		t.Fatal("peer source resolved while cluster.peers is disabled")
	}
}

type clusterStub struct{ fakePeerSource }

func (*clusterStub) Name() string                   { return "cluster" }
func (*clusterStub) Init(*core.Server) error        { return nil }
func (*clusterStub) Hooks() []core.HookRegistration { return nil }
func (*clusterStub) Close() error                   { return nil }

func TestStatusEndpoint(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	tenant.MaxPublishers = 2
	m, server := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}})
	mustPublish(t, server, "live/cam", "p1")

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
	if !body.Enabled || body.Window != "1m0s" || body.Scope != "local" {
		t.Fatalf("status = %+v", body)
	}
	if len(body.Tenants) != 1 || body.Tenants[0].Usage.Publishers != 1 || body.Tenants[0].ClusterUsage != nil {
		t.Fatalf("tenants = %+v", body.Tenants)
	}
	if body.Totals.AdmittedPublishers != 1 || body.Peers != nil {
		t.Fatalf("totals/peers = %+v %+v", body.Totals, body.Peers)
	}
}

func TestClusterRelaySubscribeIsExemptFromSubscriberLimit(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	tenant.MaxSubscribers = 1
	m, server := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}})

	stream, _ := mustPublish(t, server, "live/cam", "p1")
	release, err := subscribe(t, server, stream, "rtmp")
	if err != nil {
		t.Fatalf("first subscriber: %v", err)
	}
	defer release()

	// A verified relay play leg (origin pull) must pass even at the limit.
	ctx := &core.EventContext{StreamKey: "live/cam", Protocol: "rtmp", Extra: map[string]any{core.ExtraClusterRelay: true}}
	if err := server.GetEventBus().EmitSync(core.EventSubscribe, ctx); err != nil {
		t.Fatalf("relay subscribe rejected at limit: %v", err)
	}
	if got := m.status().Tenants[0].Counters.RejectedSubscribers; got != 0 {
		t.Fatalf("rejected subscribers = %d, want 0", got)
	}
}

func TestReloadRematchesLiveAttachmentsOnTenantRename(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	tenant.MaxPublishers, tenant.MaxSubscribers = 1, 1
	tenant.MaxAnalyzeSessions, tenant.MaxVoiceCalls = 1, 1
	m, server := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}})

	stream, pub := mustPublish(t, server, "live/one", "p1")
	releaseSub, err := subscribe(t, server, stream, "rtmp")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.AcquireAnalyzeSession("live/one", "sess-1"); err != nil {
		t.Fatal(err)
	}
	if err := m.AcquireVoiceCall("live/one", "call-1"); err != nil {
		t.Fatal(err)
	}

	renamed := tenant
	renamed.Name = "a2"
	next := *server.Config()
	next.Quota = config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{renamed}}
	server.UpdateConfig(&next)
	if err := m.OnReload(server); err != nil {
		t.Fatal(err)
	}

	got := usage(t, m, "a2")
	if got.Publishers != 1 || got.Subscribers != 1 || got.AnalyzeSessions != 1 || got.VoiceCalls != 1 {
		t.Fatalf("re-matched usage = %+v, want one of each", got)
	}
	if _, _, err := publish(t, server, "live/two", "p2"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("second publish error = %v, want ErrQuotaExceeded", err)
	}
	if _, err := subscribe(t, server, stream, "hls"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("second subscriber error = %v, want ErrQuotaExceeded", err)
	}
	if err := m.AcquireAnalyzeSession("live/one", "sess-2"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("second analysis session error = %v, want ErrQuotaExceeded", err)
	}
	if err := m.AcquireVoiceCall("live/one", "call-2"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("second voice call error = %v, want ErrQuotaExceeded", err)
	}

	// Releases land on the re-matched tenant.
	releaseSub()
	stream.RemovePublisherIf(pub)
	m.ReleaseAnalyzeSession("sess-1")
	m.ReleaseVoiceCall("call-1")
	if got := usage(t, m, "a2"); got.Publishers != 0 || got.Subscribers != 0 || got.AnalyzeSessions != 0 || got.VoiceCalls != 0 {
		t.Fatalf("usage after release = %+v, want zero", got)
	}
}

func TestReloadRemovedTenantReAddedCountsLiveAttachments(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	tenant.MaxPublishers, tenant.MaxSubscribers = 1, 1
	m, server := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}})

	stream, pub := mustPublish(t, server, "live/one", "p1")
	releaseSub, err := subscribe(t, server, stream, "rtmp")
	if err != nil {
		t.Fatal(err)
	}

	// Remove the tenant: live attachments stay tracked but unmanaged.
	next := *server.Config()
	next.Quota = config.QuotaConfig{Enabled: true, Window: time.Minute}
	server.UpdateConfig(&next)
	if err := m.OnReload(server); err != nil {
		t.Fatal(err)
	}
	if st := m.status(); len(st.Tenants) != 0 {
		t.Fatalf("removed tenant still reported: %+v", st.Tenants)
	}

	// Re-add it: the still-live publisher and subscriber count again.
	next.Quota.Tenants = []config.QuotaTenantConfig{tenant}
	server.UpdateConfig(&next)
	if err := m.OnReload(server); err != nil {
		t.Fatal(err)
	}
	if got := usage(t, m, "a"); got.Publishers != 1 || got.Subscribers != 1 {
		t.Fatalf("usage after re-add = %+v, want one publisher and one subscriber", got)
	}
	if _, _, err := publish(t, server, "live/two", "p2"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("second publish error = %v, want ErrQuotaExceeded", err)
	}
	if _, err := subscribe(t, server, stream, "hls"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("second subscriber error = %v, want ErrQuotaExceeded", err)
	}

	// Releasing the old attachment decrements the re-added tenant once.
	releaseSub()
	stream.RemovePublisherIf(pub)
	if got := usage(t, m, "a"); got.Publishers != 0 || got.Subscribers != 0 {
		t.Fatalf("usage after release = %+v, want zero", got)
	}
}

func TestUnlimitedTenantPublishTakesNoReservation(t *testing.T) {
	tenant := quotaTenant("a", "live/*")
	tenant.MaxPublishers = 0 // unlimited
	m, server := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}})

	for _, key := range []string{"live/one", "live/two", "live/three"} {
		if err := server.GetEventBus().EmitSync(core.EventPublish, &core.EventContext{StreamKey: key, PublisherID: "p"}); err != nil {
			t.Fatalf("admission for %s: %v", key, err)
		}
	}
	if got := len(m.reservations); got != 0 {
		t.Fatalf("reservations = %d, want 0 for an unlimited tenant", got)
	}
	if got := m.reservationOrder.Len(); got != 0 {
		t.Fatalf("reservation queue = %d entries, want 0", got)
	}
	if got := usage(t, m, "a"); got.Publishers != 0 {
		t.Fatalf("usage before attach = %+v, want zero", got)
	}
	if got := m.states["a"].reserved; got != 0 {
		t.Fatalf("reserved = %d, want 0", got)
	}
}

func TestReloadRematchesPendingReservations(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	tenant := quotaTenant("a", "live/*")
	tenant.MaxPublishers = 1
	m, server := testModule(t, config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{tenant}})
	m.now = func() time.Time { return now }

	if err := server.GetEventBus().EmitSync(core.EventPublish, &core.EventContext{StreamKey: "live/one", PublisherID: "p1"}); err != nil {
		t.Fatal(err)
	}

	// Renaming the tenant keeps the pending reservation counted against it.
	renamed := tenant
	renamed.Name = "a2"
	next := *server.Config()
	next.Quota = config.QuotaConfig{Enabled: true, Window: time.Minute, Tenants: []config.QuotaTenantConfig{renamed}}
	server.UpdateConfig(&next)
	if err := m.OnReload(server); err != nil {
		t.Fatal(err)
	}
	if got := m.states["a2"].reserved; got != 1 {
		t.Fatalf("reserved after rename = %d, want 1", got)
	}
	if err := server.GetEventBus().EmitSync(core.EventPublish, &core.EventContext{StreamKey: "live/two", PublisherID: "p2"}); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("second admission error = %v, want ErrQuotaExceeded", err)
	}

	// Removing the tenant drops its reservations.
	next.Quota.Tenants = nil
	server.UpdateConfig(&next)
	if err := m.OnReload(server); err != nil {
		t.Fatal(err)
	}
	if got := len(m.reservations); got != 0 {
		t.Fatalf("reservations after tenant removal = %d, want 0", got)
	}
	if got := m.reservationOrder.Len(); got != 0 {
		t.Fatalf("reservation queue after tenant removal = %d, want 0", got)
	}

	// Re-adding the tenant does not resurrect the dropped reservation.
	next.Quota.Tenants = []config.QuotaTenantConfig{renamed}
	server.UpdateConfig(&next)
	if err := m.OnReload(server); err != nil {
		t.Fatal(err)
	}
	if err := server.GetEventBus().EmitSync(core.EventPublish, &core.EventContext{StreamKey: "live/two", PublisherID: "p2"}); err != nil {
		t.Fatalf("admission after re-add: %v", err)
	}
	if got := m.states["a2"].reserved; got != 1 {
		t.Fatalf("reserved after re-add = %d, want 1", got)
	}
}

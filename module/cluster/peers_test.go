package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

const peerTestToken = "relay-secret-token"

type staticUsageModule struct {
	mu    sync.Mutex
	usage []core.QuotaTenantUsage
}

func (*staticUsageModule) Name() string                   { return "quota" }
func (*staticUsageModule) Init(*core.Server) error        { return nil }
func (*staticUsageModule) Hooks() []core.HookRegistration { return nil }
func (*staticUsageModule) Close() error                   { return nil }

func (m *staticUsageModule) LocalQuotaUsage() []core.QuotaTenantUsage {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]core.QuotaTenantUsage(nil), m.usage...)
}

func (m *staticUsageModule) set(usage []core.QuotaTenantUsage) {
	m.mu.Lock()
	m.usage = usage
	m.mu.Unlock()
}

type emailRedactor struct{}

func (emailRedactor) Name() string                   { return "privacy" }
func (emailRedactor) Init(*core.Server) error        { return nil }
func (emailRedactor) Hooks() []core.HookRegistration { return nil }
func (emailRedactor) Close() error                   { return nil }
func (emailRedactor) Redact(text string) (string, int) {
	if !strings.Contains(text, "@") {
		return text, 0
	}
	return strings.ReplaceAll(text, "alice@example.com", "[email]"), 1
}

// peerNode is one in-process cluster node whose peer endpoints are served by
// an httptest server.
type peerNode struct {
	server *core.Server
	module *Module
	quota  *staticUsageModule
	http   *httptest.Server
}

func peerTestConfig(nodeID string, members []string) *config.Config {
	cfg := config.Defaults()
	cfg.Server.Name = nodeID
	cfg.Cluster.Forward.Enabled = true
	cfg.Cluster.RelayToken = peerTestToken
	cfg.Cluster.Peers.Enabled = true
	cfg.Cluster.Peers.NodeID = nodeID
	cfg.Cluster.Peers.Members = members
	cfg.Cluster.Peers.SyncInterval = time.Hour // tests drive syncs explicitly
	cfg.Cluster.Peers.Timeout = time.Second
	cfg.Cluster.Peers.StaleAfter = 2 * time.Hour
	return cfg
}

func newPeerNode(t *testing.T, nodeID string, members []string) *peerNode {
	t.Helper()
	server := core.NewServer(peerTestConfig(nodeID, members))
	quota := &staticUsageModule{}
	server.RegisterModule(quota)
	m := NewModule()
	server.RegisterModule(m)
	if err := m.Init(server); err != nil {
		t.Fatalf("Init %s: %v", nodeID, err)
	}
	for _, hook := range m.Hooks() {
		server.GetEventBus().Register(hook)
	}
	mux := http.NewServeMux()
	for pattern, handler := range server.APIHandlers() {
		mux.Handle(pattern, handler)
	}
	node := &peerNode{server: server, module: m, quota: quota, http: httptest.NewServer(mux)}
	t.Cleanup(func() {
		node.http.Close()
		_ = m.Close()
	})
	return node
}

// pointAt replaces a node's members with the given peers' test servers.
func (n *peerNode) pointAt(peers ...*peerNode) {
	members := make([]string, 0, len(peers))
	for _, peer := range peers {
		members = append(members, peer.http.URL)
	}
	n.module.peers.setMembers(members)
}

func TestPeerEndpointsRequireRelayToken(t *testing.T) {
	node := newPeerNode(t, "origin", []string{"127.0.0.1:1"})
	for _, path := range []string{peerStatePath, peerEventsPath} {
		for _, auth := range []string{"", "Bearer wrong-token", "Bearer " + peerTestToken + "x", "Basic " + peerTestToken} {
			req, _ := http.NewRequest(http.MethodGet, node.http.URL+path, nil)
			if auth != "" {
				req.Header.Set("Authorization", auth)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("%s with %q = %d, want 401", path, auth, resp.StatusCode)
			}
		}
		req, _ := http.NewRequest(http.MethodGet, node.http.URL+path, nil)
		req.Header.Set("Authorization", "Bearer "+peerTestToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s with relay token = %d cache=%q", path, resp.StatusCode, resp.Header.Get("Cache-Control"))
		}
	}
}

func TestPeerUsageSyncAggregatesFreshPeers(t *testing.T) {
	edgeA := newPeerNode(t, "edge-a", []string{"127.0.0.1:1"})
	edgeB := newPeerNode(t, "edge-b", []string{"127.0.0.1:1"})
	origin := newPeerNode(t, "origin", []string{"127.0.0.1:1"})
	origin.pointAt(edgeA, edgeB)

	edgeA.quota.set([]core.QuotaTenantUsage{{Name: "tenant-a", Usage: core.QuotaUsage{Publishers: 2, Subscribers: 5, CaptureBytes: 100}}})
	edgeB.quota.set([]core.QuotaTenantUsage{
		{Name: "tenant-a", Usage: core.QuotaUsage{Publishers: 1, Subscribers: -3, AnalyzeSessions: 1}},
		{Name: "tenant-b", Usage: core.QuotaUsage{VoiceCalls: 4}},
	})
	origin.module.peers.syncAll(context.Background())

	usage := origin.module.PeerTenantUsage("tenant-a")
	// Negative values from a misbehaving peer are clamped to zero.
	if usage.Publishers != 3 || usage.Subscribers != 5 || usage.AnalyzeSessions != 1 || usage.CaptureBytes != 100 {
		t.Fatalf("tenant-a peer usage = %+v", usage)
	}
	if got := origin.module.PeerTenantUsage("tenant-b").VoiceCalls; got != 4 {
		t.Fatalf("tenant-b voice calls = %d, want 4", got)
	}
	status := origin.module.PeerSyncStatus()
	if len(status) != 2 {
		t.Fatalf("peer status = %+v", status)
	}
	nodes := map[string]bool{}
	for _, peer := range status {
		if !peer.Fresh || peer.LastSuccess == nil || peer.Error != "" {
			t.Fatalf("peer not fresh: %+v", peer)
		}
		nodes[peer.Node] = true
	}
	if !nodes["edge-a"] || !nodes["edge-b"] {
		t.Fatalf("peer nodes = %v", nodes)
	}

	// A peer whose last success is older than stale_after stops counting.
	origin.module.peers.now = func() time.Time { return time.Now().Add(3 * time.Hour) }
	if got := origin.module.PeerTenantUsage("tenant-a"); got != (core.QuotaUsage{}) {
		t.Fatalf("stale usage still counted: %+v", got)
	}
	for _, peer := range origin.module.PeerSyncStatus() {
		if peer.Fresh {
			t.Fatalf("stale peer reported fresh: %+v", peer)
		}
	}
}

func TestPeerSyncRecordsFailuresAndMemberRemoval(t *testing.T) {
	edge := newPeerNode(t, "edge", []string{"127.0.0.1:1"})
	origin := newPeerNode(t, "origin", []string{"127.0.0.1:1"})
	origin.pointAt(edge)
	edge.quota.set([]core.QuotaTenantUsage{{Name: "t", Usage: core.QuotaUsage{Publishers: 1}}})
	origin.module.peers.syncAll(context.Background())
	if got := origin.module.PeerTenantUsage("t").Publishers; got != 1 {
		t.Fatalf("publishers = %d, want 1", got)
	}

	// A peer that rejects the token keeps its last report until it goes stale
	// and records a bounded error.
	next := *edge.server.Config()
	next.Cluster.RelayToken = "rotated"
	edge.server.UpdateConfig(&next)
	origin.module.peers.syncAll(context.Background())
	status := origin.module.PeerSyncStatus()
	if len(status) != 1 || !strings.Contains(status[0].Error, "401") || strings.Contains(status[0].Error, peerTestToken) {
		t.Fatalf("status after rejection = %+v", status)
	}

	// Removing the member drops its usage immediately.
	origin.module.peers.setMembers(nil)
	if got := origin.module.PeerTenantUsage("t").Publishers; got != 0 {
		t.Fatalf("removed member still counted: %d", got)
	}
	if got := origin.module.PeerSyncStatus(); len(got) != 0 {
		t.Fatalf("removed member still reported: %+v", got)
	}
}

func TestPeerStateServesOnlyLocalUsage(t *testing.T) {
	node := newPeerNode(t, "edge", []string{"127.0.0.1:1"})
	node.quota.set([]core.QuotaTenantUsage{{Name: "t", Usage: core.QuotaUsage{Publishers: 2}}})
	req, _ := http.NewRequest(http.MethodGet, node.http.URL+peerStatePath, nil)
	req.Header.Set("Authorization", "Bearer "+peerTestToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var state PeerState
	if err := json.NewDecoder(resp.Body).Decode(&state); err != nil {
		t.Fatal(err)
	}
	if state.Node != "edge" || len(state.Tenants) != 1 || state.Tenants[0].Usage.Publishers != 2 {
		t.Fatalf("peer state = %+v", state)
	}
}

func waitForAIEvents(t *testing.T, node *peerNode, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(node.module.peers.events.recent(core.ClusterAIEventQuery{})) >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("node recorded %d AI events, want %d", len(node.module.peers.events.recent(core.ClusterAIEventQuery{})), want)
}

func TestAIEventsAreRedactedBoundedAndAggregated(t *testing.T) {
	edge := newPeerNode(t, "edge", []string{"127.0.0.1:1"})
	edge.server.RegisterModule(emailRedactor{})
	origin := newPeerNode(t, "origin", []string{"127.0.0.1:1"})
	origin.pointAt(edge)

	bus := edge.server.GetEventBus()
	events := []core.AnalysisEvent{{Type: "speech", Text: "mail alice@example.com", Labels: []string{"alice@example.com"}}}
	if err := bus.EmitAsync(core.EventAnalysisResult, &core.EventContext{StreamKey: "live/cam", Extra: map[string]any{"events": events, "note": "alice@example.com"}}); err != nil {
		t.Fatal(err)
	}
	waitForAIEvents(t, edge, 1)
	// The shared payload is never mutated by redaction.
	if events[0].Text != "mail alice@example.com" {
		t.Fatalf("redaction mutated the caller's payload: %q", events[0].Text)
	}
	oversized := map[string]any{"blob": strings.Repeat("x", edge.server.Config().Cluster.Peers.MaxEventBytes)}
	if err := bus.EmitAsync(core.EventModeration, &core.EventContext{StreamKey: "live/other", Extra: oversized}); err != nil {
		t.Fatal(err)
	}
	waitForAIEvents(t, edge, 2)
	if err := origin.server.GetEventBus().EmitAsync(core.EventAlarm, &core.EventContext{StreamKey: "live/cam", Extra: map[string]any{"device_id": "34020000001320000001"}}); err != nil {
		t.Fatal(err)
	}
	waitForAIEvents(t, origin, 1)

	list, err := origin.module.ClusterAIEvents(context.Background(), core.ClusterAIEventQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Events) != 3 || list.Truncated {
		t.Fatalf("events = %+v", list.Events)
	}
	if len(list.Nodes) != 2 || !list.Nodes[0].Local || list.Nodes[0].Node != "origin" || !list.Nodes[1].OK || list.Nodes[1].Node != "edge" {
		t.Fatalf("nodes = %+v", list.Nodes)
	}
	byEvent := map[string]core.AIEvent{}
	for _, event := range list.Events {
		byEvent[event.Event] = event
	}
	analysis := byEvent["on_analysis"]
	if analysis.Node != "edge" || analysis.StreamKey != "live/cam" {
		t.Fatalf("analysis event = %+v", analysis)
	}
	if strings.Contains(string(analysis.Extra), "alice@example.com") || !strings.Contains(string(analysis.Extra), "[email]") {
		t.Fatalf("analysis payload not redacted: %s", analysis.Extra)
	}
	moderation := byEvent["on_moderation"]
	if !moderation.Truncated || len(moderation.Extra) != 0 {
		t.Fatalf("oversized payload kept: truncated=%v bytes=%d", moderation.Truncated, len(moderation.Extra))
	}
	if byEvent["on_alarm"].Node != "origin" {
		t.Fatalf("alarm event = %+v", byEvent["on_alarm"])
	}
	for i := 1; i < len(list.Events); i++ {
		if list.Events[i].Time.After(list.Events[i-1].Time) {
			t.Fatalf("events not newest first: %+v", list.Events)
		}
	}

	filtered, err := origin.module.ClusterAIEvents(context.Background(), core.ClusterAIEventQuery{Limit: 10, StreamKey: "live/cam", Event: "on_analysis"})
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered.Events) != 1 || filtered.Events[0].Event != "on_analysis" {
		t.Fatalf("filtered events = %+v", filtered.Events)
	}
	limited, err := origin.module.ClusterAIEvents(context.Background(), core.ClusterAIEventQuery{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(limited.Events) != 1 || !limited.Truncated {
		t.Fatalf("limited events = %+v truncated=%v", limited.Events, limited.Truncated)
	}
}

func TestAIEventAggregationReportsUnreachablePeers(t *testing.T) {
	origin := newPeerNode(t, "origin", []string{"127.0.0.1:1"})
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer dead.Close()
	origin.module.peers.setMembers([]string{dead.URL})

	list, err := origin.module.ClusterAIEvents(context.Background(), core.ClusterAIEventQuery{Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Nodes) != 2 || list.Nodes[1].OK || !strings.Contains(list.Nodes[1].Error, "500") {
		t.Fatalf("nodes = %+v", list.Nodes)
	}
}

func TestAIEventsEndpointValidatesQuery(t *testing.T) {
	node := newPeerNode(t, "origin", []string{"127.0.0.1:1"})
	for _, query := range []string{"limit=0", "limit=501", "limit=abc", "event=on_publish", "stream_key=" + strings.Repeat("k", 513)} {
		rec := httptest.NewRecorder()
		node.module.peers.handleAIEvents(rec, httptest.NewRequest(http.MethodGet, aiEventsPath+"?"+query, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d, want 400", query, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	node.module.peers.handleAIEvents(rec, httptest.NewRequest(http.MethodGet, aiEventsPath+"?limit=5&event=on_alarm", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("valid query = %d", rec.Code)
	}
	var list core.ClusterAIEventList
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Events == nil || len(list.Nodes) == 0 {
		t.Fatalf("list = %+v", list)
	}
}

func TestPeersDisabledModuleReportsNothing(t *testing.T) {
	cfg := config.Defaults()
	cfg.Cluster.Forward.Enabled = true
	server := core.NewServer(cfg)
	m := NewModule()
	if err := m.Init(server); err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if m.ClusterPeersEnabled() || m.ClusterAIEventsEnabled() {
		t.Fatal("peers reported enabled")
	}
	if got := m.PeerTenantUsage("t"); got != (core.QuotaUsage{}) {
		t.Fatalf("usage = %+v", got)
	}
	if _, err := m.ClusterAIEvents(context.Background(), core.ClusterAIEventQuery{}); !errors.Is(err, core.ErrClusterPeersDisabled) {
		t.Fatalf("ClusterAIEvents error = %v", err)
	}
	if _, ok := server.APIHandlers()["GET "+peerStatePath]; ok {
		t.Fatal("peer endpoint registered while peers are disabled")
	}
}

func TestAIEventRingIsBounded(t *testing.T) {
	ring := newAIEventRing(3, 1024)
	for i := 0; i < 5; i++ {
		ring.add("n", "on_alarm", "live/cam", time.Unix(int64(i), 0), map[string]any{"i": i})
	}
	events := ring.recent(core.ClusterAIEventQuery{})
	if len(events) != 3 || events[0].Seq != 5 || events[2].Seq != 3 {
		t.Fatalf("ring events = %+v", events)
	}
	if newAIEventRing(0, 1024) != nil {
		t.Fatal("zero capacity ring must be nil")
	}
	var disabled *aiEventRing
	disabled.add("n", "on_alarm", "", time.Now(), nil)
	if got := disabled.recent(core.ClusterAIEventQuery{}); got != nil {
		t.Fatalf("disabled ring returned %+v", got)
	}
}

func TestPeerURLFollowsAPITLSForBareMembers(t *testing.T) {
	node := newPeerNode(t, "origin", []string{"127.0.0.1:1"})
	bare := peerTarget{host: "10.0.0.2:8090"}
	if got := node.module.peers.peerURL(bare, peerStatePath, nil); got != "http://10.0.0.2:8090"+peerStatePath {
		t.Fatalf("bare member URL = %q", got)
	}
	explicit := peerTarget{scheme: "https", host: "10.0.0.2:8443"}
	if got := node.module.peers.peerURL(explicit, peerStatePath, nil); got != "https://10.0.0.2:8443"+peerStatePath {
		t.Fatalf("explicit member URL = %q", got)
	}
}

func TestPeerEventResponseStaysWithinByteBudget(t *testing.T) {
	edge := newPeerNode(t, "edge", []string{"127.0.0.1:1"})
	// Large per-event payloads that would exceed the peer response cap if
	// served verbatim: six 1 MiB payloads against a 4 MiB response cap. The
	// ring accepts each payload (2 MiB bound) so the response budget is what
	// truncates.
	edge.module.peers.events = newAIEventRing(16, 2<<20)
	blob := strings.Repeat("x", 1<<20)
	for i := 0; i < 6; i++ {
		edge.module.peers.events.add("edge", "on_moderation", "live/cam", time.Unix(int64(i+1), 0), map[string]any{"blob": blob})
	}

	req := httptest.NewRequest(http.MethodGet, peerEventsPath+"?limit=10", nil)
	req.Header.Set("Authorization", "Bearer "+peerTestToken)
	rec := httptest.NewRecorder()
	edge.module.peers.handlePeerEvents(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("peer events status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() > maxPeerResponseBytes {
		t.Fatalf("peer events body = %d bytes, want <= %d", rec.Body.Len(), maxPeerResponseBytes)
	}
	var body peerAIEvents
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode peer events: %v", err)
	}
	if len(body.Events) == 0 {
		t.Fatal("bounded peer response dropped every event")
	}
	if !body.Truncated {
		t.Fatal("bounded peer response did not report truncation")
	}
	stripped := 0
	for _, event := range body.Events {
		if len(event.Extra) == 0 {
			if !event.Truncated {
				t.Fatalf("event without payload not marked truncated: %+v", event)
			}
			stripped++
		}
	}
	if stripped == 0 {
		t.Fatalf("oversized payloads were not stripped: %d events", len(body.Events))
	}

	// The requester keeps the events it can decode instead of dropping the
	// whole peer report.
	origin := newPeerNode(t, "origin", []string{"127.0.0.1:1"})
	origin.pointAt(edge)
	list, err := origin.module.ClusterAIEvents(context.Background(), core.ClusterAIEventQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Nodes) != 2 || !list.Nodes[1].OK || list.Nodes[1].Error != "" {
		t.Fatalf("peer source = %+v", list.Nodes)
	}
	if len(list.Events) == 0 || !list.Truncated {
		t.Fatalf("aggregated events = %d truncated=%v", len(list.Events), list.Truncated)
	}
}

func TestPeerSyncDoesNotRestoreRemovedMember(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		_ = json.NewEncoder(w).Encode(PeerState{
			Node:    "late",
			Tenants: []core.QuotaTenantUsage{{Name: "t", Usage: core.QuotaUsage{Publishers: 1}}},
		})
	}))
	defer peer.Close()

	origin := newPeerNode(t, "origin", []string{"127.0.0.1:1"})
	origin.module.peers.setMembers([]string{peer.URL})
	done := make(chan struct{})
	go func() {
		defer close(done)
		origin.module.peers.syncAll(context.Background())
	}()
	<-started
	// The member is removed while its state request is still in flight.
	origin.module.peers.setMembers(nil)
	close(release)
	<-done

	origin.module.peers.mu.Lock()
	records := len(origin.module.peers.records)
	origin.module.peers.mu.Unlock()
	if records != 0 {
		t.Fatalf("in-flight sync restored %d removed member record(s)", records)
	}
	if got := origin.module.PeerTenantUsage("t"); got != (core.QuotaUsage{}) {
		t.Fatalf("removed member usage still counted: %+v", got)
	}
}

func TestPeerUsageIsClampedToSaneBounds(t *testing.T) {
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(PeerState{
			Node: "greedy",
			Tenants: []core.QuotaTenantUsage{{
				Name: "t",
				Usage: core.QuotaUsage{
					Publishers:      math.MaxInt,
					Subscribers:     math.MaxInt,
					AnalyzeSessions: math.MaxInt,
					VoiceCalls:      math.MaxInt,
					CaptureBytes:    math.MaxInt64,
					AnalyzeBytes:    math.MaxInt64,
					VoiceSeconds:    math.MaxInt64,
				},
			}},
		})
	}))
	defer peer.Close()

	origin := newPeerNode(t, "origin", []string{"127.0.0.1:1"})
	origin.module.peers.setMembers([]string{peer.URL})
	origin.module.peers.syncAll(context.Background())

	usage := origin.module.PeerTenantUsage("t")
	if usage.Publishers != maxPeerUsageCount || usage.Subscribers != maxPeerUsageCount ||
		usage.AnalyzeSessions != maxPeerUsageCount || usage.VoiceCalls != maxPeerUsageCount {
		t.Fatalf("count usage = %+v, want clamped to %d", usage, maxPeerUsageCount)
	}
	if usage.CaptureBytes != maxPeerUsageMetric || usage.AnalyzeBytes != maxPeerUsageMetric || usage.VoiceSeconds != maxPeerUsageMetric {
		t.Fatalf("metric usage = %+v, want clamped to %d", usage, int64(maxPeerUsageMetric))
	}
	// The clamped value cannot overflow a tenant's admission arithmetic.
	if usage.Publishers+1 <= 0 {
		t.Fatalf("clamped publishers overflow: %d", usage.Publishers)
	}
}

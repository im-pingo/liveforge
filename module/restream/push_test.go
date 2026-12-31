package restream

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/module/quota"
	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

type testPublisher struct {
	id   string
	info *avframe.MediaInfo
}

func (p *testPublisher) ID() string { return p.id }
func (p *testPublisher) MediaInfo() *avframe.MediaInfo {
	if p.info == nil {
		return &avframe.MediaInfo{}
	}
	return p.info
}
func (p *testPublisher) Close() error { return nil }

func newRestreamModule(t *testing.T, mutate func(*config.RestreamConfig)) (*Module, *core.Server) {
	t.Helper()
	cfg := config.Defaults()
	cfg.Restream.Enabled = true
	cfg.Restream.RetryInterval = 20 * time.Millisecond
	cfg.Restream.RetryMaxInterval = 40 * time.Millisecond
	if mutate != nil {
		mutate(&cfg.Restream)
	}
	server := core.NewServer(cfg)
	m := NewModule()
	if err := m.Init(server); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m, server
}

func publishAndNotify(t *testing.T, m *Module, server *core.Server, key, publisherID string) *core.Stream {
	t.Helper()
	stream, err := server.StreamHub().GetOrCreate(key)
	if err != nil {
		t.Fatalf("GetOrCreate(%s): %v", key, err)
	}
	if err := stream.SetPublisher(&testPublisher{id: publisherID}); err != nil {
		t.Fatalf("SetPublisher(%s): %v", key, err)
	}
	if err := m.onPublish(&core.EventContext{StreamKey: key, PublisherID: publisherID}); err != nil {
		t.Fatalf("onPublish(%s): %v", key, err)
	}
	return stream
}

func currentStatus(m *Module) Status {
	return m.manager.status(m.cfg.Load(), maxStatusPushes)
}

func waitForStatus(t *testing.T, m *Module, timeout time.Duration, desc string, cond func(Status) bool) Status {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last Status
	for {
		last = currentStatus(m)
		if cond(last) {
			return last
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; last status = %+v", desc, last)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitForGauge(t *testing.T, want float64, timeout time.Duration, desc string, read func() float64) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if got := read(); got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; gauge = %v, want %v", desc, read(), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func deadAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func TestModuleNameAndHooks(t *testing.T) {
	m := NewModule()
	if m.Name() != "restream" {
		t.Fatalf("Name = %q, want restream", m.Name())
	}
	hooks := m.Hooks()
	if len(hooks) != 2 {
		t.Fatalf("Hooks = %d, want 2", len(hooks))
	}
	if hooks[0].Event != core.EventPublish || hooks[0].Mode != core.HookAsync || hooks[0].Priority != 100 || hooks[0].Consumer != "restream" {
		t.Fatalf("publish hook = %+v", hooks[0])
	}
	if hooks[1].Event != core.EventPublishStop || hooks[1].Mode != core.HookAsync || hooks[1].Priority != 100 || hooks[1].Consumer != "restream" {
		t.Fatalf("publish stop hook = %+v", hooks[1])
	}
}

func TestPushLifecycleAndStop(t *testing.T) {
	mock := startMockRTMP(t)
	m, server := newRestreamModule(t, func(r *config.RestreamConfig) {
		r.Destinations = []config.RestreamDestinationConfig{{
			Name: "mock",
			URL:  "rtmp://" + mock.addr + "/live/{stream}",
		}}
	})
	publishAndNotify(t, m, server, "live/demo", "pub-1")

	st := waitForStatus(t, m, 3*time.Second, "connected push", func(s Status) bool {
		return len(s.Pushes) == 1 && s.Pushes[0].State == pushStateConnected
	})
	push := st.Pushes[0]
	if push.Destination != "mock" || push.StreamKey != "live/demo" || push.Protocol != "rtmp" {
		t.Fatalf("push = %+v", push)
	}
	if push.Endpoint != "rtmp://"+mock.addr+"/***" {
		t.Fatalf("push endpoint = %q, want redacted", push.Endpoint)
	}
	if push.ConnectedAt == nil || push.Reconnects != 0 || push.TargetIndex != 0 || push.LastError != "" {
		t.Fatalf("push state = %+v", push)
	}
	if len(st.Destinations) != 1 {
		t.Fatalf("destinations = %+v", st.Destinations)
	}
	dest := st.Destinations[0]
	if dest.ActivePushes != 1 || dest.ConnectedPushes != 1 || dest.ConsecutiveFailures != 0 || dest.Reconnects != 0 || dest.LastSuccessAt == nil {
		t.Fatalf("destination status = %+v", dest)
	}
	if got := mock.published(); len(got) != 1 || got[0] != "demo" {
		t.Fatalf("published = %v, want [demo]", got)
	}
	if got := mock.connectedApps(); len(got) != 1 || got[0] != "live" {
		t.Fatalf("connected apps = %v, want [live]", got)
	}
	if got := testutil.ToFloat64(m.metrics.active.WithLabelValues("mock")); got != 1 {
		t.Fatalf("active gauge = %v, want 1", got)
	}
	if got := testutil.ToFloat64(m.metrics.connects.WithLabelValues("mock", "ok")); got != 1 {
		t.Fatalf("connect ok counter = %v, want 1", got)
	}
	if got := testutil.ToFloat64(m.metrics.connects.WithLabelValues("mock", "error")); got != 0 {
		t.Fatalf("connect error counter = %v, want 0", got)
	}

	// A duplicate publish event for the same publisher must not reconnect.
	if err := m.onPublish(&core.EventContext{StreamKey: "live/demo", PublisherID: "pub-1"}); err != nil {
		t.Fatalf("duplicate onPublish: %v", err)
	}
	time.Sleep(60 * time.Millisecond)
	if got := mock.connections(); got != 1 {
		t.Fatalf("connections after duplicate publish = %d, want 1", got)
	}

	if err := m.onPublishStop(&core.EventContext{StreamKey: "live/demo", PublisherID: "pub-1"}); err != nil {
		t.Fatalf("onPublishStop: %v", err)
	}
	st = waitForStatus(t, m, 3*time.Second, "push stopped", func(s Status) bool {
		return len(s.Pushes) == 0
	})
	if st.Destinations[0].ActivePushes != 0 || st.Destinations[0].ConnectedPushes != 0 {
		t.Fatalf("destination after stop = %+v", st.Destinations[0])
	}
	waitForGauge(t, 0, 3*time.Second, "active gauge after stop", func() float64 {
		return testutil.ToFloat64(m.metrics.active.WithLabelValues("mock"))
	})
}

func TestPushFailoverToBackup(t *testing.T) {
	dead := deadAddr(t)
	mock := startMockRTMP(t)
	m, server := newRestreamModule(t, func(r *config.RestreamConfig) {
		r.Destinations = []config.RestreamDestinationConfig{{
			Name:          "failover",
			URL:           "rtmp://" + dead + "/live/{stream}",
			BackupURLs:    []string{"rtmp://" + mock.addr + "/live/{stream}"},
			FailoverAfter: 1,
		}}
	})
	publishAndNotify(t, m, server, "live/demo", "pub-1")

	st := waitForStatus(t, m, 5*time.Second, "failover connected", func(s Status) bool {
		return len(s.Pushes) == 1 && s.Pushes[0].State == pushStateConnected && s.Pushes[0].TargetIndex == 1
	})
	push := st.Pushes[0]
	if push.Endpoint != "rtmp://"+mock.addr+"/***" {
		t.Fatalf("failover endpoint = %q, want backup", push.Endpoint)
	}
	if push.Reconnects < 1 || st.Destinations[0].Reconnects < 1 {
		t.Fatalf("reconnects = %d/%d, want >= 1", push.Reconnects, st.Destinations[0].Reconnects)
	}
	if got := testutil.ToFloat64(m.metrics.reconnects.WithLabelValues("failover")); got < 1 {
		t.Fatalf("reconnect metric = %v, want >= 1", got)
	}
	if got := testutil.ToFloat64(m.metrics.connects.WithLabelValues("failover", "error")); got < 1 {
		t.Fatalf("error connect metric = %v, want >= 1", got)
	}
	if got := mock.published(); len(got) != 1 || got[0] != "demo" {
		t.Fatalf("published = %v, want [demo]", got)
	}
	_ = m.onPublishStop(&core.EventContext{StreamKey: "live/demo", PublisherID: "pub-1"})
	waitForStatus(t, m, 3*time.Second, "failover stopped", func(s Status) bool { return len(s.Pushes) == 0 })
}

func TestPushFailureKeepsSecretsOutOfStatus(t *testing.T) {
	dead := deadAddr(t)
	m, server := newRestreamModule(t, func(r *config.RestreamConfig) {
		r.RetryInterval = 30 * time.Millisecond
		r.RetryMaxInterval = 30 * time.Millisecond
		r.Destinations = []config.RestreamDestinationConfig{{
			Name:      "yt",
			Preset:    config.RestreamPresetYouTube,
			StreamKey: "SECRET-STREAM-KEY",
			URL:       "rtmp://" + dead + "/live2",
		}}
	})
	publishAndNotify(t, m, server, "live/demo", "pub-1")

	st := waitForStatus(t, m, 5*time.Second, "failing push", func(s Status) bool {
		return len(s.Pushes) == 1 && s.Pushes[0].State == pushStateReconnecting && s.Pushes[0].Reconnects >= 1
	})
	push := st.Pushes[0]
	if strings.Contains(push.Endpoint, "SECRET-STREAM-KEY") || push.Endpoint != "rtmp://"+dead+"/***" {
		t.Fatalf("push endpoint leaks secret: %q", push.Endpoint)
	}
	if strings.Contains(push.LastError, "SECRET-STREAM-KEY") {
		t.Fatalf("push last error leaks secret: %q", push.LastError)
	}
	if push.LastError == "" {
		t.Fatal("push last error is empty after failed dial")
	}
	dest := st.Destinations[0]
	if strings.Contains(dest.Endpoint, "SECRET-STREAM-KEY") || dest.Endpoint != "rtmp://"+dead+"/***" {
		t.Fatalf("destination endpoint leaks secret: %q", dest.Endpoint)
	}
	if dest.ConsecutiveFailures < 1 || dest.LastFailureAt == nil || dest.LastError == "" {
		t.Fatalf("destination failure health = %+v", dest)
	}
	if dest.ConnectedPushes != 0 || dest.ActivePushes != 1 {
		t.Fatalf("destination activity = %+v", dest)
	}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal status: %v", err)
	}
	if strings.Contains(string(raw), "SECRET-STREAM-KEY") {
		t.Fatalf("status JSON leaks stream key: %s", raw)
	}
	_ = m.onPublishStop(&core.EventContext{StreamKey: "live/demo", PublisherID: "pub-1"})
	waitForStatus(t, m, 3*time.Second, "failing push stopped", func(s Status) bool { return len(s.Pushes) == 0 })
}

func TestStatusEndpointRedactsSecrets(t *testing.T) {
	m, server := newRestreamModule(t, func(r *config.RestreamConfig) {
		r.Destinations = []config.RestreamDestinationConfig{
			{Name: "yt", Preset: config.RestreamPresetYouTube, StreamKey: "SECRET-YT-KEY"},
			{Name: "srt", URL: "srt://ingest.example.com:6000?streamid={stream}&passphrase=SECRET-PASS"},
		}
	})
	if _, ok := server.APIHandlers()["GET /api/v1/restream/status"]; !ok {
		t.Fatal("missing GET /api/v1/restream/status route")
	}
	w := httptest.NewRecorder()
	m.handleStatus(w, httptest.NewRequest(http.MethodGet, "/api/v1/restream/status", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status code = %d", w.Code)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	body := w.Body.String()
	for _, secret := range []string{"SECRET-YT-KEY", "SECRET-PASS"} {
		if strings.Contains(body, secret) {
			t.Fatalf("status body leaks %q: %s", secret, body)
		}
	}
	var st Status
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if !st.Enabled || st.StreamPattern != "*" || st.MaxDestinationsPerStream != 8 {
		t.Fatalf("status header fields = %+v", st)
	}
	if len(st.Destinations) != 2 || st.Pushes == nil || len(st.Pushes) != 0 {
		t.Fatalf("status collections = %+v", st)
	}
	yt, srt := st.Destinations[0], st.Destinations[1]
	if yt.Preset != "youtube" || yt.Protocol != "rtmps" || yt.Endpoint != "rtmps://a.rtmp.youtube.com/***" || !yt.Enabled || yt.FailoverAfter != 3 {
		t.Fatalf("youtube destination = %+v", yt)
	}
	if srt.Preset != "custom" || srt.Protocol != "srt" || srt.Endpoint != "srt://ingest.example.com:6000/***" {
		t.Fatalf("srt destination = %+v", srt)
	}
}

func TestDubDestinationSelection(t *testing.T) {
	mock := startMockRTMP(t)
	m, server := newRestreamModule(t, func(r *config.RestreamConfig) {
		r.Destinations = []config.RestreamDestinationConfig{
			{Name: "primary", URL: "rtmp://" + mock.addr + "/live/{stream}"},
			{Name: "dub-ja", URL: "rtmp://" + mock.addr + "/dub/{primary}-{lang}", Dub: "ja"},
		}
	})

	publishAndNotify(t, m, server, "live/demo@dub-ja", "pub-dub")
	st := waitForStatus(t, m, 3*time.Second, "dub push connected", func(s Status) bool {
		return len(s.Pushes) == 1 && s.Pushes[0].State == pushStateConnected
	})
	if st.Pushes[0].Destination != "dub-ja" {
		t.Fatalf("dub push destination = %q, want dub-ja", st.Pushes[0].Destination)
	}
	if got := mock.published(); len(got) != 1 || got[0] != "demo-ja" {
		t.Fatalf("published = %v, want [demo-ja]", got)
	}
	if got := mock.connectedApps(); len(got) != 1 || got[0] != "dub" {
		t.Fatalf("connected apps = %v, want [dub]", got)
	}
	_ = m.onPublishStop(&core.EventContext{StreamKey: "live/demo@dub-ja", PublisherID: "pub-dub"})
	waitForStatus(t, m, 3*time.Second, "dub push stopped", func(s Status) bool { return len(s.Pushes) == 0 })

	publishAndNotify(t, m, server, "live/demo", "pub-main")
	st = waitForStatus(t, m, 3*time.Second, "primary push connected", func(s Status) bool {
		return len(s.Pushes) == 1 && s.Pushes[0].State == pushStateConnected
	})
	if st.Pushes[0].Destination != "primary" {
		t.Fatalf("primary push destination = %q, want primary", st.Pushes[0].Destination)
	}
	if got := mock.published(); len(got) != 2 || got[1] != "demo" {
		t.Fatalf("published = %v, want [demo-ja demo]", got)
	}
	_ = m.onPublishStop(&core.EventContext{StreamKey: "live/demo", PublisherID: "pub-main"})
	waitForStatus(t, m, 3*time.Second, "primary push stopped", func(s Status) bool { return len(s.Pushes) == 0 })
}

func TestOnPublishSkipsDisabledAndMismatched(t *testing.T) {
	mock := startMockRTMP(t)
	dest := config.RestreamDestinationConfig{Name: "mock", URL: "rtmp://" + mock.addr + "/live/{stream}"}

	t.Run("disabled", func(t *testing.T) {
		m, server := newRestreamModule(t, func(r *config.RestreamConfig) {
			r.Enabled = false
			r.Destinations = []config.RestreamDestinationConfig{dest}
		})
		publishAndNotify(t, m, server, "live/demo", "pub-1")
		if st := currentStatus(m); len(st.Pushes) != 0 || st.Enabled {
			t.Fatalf("disabled status = %+v", st)
		}
	})

	t.Run("publisher mismatch", func(t *testing.T) {
		m, server := newRestreamModule(t, func(r *config.RestreamConfig) {
			r.Destinations = []config.RestreamDestinationConfig{dest}
		})
		stream, err := server.StreamHub().GetOrCreate("live/demo")
		if err != nil {
			t.Fatal(err)
		}
		if err := stream.SetPublisher(&testPublisher{id: "pub-a"}); err != nil {
			t.Fatal(err)
		}
		if err := m.onPublish(&core.EventContext{StreamKey: "live/demo", PublisherID: "pub-b"}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
		if st := currentStatus(m); len(st.Pushes) != 0 {
			t.Fatalf("mismatched publisher started push: %+v", st.Pushes)
		}
	})

	t.Run("unknown stream", func(t *testing.T) {
		m, _ := newRestreamModule(t, func(r *config.RestreamConfig) {
			r.Destinations = []config.RestreamDestinationConfig{dest}
		})
		if err := m.onPublish(&core.EventContext{StreamKey: "live/missing", PublisherID: "pub-1"}); err != nil {
			t.Fatal(err)
		}
		if st := currentStatus(m); len(st.Pushes) != 0 {
			t.Fatalf("unknown stream started push: %+v", st.Pushes)
		}
	})
}

func TestQuotaRejectsRestream(t *testing.T) {
	mock := startMockRTMP(t)
	cfg := config.Defaults()
	cfg.Restream.Enabled = true
	cfg.Restream.RetryInterval = 20 * time.Millisecond
	cfg.Restream.RetryMaxInterval = 40 * time.Millisecond
	cfg.Restream.Destinations = []config.RestreamDestinationConfig{
		{Name: "one", URL: "rtmp://" + mock.addr + "/one/{stream}"},
		{Name: "two", URL: "rtmp://" + mock.addr + "/two/{stream}"},
	}
	cfg.Quota.Enabled = true
	cfg.Quota.Tenants = []config.QuotaTenantConfig{{
		Name:                    "tenant-a",
		StreamPattern:           "live/*",
		MaxRestreamDestinations: 1,
	}}
	server := core.NewServer(cfg)
	qm := quota.NewModule()
	server.RegisterModule(qm)
	if err := qm.Init(server); err != nil {
		t.Fatalf("quota Init: %v", err)
	}
	t.Cleanup(func() { _ = qm.Close() })
	m := NewModule()
	if err := m.Init(server); err != nil {
		t.Fatalf("restream Init: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })

	publishAndNotify(t, m, server, "live/demo", "pub-1")
	time.Sleep(50 * time.Millisecond)
	st := currentStatus(m)
	if st.RejectedStreams != 1 || len(st.Pushes) != 0 {
		t.Fatalf("status after quota rejection = %+v", st)
	}
	if got := mock.connections(); got != 0 {
		t.Fatalf("mock connections = %d, want 0", got)
	}
	qs := qm.QuotaStatus()
	if len(qs.Tenants) != 1 || qs.Tenants[0].Limits.MaxRestreamDestinations != 1 || qs.Tenants[0].Counters.RejectedRestream != 1 {
		t.Fatalf("quota status = %+v", qs)
	}
	if qs.Totals.RejectedRestream != 1 {
		t.Fatalf("quota totals = %+v", qs.Totals)
	}

	// Streams outside the tenant pattern are not limited.
	publishAndNotify(t, m, server, "other/demo", "pub-2")
	waitForStatus(t, m, 3*time.Second, "unmanaged stream push", func(s Status) bool {
		return len(s.Pushes) == 2 && s.Pushes[0].State == pushStateConnected
	})
	if got := currentStatus(m).RejectedStreams; got != 1 {
		t.Fatalf("rejected streams = %d, want 1", got)
	}
}

func TestStatusTruncatesPushes(t *testing.T) {
	mock := startMockRTMP(t)
	m, server := newRestreamModule(t, func(r *config.RestreamConfig) {
		r.Destinations = []config.RestreamDestinationConfig{{
			Name: "mock",
			URL:  "rtmp://" + mock.addr + "/live/{stream}",
		}}
	})
	publishAndNotify(t, m, server, "live/a", "pub-a")
	publishAndNotify(t, m, server, "live/b", "pub-b")
	waitForStatus(t, m, 3*time.Second, "two connected pushes", func(s Status) bool {
		return len(s.Pushes) == 2 && s.Pushes[0].State == pushStateConnected && s.Pushes[1].State == pushStateConnected
	})
	if st := m.manager.status(m.cfg.Load(), 1); len(st.Pushes) != 1 || !st.Truncated {
		t.Fatalf("truncated status = %+v", st)
	}
	if st := m.manager.status(m.cfg.Load(), 2); len(st.Pushes) != 2 || st.Truncated {
		t.Fatalf("untruncated status = %+v", st)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	waitForStatus(t, m, 3*time.Second, "closed pushes stopped", func(s Status) bool { return len(s.Pushes) == 0 })
}

func TestCloseStopsPushes(t *testing.T) {
	mock := startMockRTMP(t)
	m, server := newRestreamModule(t, func(r *config.RestreamConfig) {
		r.Destinations = []config.RestreamDestinationConfig{{
			Name: "mock",
			URL:  "rtmp://" + mock.addr + "/live/{stream}",
		}}
	})
	publishAndNotify(t, m, server, "live/demo", "pub-1")
	waitForStatus(t, m, 3*time.Second, "connected push", func(s Status) bool {
		return len(s.Pushes) == 1 && s.Pushes[0].State == pushStateConnected
	})
	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	waitForStatus(t, m, 3*time.Second, "closed push stopped", func(s Status) bool { return len(s.Pushes) == 0 })
	// Starting after close is a no-op.
	if err := m.onPublish(&core.EventContext{StreamKey: "live/demo", PublisherID: "pub-1"}); err != nil {
		t.Fatal(err)
	}
	if st := currentStatus(m); len(st.Pushes) != 0 {
		t.Fatalf("push started after close: %+v", st.Pushes)
	}
}

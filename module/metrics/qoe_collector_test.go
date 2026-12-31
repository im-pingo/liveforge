package metrics

import (
	"testing"
	"time"

	"github.com/im-pingo/liveforge/core"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

type qoeTenantModule struct{}

func (qoeTenantModule) Name() string                   { return "quota" }
func (qoeTenantModule) Init(*core.Server) error        { return nil }
func (qoeTenantModule) Hooks() []core.HookRegistration { return nil }
func (qoeTenantModule) Close() error                   { return nil }
func (qoeTenantModule) TenantForStream(key string) string {
	if len(key) > 10 && key[:10] == "live/acme/" {
		return "acme"
	}
	return ""
}

func gatherQoE(t *testing.T, s *core.Server) map[string]map[string]float64 {
	t.Helper()
	registry := prometheus.NewRegistry()
	registry.MustRegister(NewQoECollector(s))
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]map[string]float64)
	for _, family := range families {
		series := out[family.GetName()]
		if series == nil {
			series = make(map[string]float64)
			out[family.GetName()] = series
		}
		for _, metric := range family.GetMetric() {
			series[labelKey(metric)] = metricValue(metric)
		}
	}
	return out
}

func labelKey(metric *dto.Metric) string {
	key := ""
	for _, label := range metric.GetLabel() {
		if key != "" {
			key += ","
		}
		key += label.GetName() + "=" + label.GetValue()
	}
	return key
}

func metricValue(metric *dto.Metric) float64 {
	switch {
	case metric.GetCounter() != nil:
		return metric.GetCounter().GetValue()
	case metric.GetGauge() != nil:
		return metric.GetGauge().GetValue()
	}
	return 0
}

func TestQoECollectorExportsTenantAndStreamMetrics(t *testing.T) {
	cfg := testConfig()
	s := core.NewServer(cfg)
	s.RegisterModule(qoeTenantModule{})
	now := time.Now()
	records := []struct {
		at     time.Time
		beacon core.QoEBeacon
	}{
		{now.Add(-20 * time.Second), core.QoEBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "hls", Event: "start"}},
		{now.Add(-18 * time.Second), core.QoEBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "hls", Event: "first_frame", StartupMs: 400}},
		{now.Add(-15 * time.Second), core.QoEBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "hls", Event: "rebuffer", RebufferMs: 500}},
		{now.Add(-10 * time.Second), core.QoEBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "hls", Event: "sample", LatencyMs: 120, WatchedMs: 3000}},
		{now.Add(-5 * time.Second), core.QoEBeacon{StreamKey: "live/a", SessionID: "s2", Protocol: "webrtc", Event: "start"}},
		{now.Add(-4 * time.Second), core.QoEBeacon{StreamKey: "live/acme/x", SessionID: "t1", Protocol: "hls", Event: "start"}},
		{now.Add(-3 * time.Second), core.QoEBeacon{StreamKey: "live/acme/x", SessionID: "t1", Protocol: "hls", Event: "first_frame", StartupMs: 900}},
	}
	for _, rec := range records {
		if err := s.QoE().Record(rec.beacon, rec.at); err != nil {
			t.Fatal(err)
		}
	}
	metrics := gatherQoE(t, s)

	expect := func(name, labels string, want float64) {
		t.Helper()
		got, ok := metrics[name][labels]
		if !ok {
			t.Errorf("%s{%s} missing", name, labels)
			return
		}
		if got != want {
			t.Errorf("%s{%s} = %v, want %v", name, labels, got, want)
		}
	}
	expect("liveforge_qoe_reports_total", "tenant=default", 5)
	expect("liveforge_qoe_reports_total", "tenant=acme", 2)
	expect("liveforge_qoe_sessions_total", "tenant=default", 2)
	expect("liveforge_qoe_first_frames_total", "tenant=default", 1)
	expect("liveforge_qoe_stalls_total", "tenant=default", 1)
	expect("liveforge_qoe_watch_ms_total", "tenant=default", 3000)
	expect("liveforge_qoe_startup_ms_total", "tenant=acme", 900)
	expect("liveforge_qoe_startup_samples_total", "tenant=acme", 1)
	expect("liveforge_qoe_window_active_sessions", "tenant=default", 2)
	expect("liveforge_qoe_window_active_sessions", "tenant=acme", 1)
	expect("liveforge_qoe_window_unique_viewers", "tenant=default", 2)
	expect("liveforge_qoe_window_first_frame_rate", "tenant=default", 0.5)
	expect("liveforge_qoe_window_startup_ms_avg", "tenant=default", 400)
	expect("liveforge_qoe_window_rebuffer_ratio", "tenant=default", 500.0/3500.0)
	expect("liveforge_qoe_window_latency_ms_avg", "tenant=default", 120)

	expect("liveforge_stream_qoe_active_sessions", "stream_key=live/a,tenant=default", 2)
	expect("liveforge_stream_qoe_unique_viewers", "stream_key=live/a,tenant=default", 2)
	expect("liveforge_stream_qoe_rebuffer_ratio", "stream_key=live/a,tenant=default", 0.1)
	expect("liveforge_stream_qoe_startup_ms_avg", "stream_key=live/a,tenant=default", 400)
	expect("liveforge_stream_qoe_errors", "stream_key=live/a,tenant=default", 0)
	expect("liveforge_stream_qoe_active_sessions", "stream_key=live/acme/x,tenant=acme", 1)
}

func TestQoECollectorHandlesEmptyStore(t *testing.T) {
	s := core.NewServer(testConfig())
	metrics := gatherQoE(t, s)
	for name, series := range metrics {
		if len(series) != 0 {
			t.Errorf("%s exported %d series from an empty store", name, len(series))
		}
	}
}

func TestQoECollectorHidesStreamLabelsWithoutStreamDetail(t *testing.T) {
	cfg := testConfig()
	cfg.Metrics.StreamDetail = false
	s := core.NewServer(cfg)
	if err := s.QoE().Record(core.QoEBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "hls", Event: "start"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	metrics := gatherQoE(t, s)
	if _, ok := metrics["liveforge_stream_qoe_active_sessions"]; ok {
		t.Fatal("per-stream QoE series must be hidden when stream_detail is disabled")
	}
	if _, ok := metrics["liveforge_qoe_reports_total"]["tenant=default"]; !ok {
		t.Fatal("tenant-level QoE series must still be exported")
	}
}

func TestQoECollectorRespectsStreamDetailAllowlistAndLimit(t *testing.T) {
	cfg := testConfig()
	cfg.Metrics.StreamDetailLimit = 1
	s := core.NewServer(cfg)
	for i, key := range []string{"live/b", "live/a", "live/c"} {
		if err := s.QoE().Record(core.QoEBeacon{StreamKey: key, SessionID: "s-" + key, Protocol: "hls", Event: "start"}, time.Now().Add(time.Duration(i)*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
	}
	metrics := gatherQoE(t, s)
	series := metrics["liveforge_stream_qoe_active_sessions"]
	if len(series) != 1 {
		t.Fatalf("stream series = %d, want 1 (limit)", len(series))
	}
	if _, ok := series["stream_key=live/a,tenant=default"]; !ok {
		t.Fatalf("expected deterministic first key live/a, got %+v", series)
	}

	cfg = testConfig()
	cfg.Metrics.StreamDetailAllowlist = []string{"live/c"}
	s = core.NewServer(cfg)
	for _, key := range []string{"live/a", "live/c"} {
		if err := s.QoE().Record(core.QoEBeacon{StreamKey: key, SessionID: "s-" + key, Protocol: "hls", Event: "start"}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	metrics = gatherQoE(t, s)
	series = metrics["liveforge_stream_qoe_active_sessions"]
	if len(series) != 1 {
		t.Fatalf("allowlisted series = %+v, want only live/c", series)
	}
	if _, ok := series["stream_key=live/c,tenant=default"]; !ok {
		t.Fatalf("allowlisted series = %+v, want live/c", series)
	}
}

package core

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/pkg/cmcd"
)

func TestQoEBeaconValidation(t *testing.T) {
	cases := []struct {
		name   string
		beacon QoEBeacon
		want   string
	}{
		{"missing stream key", QoEBeacon{SessionID: "s1", Event: "start"}, "stream_key is invalid"},
		{"path stream key", QoEBeacon{StreamKey: "../x", SessionID: "s1", Event: "start"}, "stream_key is invalid"},
		{"missing session id", QoEBeacon{StreamKey: "live/a", Event: "start"}, "session_id is required"},
		{"session id with space", QoEBeacon{StreamKey: "live/a", SessionID: "s 1", Event: "start"}, "session_id is required"},
		{"unknown event", QoEBeacon{StreamKey: "live/a", SessionID: "s1", Event: "bogus"}, "event must be one of"},
		{"bad protocol", QoEBeacon{StreamKey: "live/a", SessionID: "s1", Event: "start", Protocol: "HLS!"}, "protocol must be a short lowercase identifier"},
		{"bad resolution", QoEBeacon{StreamKey: "live/a", SessionID: "s1", Event: "sample", Resolution: "1280 720"}, "resolution is invalid"},
		{"negative metric", QoEBeacon{StreamKey: "live/a", SessionID: "s1", Event: "first_frame", StartupMs: -1}, "quality metrics must be non-negative"},
		{"huge metric", QoEBeacon{StreamKey: "live/a", SessionID: "s1", Event: "sample", WatchedMs: qoeMaxMetricValue + 1}, "quality metrics must be non-negative"},
		{"negative stall count", QoEBeacon{StreamKey: "live/a", SessionID: "s1", Event: "rebuffer", StallCount: -1}, "stall_count is out of range"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := NewQoEStore()
			err := store.Record(tc.beacon, time.Unix(1700000000, 0))
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.want)
			}
			if got := store.Summary(); got.TotalReports != 0 || len(got.Streams) != 0 {
				t.Fatalf("invalid beacon changed store: %+v", got)
			}
		})
	}
}

func TestQoEStoreAggregatesSessions(t *testing.T) {
	store := NewQoEStore()
	t0 := time.Unix(1700000000, 0)
	records := []struct {
		at     time.Duration
		beacon QoEBeacon
	}{
		{0, QoEBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "webrtc", Event: "start"}},
		{1 * time.Second, QoEBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "webrtc", Event: "first_frame", StartupMs: 500}},
		{2 * time.Second, QoEBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "webrtc", Event: "first_frame", StartupMs: 999}},
		{3 * time.Second, QoEBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "webrtc", Event: "rebuffer", RebufferMs: 2000}},
		{4 * time.Second, QoEBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "webrtc", Event: "sample", LatencyMs: 120, WatchedMs: 3000, Resolution: "1280x720"}},
		{14 * time.Second, QoEBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "webrtc", Event: "sample", LatencyMs: 80, WatchedMs: 4000}},
		{15 * time.Second, QoEBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "webrtc", Event: "error", Error: "decoder\nfailed"}},
		{16 * time.Second, QoEBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "webrtc", Event: "ended", WatchedMs: 5000}},
		{0, QoEBeacon{StreamKey: "live/a", SessionID: "s2", Protocol: "hls", Event: "start"}},
		{1 * time.Second, QoEBeacon{StreamKey: "live/a", SessionID: "s2", Protocol: "hls", Event: "first_frame", StartupMs: 800}},
		{2 * time.Second, QoEBeacon{StreamKey: "live/a", SessionID: "s2", Protocol: "hls", Event: "rebuffer", RebufferMs: 1000, StallCount: 2}},
		{3 * time.Second, QoEBeacon{StreamKey: "live/a", SessionID: "s2", Protocol: "hls", Event: "ended", WatchedMs: 2000}},
		{0, QoEBeacon{StreamKey: "live/b", SessionID: "s3", Event: "start"}},
	}
	for _, rec := range records {
		if err := store.Record(rec.beacon, t0.Add(rec.at)); err != nil {
			t.Fatalf("Record(%+v): %v", rec.beacon, err)
		}
	}
	summary := store.Summary()
	if summary.TotalReports != uint64(len(records)) {
		t.Fatalf("TotalReports = %d, want %d", summary.TotalReports, len(records))
	}
	if summary.From != nil || summary.To != nil {
		t.Fatalf("lifetime summary must not carry a time range: %v %v", summary.From, summary.To)
	}
	if len(summary.Streams) != 2 {
		t.Fatalf("streams = %d, want 2", len(summary.Streams))
	}
	a := summary.Streams[0]
	if a.StreamKey != "live/a" {
		t.Fatalf("streams not sorted: first = %q", a.StreamKey)
	}
	if a.Sessions != 2 || a.ActiveSessions != 0 {
		t.Errorf("sessions = %d active = %d, want 2/0", a.Sessions, a.ActiveSessions)
	}
	if a.UniqueViewers != 2 || a.Reports != 12 || a.StartupSamples != 2 || a.CMCDReports != 0 {
		t.Errorf("unique viewers = %d reports = %d startup samples = %d cmcd = %d", a.UniqueViewers, a.Reports, a.StartupSamples, a.CMCDReports)
	}
	if a.FirstFrames != 2 || a.FirstFrameRate != 1 {
		t.Errorf("first frames = %d rate = %v, want 2/1", a.FirstFrames, a.FirstFrameRate)
	}
	if a.StartupMsAvg != 650 {
		t.Errorf("StartupMsAvg = %v, want 650", a.StartupMsAvg)
	}
	if a.RebufferMsTotal != 3000 || a.StallCount != 3 {
		t.Errorf("rebuffer = %d stall = %d, want 3000/3", a.RebufferMsTotal, a.StallCount)
	}
	if a.Errors != 1 {
		t.Errorf("Errors = %d, want 1", a.Errors)
	}
	if a.LatencyMsAvg != 80 {
		// Latency tracks the latest sample per session, so s1 contributes 80.
		t.Errorf("LatencyMsAvg = %v, want 80", a.LatencyMsAvg)
	}
	if a.WatchMsTotal != 7000 {
		t.Errorf("WatchMsTotal = %d, want 7000", a.WatchMsTotal)
	}
	if a.RebufferRatio != 0.3 {
		t.Errorf("RebufferRatio = %v, want 0.3", a.RebufferRatio)
	}
	if a.Protocols["webrtc"] != 1 || a.Protocols["hls"] != 1 || len(a.Protocols) != 2 {
		t.Errorf("Protocols = %+v", a.Protocols)
	}
	if !a.LastUpdate.Equal(t0.Add(3 * time.Second)) {
		// The final live/a report in this sequence is s2's ended at +3s.
		t.Errorf("LastUpdate = %v", a.LastUpdate)
	}
	b := summary.Streams[1]
	if b.StreamKey != "live/b" || b.Sessions != 1 || b.ActiveSessions != 1 || b.Protocols["unknown"] != 1 {
		t.Errorf("live/b summary = %+v", b)
	}
	if b.UniqueViewers != 1 || b.Reports != 1 {
		t.Errorf("live/b unique viewers = %d reports = %d, want 1/1", b.UniqueViewers, b.Reports)
	}
}

func TestQoEStoreFirstFrameFallsBackToSessionAge(t *testing.T) {
	store := NewQoEStore()
	t0 := time.Unix(1700000000, 0)
	if err := store.Record(QoEBeacon{StreamKey: "live/a", SessionID: "s1", Event: "start"}, t0); err != nil {
		t.Fatal(err)
	}
	if err := store.Record(QoEBeacon{StreamKey: "live/a", SessionID: "s1", Event: "first_frame"}, t0.Add(1200*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	summary := store.Summary()
	if summary.Streams[0].StartupMsAvg != 1200 {
		t.Fatalf("StartupMsAvg = %v, want 1200", summary.Streams[0].StartupMsAvg)
	}
}

func TestQoEStoreRejectsCrossStreamSessionReuse(t *testing.T) {
	store := NewQoEStore()
	t0 := time.Unix(1700000000, 0)
	if err := store.Record(QoEBeacon{StreamKey: "live/a", SessionID: "s1", Event: "start"}, t0); err != nil {
		t.Fatal(err)
	}
	err := store.Record(QoEBeacon{StreamKey: "live/b", SessionID: "s1", Event: "start"}, t0)
	if err == nil || !strings.Contains(err.Error(), "already belongs to another stream") {
		t.Fatalf("err = %v", err)
	}
	summary := store.Summary()
	if len(summary.Streams) != 1 || summary.Streams[0].StreamKey != "live/a" {
		t.Fatalf("rejected reuse polluted the store: %+v", summary.Streams)
	}
}

func TestQoEStoreEvictsOldestSessionButKeepsTotals(t *testing.T) {
	store := NewQoEStore()
	store.maxSessions = 2
	t0 := time.Unix(1700000000, 0)
	for i, id := range []string{"s1", "s2", "s3"} {
		if err := store.Record(QoEBeacon{StreamKey: "live/a", SessionID: id, Protocol: "hls", Event: "start"}, t0.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatalf("record %s: %v", id, err)
		}
	}
	if len(store.sessions) != 2 {
		t.Fatalf("sessions = %d, want 2 after eviction", len(store.sessions))
	}
	if _, ok := store.sessions["s1"]; ok {
		t.Fatal("s1 should have been evicted as the oldest session")
	}
	if err := store.Record(QoEBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "hls", Event: "start"}, t0.Add(10*time.Second)); err != nil {
		t.Fatalf("re-record evicted session: %v", err)
	}
	summary := store.Summary()
	if summary.Streams[0].Sessions != 4 {
		t.Fatalf("Sessions = %d, want 4 (totals survive eviction)", summary.Streams[0].Sessions)
	}
}

func TestQoEStoreStreamCapacity(t *testing.T) {
	store := NewQoEStore()
	store.maxStreams = 1
	t0 := time.Unix(1700000000, 0)
	if err := store.Record(QoEBeacon{StreamKey: "live/a", SessionID: "s1", Event: "start"}, t0); err != nil {
		t.Fatal(err)
	}
	err := store.Record(QoEBeacon{StreamKey: "live/b", SessionID: "s2", Event: "start"}, t0)
	if !errors.Is(err, ErrQoEFull) {
		t.Fatalf("err = %v, want ErrQoEFull", err)
	}
}

func TestQoERecordCMCD(t *testing.T) {
	store := NewQoEStore()
	t0 := time.Unix(1700000000, 0)

	if err := store.RecordCMCD("live/a", cmcd.Data{ContentID: "live/a", StreamingFormat: "h", HasBuffer: true, BufferMs: 4000}, t0); err == nil || !strings.Contains(err.Error(), "sid") {
		t.Fatalf("missing sid err = %v", err)
	}
	if err := store.RecordCMCD("../x", cmcd.Data{SessionID: "c1"}, t0); err == nil || !strings.Contains(err.Error(), "stream_key is invalid") {
		t.Fatalf("bad stream key err = %v", err)
	}

	reports := []struct {
		at   time.Duration
		data cmcd.Data
	}{
		{0, cmcd.Data{SessionID: "c1", StreamingFormat: "h", HasBuffer: true, BufferMs: 4000, HasThroughput: true, MeasuredThroughputKbps: 2500}},
		{5 * time.Second, cmcd.Data{SessionID: "c1", StreamingFormat: "h", HasBuffer: true, BufferMs: 6000, HasThroughput: true, MeasuredThroughputKbps: 2500, Starvation: true}},
		{10 * time.Second, cmcd.Data{SessionID: "c1", StreamingFormat: "h", Startup: true}},
	}
	for _, rec := range reports {
		if err := store.RecordCMCD("live/a", rec.data, t0.Add(rec.at)); err != nil {
			t.Fatalf("RecordCMCD(%+v): %v", rec.data, err)
		}
	}
	if err := store.RecordCMCD("live/b", cmcd.Data{SessionID: "c1"}, t0); err == nil || !strings.Contains(err.Error(), "already belongs to another stream") {
		t.Fatalf("cross-stream err = %v", err)
	}
	if err := store.RecordCMCD("live/a", cmcd.Data{SessionID: "c2", StreamingFormat: "d"}, t0.Add(11*time.Second)); err != nil {
		t.Fatalf("dash cmcd: %v", err)
	}

	summary := store.Summary()
	if summary.TotalReports != 4 {
		t.Fatalf("TotalReports = %d, want 4", summary.TotalReports)
	}
	a := summary.Streams[0]
	if a.StreamKey != "live/a" || a.CMCDReports != 4 || a.Reports != 4 {
		t.Fatalf("live/a cmcd = %d reports = %d, want 4/4", a.CMCDReports, a.Reports)
	}
	if a.Sessions != 2 || a.StallCount != 1 || a.RebufferMsTotal != 0 {
		t.Errorf("sessions = %d stalls = %d rebuffer = %d, want 2/1/0", a.Sessions, a.StallCount, a.RebufferMsTotal)
	}
	if a.BufferMsAvg != 6000 {
		t.Errorf("BufferMsAvg = %v, want latest per session 6000", a.BufferMsAvg)
	}
	if a.ThroughputKbpsAvg != 2500 {
		t.Errorf("ThroughputKbpsAvg = %v, want 2500", a.ThroughputKbpsAvg)
	}
	if a.Protocols["hls"] != 1 || a.Protocols["dash"] != 1 || len(a.Protocols) != 2 {
		t.Errorf("Protocols = %+v", a.Protocols)
	}

	window := store.SummaryRange(t0, t0.Add(time.Minute))
	if len(window.Streams) != 1 {
		t.Fatalf("window streams = %d, want 1", len(window.Streams))
	}
	wa := window.Streams[0]
	if wa.CMCDReports != 4 || wa.Reports != 4 {
		t.Errorf("window cmcd = %d reports = %d, want 4/4", wa.CMCDReports, wa.Reports)
	}
	if wa.BufferMsAvg != 5000 {
		t.Errorf("window BufferMsAvg = %v, want sample average 5000", wa.BufferMsAvg)
	}
	if wa.ThroughputKbpsAvg != 2500 {
		t.Errorf("window ThroughputKbpsAvg = %v, want 2500", wa.ThroughputKbpsAvg)
	}
	if wa.StallCount != 1 {
		t.Errorf("window StallCount = %d, want 1", wa.StallCount)
	}
}

func TestQoESummaryRangeFiltersByTime(t *testing.T) {
	store := NewQoEStore()
	// 40 seconds past a minute boundary so sub-minute offsets land in
	// distinct minute buckets.
	t0 := time.Unix(1700000040, 0)
	mustRecord := func(beacon QoEBeacon, at time.Time) {
		t.Helper()
		if err := store.Record(beacon, at); err != nil {
			t.Fatalf("Record(%+v): %v", beacon, err)
		}
	}
	mustRecord(QoEBeacon{StreamKey: "live/a", SessionID: "a1", Protocol: "hls", Event: "start"}, t0)
	mustRecord(QoEBeacon{StreamKey: "live/a", SessionID: "a1", Protocol: "hls", Event: "first_frame", StartupMs: 400}, t0.Add(30*time.Second))
	mustRecord(QoEBeacon{StreamKey: "live/a", SessionID: "a1", Protocol: "hls", Event: "sample", LatencyMs: 100, WatchedMs: 1000}, t0.Add(31*time.Second))
	mustRecord(QoEBeacon{StreamKey: "live/a", SessionID: "a2", Protocol: "webrtc", Event: "start"}, t0.Add(2*time.Minute))
	mustRecord(QoEBeacon{StreamKey: "live/a", SessionID: "a2", Protocol: "webrtc", Event: "first_frame", StartupMs: 600}, t0.Add(2*time.Minute+time.Second))
	mustRecord(QoEBeacon{StreamKey: "live/a", SessionID: "a2", Protocol: "webrtc", Event: "rebuffer", RebufferMs: 500}, t0.Add(2*time.Minute+2*time.Second))
	mustRecord(QoEBeacon{StreamKey: "live/a", SessionID: "a2", Protocol: "webrtc", Event: "error"}, t0.Add(2*time.Minute+3*time.Second))
	mustRecord(QoEBeacon{StreamKey: "live/a", SessionID: "a2", Protocol: "webrtc", Event: "ended", WatchedMs: 2000}, t0.Add(2*time.Minute+4*time.Second))

	first := store.SummaryRange(t0, t0.Add(time.Minute))
	if first.From == nil || first.To == nil || !first.From.Equal(t0) || !first.To.Equal(t0.Add(time.Minute)) {
		t.Fatalf("range bounds = %v %v", first.From, first.To)
	}
	if first.TotalReports != 3 || len(first.Streams) != 1 {
		t.Fatalf("first-minute total = %d streams = %d, want 3/1", first.TotalReports, len(first.Streams))
	}
	item := first.Streams[0]
	if item.Sessions != 1 || item.FirstFrames != 1 || item.FirstFrameRate != 1 {
		t.Errorf("sessions = %d first frames = %d rate = %v, want 1/1/1", item.Sessions, item.FirstFrames, item.FirstFrameRate)
	}
	if item.StartupMsAvg != 400 || item.LatencyMsAvg != 100 || item.WatchMsTotal != 1000 || item.Errors != 0 {
		t.Errorf("first minute = %+v", item)
	}
	if item.UniqueViewers != 1 || item.ActiveSessions != 1 {
		t.Errorf("unique viewers = %d active = %d, want 1/1", item.UniqueViewers, item.ActiveSessions)
	}
	if item.Protocols["hls"] != 1 || len(item.Protocols) != 1 {
		t.Errorf("protocols = %+v, want hls only", item.Protocols)
	}
	if !item.LastUpdate.Equal(t0.Add(31 * time.Second)) {
		t.Errorf("LastUpdate = %v", item.LastUpdate)
	}

	all := store.SummaryRange(t0, t0.Add(3*time.Minute))
	item = all.Streams[0]
	if all.TotalReports != 8 {
		t.Errorf("TotalReports = %d, want 8", all.TotalReports)
	}
	if item.Sessions != 2 || item.FirstFrames != 2 || item.StartupMsAvg != 500 {
		t.Errorf("sessions = %d first frames = %d startup = %v, want 2/2/500", item.Sessions, item.FirstFrames, item.StartupMsAvg)
	}
	if item.RebufferMsTotal != 500 || item.StallCount != 1 || item.Errors != 1 {
		t.Errorf("rebuffer = %d stalls = %d errors = %d, want 500/1/1", item.RebufferMsTotal, item.StallCount, item.Errors)
	}
	if item.WatchMsTotal != 3000 || item.RebufferRatio != 0.1 {
		t.Errorf("watch = %d ratio = %v, want 3000/0.1", item.WatchMsTotal, item.RebufferRatio)
	}
	if item.LatencyMsAvg != 100 {
		t.Errorf("LatencyMsAvg = %v, want 100", item.LatencyMsAvg)
	}
	if item.UniqueViewers != 2 || item.ActiveSessions != 0 {
		t.Errorf("unique viewers = %d active = %d, want 2/0", item.UniqueViewers, item.ActiveSessions)
	}
	if item.Protocols["hls"] != 1 || item.Protocols["webrtc"] != 1 {
		t.Errorf("protocols = %+v", item.Protocols)
	}

	empty := store.SummaryRange(t0.Add(10*time.Minute), t0.Add(11*time.Minute))
	if empty.TotalReports != 0 || len(empty.Streams) != 0 {
		t.Errorf("empty window = %+v", empty)
	}
	if empty.From == nil {
		t.Error("empty window must still report its bounds")
	}
	backwards := store.SummaryRange(t0.Add(time.Minute), t0)
	if backwards.TotalReports != 0 || len(backwards.Streams) != 0 {
		t.Errorf("backwards window = %+v", backwards)
	}
}

func TestQoEStorePrunesBucketsOutsideRetention(t *testing.T) {
	store := NewQoEStore()
	t0 := time.Unix(1700000040, 0)
	if err := store.Record(QoEBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "hls", Event: "start"}, t0); err != nil {
		t.Fatal(err)
	}
	late := t0.Add(QoERetention + 5*time.Minute)
	if err := store.Record(QoEBeacon{StreamKey: "live/a", SessionID: "s2", Protocol: "hls", Event: "start"}, late); err != nil {
		t.Fatal(err)
	}
	old := store.SummaryRange(t0, t0.Add(time.Minute))
	if old.TotalReports != 0 {
		t.Fatalf("reports before retention should be pruned: %+v", old)
	}
	if len(old.Streams) != 1 || old.Streams[0].Reports != 0 || old.Streams[0].Sessions != 0 {
		t.Fatalf("pruned window should keep only the retained session view: %+v", old.Streams)
	}
	if old.Streams[0].UniqueViewers != 1 {
		t.Fatalf("retained session a1 should still count as a viewer: %+v", old.Streams[0])
	}
	recent := store.SummaryRange(late.Add(-time.Minute), late.Add(time.Minute))
	if recent.TotalReports != 1 || len(recent.Streams) != 1 || recent.Streams[0].Sessions != 1 {
		t.Fatalf("recent window = %+v", recent)
	}
	// Lifetime totals survive bucket pruning.
	lifetime := store.Summary()
	if lifetime.Streams[0].Sessions != 2 || lifetime.Streams[0].Reports != 2 {
		t.Fatalf("lifetime = %+v", lifetime.Streams[0])
	}
}

func TestQoEBucketsStayBoundedPerStream(t *testing.T) {
	store := NewQoEStore()
	t0 := time.Unix(1700000040, 0)
	for i := 0; i < 10; i++ {
		at := t0.Add(time.Duration(i) * 2 * qoeBucketDuration)
		if err := store.Record(QoEBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "hls", Event: "sample"}, at); err != nil {
			t.Fatal(err)
		}
	}
	agg := store.streams["live/a"]
	maxBuckets := int(QoERetention/qoeBucketDuration) + 1
	if len(agg.buckets) > maxBuckets {
		t.Fatalf("buckets = %d, want <= %d", len(agg.buckets), maxBuckets)
	}
}

type stubTenantResolver struct{ tenant string }

func (r stubTenantResolver) Name() string                  { return "quota" }
func (r stubTenantResolver) Init(*Server) error            { return nil }
func (r stubTenantResolver) Hooks() []HookRegistration     { return nil }
func (r stubTenantResolver) Close() error                  { return nil }
func (r stubTenantResolver) TenantForStream(string) string { return r.tenant }

func TestServerQoEStoreAndTenantResolution(t *testing.T) {
	s := NewServer(config.Defaults())
	qoe := s.QoE()
	if qoe == nil || qoe != s.QoE() {
		t.Fatal("server must expose a shared QoE store")
	}
	if got := s.StreamTenant("live/a"); got != DefaultTenantName {
		t.Fatalf("StreamTenant without quota = %q, want %q", got, DefaultTenantName)
	}
	s.modules = append(s.modules, stubTenantResolver{tenant: "tenant-a"})
	if got := s.StreamTenant("live/a"); got != "tenant-a" {
		t.Fatalf("StreamTenant = %q, want tenant-a", got)
	}
}

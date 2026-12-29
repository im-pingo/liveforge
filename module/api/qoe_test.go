package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func TestQoEBeaconValidation(t *testing.T) {
	cases := []struct {
		name   string
		beacon qoeBeacon
		want   string
	}{
		{"missing stream key", qoeBeacon{SessionID: "s1", Event: "start"}, "stream_key is invalid"},
		{"path stream key", qoeBeacon{StreamKey: "../x", SessionID: "s1", Event: "start"}, "stream_key is invalid"},
		{"missing session id", qoeBeacon{StreamKey: "live/a", Event: "start"}, "session_id is required"},
		{"session id with space", qoeBeacon{StreamKey: "live/a", SessionID: "s 1", Event: "start"}, "session_id is required"},
		{"unknown event", qoeBeacon{StreamKey: "live/a", SessionID: "s1", Event: "bogus"}, "event must be one of"},
		{"bad protocol", qoeBeacon{StreamKey: "live/a", SessionID: "s1", Event: "start", Protocol: "HLS!"}, "protocol must be a short lowercase identifier"},
		{"bad resolution", qoeBeacon{StreamKey: "live/a", SessionID: "s1", Event: "sample", Resolution: "1280 720"}, "resolution is invalid"},
		{"negative metric", qoeBeacon{StreamKey: "live/a", SessionID: "s1", Event: "first_frame", StartupMs: -1}, "quality metrics must be non-negative"},
		{"huge metric", qoeBeacon{StreamKey: "live/a", SessionID: "s1", Event: "sample", WatchedMs: qoeMaxMetricValue + 1}, "quality metrics must be non-negative"},
		{"negative stall count", qoeBeacon{StreamKey: "live/a", SessionID: "s1", Event: "rebuffer", StallCount: -1}, "stall_count is out of range"},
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
		beacon qoeBeacon
	}{
		{0, qoeBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "webrtc", Event: "start"}},
		{1 * time.Second, qoeBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "webrtc", Event: "first_frame", StartupMs: 500}},
		{2 * time.Second, qoeBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "webrtc", Event: "first_frame", StartupMs: 999}},
		{3 * time.Second, qoeBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "webrtc", Event: "rebuffer", RebufferMs: 2000}},
		{4 * time.Second, qoeBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "webrtc", Event: "sample", LatencyMs: 120, WatchedMs: 3000, Resolution: "1280x720"}},
		{14 * time.Second, qoeBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "webrtc", Event: "sample", LatencyMs: 80, WatchedMs: 4000}},
		{15 * time.Second, qoeBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "webrtc", Event: "error", Error: "decoder\nfailed"}},
		{16 * time.Second, qoeBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "webrtc", Event: "ended", WatchedMs: 5000}},
		{0, qoeBeacon{StreamKey: "live/a", SessionID: "s2", Protocol: "hls", Event: "start"}},
		{1 * time.Second, qoeBeacon{StreamKey: "live/a", SessionID: "s2", Protocol: "hls", Event: "first_frame", StartupMs: 800}},
		{2 * time.Second, qoeBeacon{StreamKey: "live/a", SessionID: "s2", Protocol: "hls", Event: "rebuffer", RebufferMs: 1000, StallCount: 2}},
		{3 * time.Second, qoeBeacon{StreamKey: "live/a", SessionID: "s2", Protocol: "hls", Event: "ended", WatchedMs: 2000}},
		{0, qoeBeacon{StreamKey: "live/b", SessionID: "s3", Event: "start"}},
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
}

func TestQoEStoreFirstFrameFallsBackToSessionAge(t *testing.T) {
	store := NewQoEStore()
	t0 := time.Unix(1700000000, 0)
	if err := store.Record(qoeBeacon{StreamKey: "live/a", SessionID: "s1", Event: "start"}, t0); err != nil {
		t.Fatal(err)
	}
	if err := store.Record(qoeBeacon{StreamKey: "live/a", SessionID: "s1", Event: "first_frame"}, t0.Add(1200*time.Millisecond)); err != nil {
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
	if err := store.Record(qoeBeacon{StreamKey: "live/a", SessionID: "s1", Event: "start"}, t0); err != nil {
		t.Fatal(err)
	}
	err := store.Record(qoeBeacon{StreamKey: "live/b", SessionID: "s1", Event: "start"}, t0)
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
		if err := store.Record(qoeBeacon{StreamKey: "live/a", SessionID: id, Protocol: "hls", Event: "start"}, t0.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatalf("record %s: %v", id, err)
		}
	}
	if len(store.sessions) != 2 {
		t.Fatalf("sessions = %d, want 2 after eviction", len(store.sessions))
	}
	if _, ok := store.sessions["s1"]; ok {
		t.Fatal("s1 should have been evicted as the oldest session")
	}
	if err := store.Record(qoeBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "hls", Event: "start"}, t0.Add(10*time.Second)); err != nil {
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
	if err := store.Record(qoeBeacon{StreamKey: "live/a", SessionID: "s1", Event: "start"}, t0); err != nil {
		t.Fatal(err)
	}
	err := store.Record(qoeBeacon{StreamKey: "live/b", SessionID: "s2", Event: "start"}, t0)
	if !errors.Is(err, errQoEFull) {
		t.Fatalf("err = %v, want errQoEFull", err)
	}
}

func TestHandleQoEReportAndSummary(t *testing.T) {
	h, _ := newTestHandlers(t)

	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/qoe", strings.NewReader(body))
		w := httptest.NewRecorder()
		h.handleQoEReport(w, req)
		return w
	}

	w := post(`{"stream_key":"live/a","session_id":"s1","protocol":"hls","event":"start"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"accepted":true`) {
		t.Fatalf("body = %s", w.Body.String())
	}
	if w := post(`{"stream_key":"live/a","session_id":"s1","event":"bogus"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid event status = %d, want 400", w.Code)
	}
	if w := post(`{"stream_key":`); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid json status = %d, want 400", w.Code)
	}
	oversized := `{"stream_key":"live/a","session_id":"s1","event":"error","error":"` + strings.Repeat("a", qoeBodyLimit+64) + `"}`
	if w := post(oversized); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized status = %d, want 413", w.Code)
	}

	if w := post(`{"stream_key":"live/b","session_id":"s2","protocol":"webrtc","event":"start"}`); w.Code != http.StatusOK {
		t.Fatalf("live/b status = %d", w.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/qoe/summary?stream_key=live/a", nil)
	w = httptest.NewRecorder()
	h.handleQoESummary(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("summary status = %d", w.Code)
	}
	var summary QoESummary
	if err := json.Unmarshal(decodeAPIData(t, w.Body.Bytes()), &summary); err != nil {
		t.Fatal(err)
	}
	if len(summary.Streams) != 1 || summary.Streams[0].StreamKey != "live/a" {
		t.Fatalf("filtered summary = %+v", summary.Streams)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/qoe/summary", nil)
	w = httptest.NewRecorder()
	h.handleQoESummary(w, req)
	if err := json.Unmarshal(decodeAPIData(t, w.Body.Bytes()), &summary); err != nil {
		t.Fatal(err)
	}
	if len(summary.Streams) != 2 {
		t.Fatalf("unfiltered summary streams = %d, want 2", len(summary.Streams))
	}
}

func TestQoEPublicBeaconPassesSecurityHandler(t *testing.T) {
	cfg := config.Defaults()
	cfg.API.Auth.Tokens = []config.APIAuthToken{{Name: "viewer", Token: "view-token", Role: "viewer"}}
	server := core.NewServer(cfg)
	audit := NewAuditStore(16)
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	handler := buildSecurityHandler(next, server, audit)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/qoe", strings.NewReader(`{}`))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("public qoe beacon status = %d, want 204", w.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/qoe/summary", nil)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("qoe summary without auth status = %d, want 401", w.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/qoe/summary", nil)
	req.Header.Set("Authorization", "Bearer view-token")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("qoe summary with viewer status = %d, want 204", w.Code)
	}
}

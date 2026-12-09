package alarmenrich

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

type fakeResolver struct {
	keys map[string][]string
}

func (f *fakeResolver) StreamKeysForDevice(deviceID string) []string {
	return f.keys[deviceID]
}

type fakeCapture struct {
	snapshot    core.CaptureArtifact
	snapshotErr error
	clip        core.CaptureArtifact
	clipErr     error
	delay       time.Duration
	block       chan struct{}
	calls       atomic.Int64
}

func (f *fakeCapture) Snapshot(ctx context.Context, _ string) (core.CaptureArtifact, error) {
	f.calls.Add(1)
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return core.CaptureArtifact{}, ctx.Err()
		}
	}
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return core.CaptureArtifact{}, ctx.Err()
		}
	}
	return f.snapshot, f.snapshotErr
}

func (f *fakeCapture) Clip(_ context.Context, _ string, _ time.Duration) (core.CaptureArtifact, error) {
	return f.clip, f.clipErr
}

func testConfig() config.AlarmEnrichConfig {
	return config.AlarmEnrichConfig{
		Enabled:         true,
		StreamPattern:   "*",
		Snapshot:        true,
		ClipDuration:    10 * time.Second,
		Timeout:         2 * time.Second,
		Workers:         1,
		QueueSize:       4,
		MaxRecentEvents: 2,
	}
}

func newTestModule(t *testing.T, cfg config.AlarmEnrichConfig) (*Module, *core.Server) {
	t.Helper()
	full := config.Defaults()
	full.AlarmEnrich = cfg
	server := core.NewServer(full)
	m := NewModule()
	if err := m.Init(server); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m, server
}

func captureEnriched(t *testing.T, server *core.Server) <-chan *core.EventContext {
	t.Helper()
	ch := make(chan *core.EventContext, 4)
	server.GetEventBus().Register(core.HookRegistration{
		Event: core.EventAlarmEnriched,
		Mode:  core.HookAsync,
		Handler: func(ctx *core.EventContext) error {
			ch <- ctx
			return nil
		},
	})
	return ch
}

func alarmContext() *core.EventContext {
	return &core.EventContext{
		Protocol: "gb28181",
		Extra: map[string]any{
			"alarm_id":  "7",
			"device_id": "dev-1",
			"priority":  "1",
			"method":    "5",
			"type":      "1",
		},
	}
}

func TestAlarmEnrichmentEmitsSnapshotAndContext(t *testing.T) {
	cfg := testConfig()
	m, server := newTestModule(t, cfg)
	streamKey := "gb28181/ch-1"
	if _, err := server.StreamHub().GetOrCreate(streamKey); err != nil {
		t.Fatal(err)
	}
	m.resolver = &fakeResolver{keys: map[string][]string{"dev-1": {streamKey}}}
	m.capture = &fakeCapture{snapshot: core.CaptureArtifact{
		ID: "cap_1", Kind: "snapshot", State: "ready", ContentPath: "/api/v1/captures/cap_1/content",
	}}
	enriched := captureEnriched(t, server)

	if err := m.onAnalysisResult(&core.EventContext{
		StreamKey: streamKey,
		Extra: map[string]any{"events": []core.AnalysisEvent{
			{Type: "object", Text: "person", Confidence: 0.9},
			{Type: "transcript", Text: "help"},
			{Type: "object", Text: "car"},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.onAlarm(alarmContext()); err != nil {
		t.Fatal(err)
	}

	select {
	case ctx := <-enriched:
		if ctx.StreamKey != streamKey || ctx.Protocol != "alarm-enrich" {
			t.Fatalf("context = %+v", ctx)
		}
		if ctx.Extra["alarm_id"] != "7" || ctx.Extra["device_id"] != "dev-1" {
			t.Fatalf("extra = %+v", ctx.Extra)
		}
		artifact, ok := ctx.Extra["snapshot"].(core.CaptureArtifact)
		if !ok || artifact.ID != "cap_1" {
			t.Fatalf("snapshot = %+v", ctx.Extra["snapshot"])
		}
		events, ok := ctx.Extra["recent_events"].([]core.AnalysisEvent)
		if !ok || len(events) != 2 || events[0].Text != "help" || events[1].Text != "car" {
			t.Fatalf("recent events = %+v", ctx.Extra["recent_events"])
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no enriched alarm event")
	}

	if status := m.status(); status.Alarms != 1 || status.Enriched != 1 || status.Unresolved != 0 {
		t.Fatalf("status = %+v", status)
	}
}

func TestAlarmEnrichmentSkipsUnresolvedDevice(t *testing.T) {
	m, _ := newTestModule(t, testConfig())
	m.resolver = &fakeResolver{keys: map[string][]string{"dev-1": {"gb28181/missing"}}}
	m.capture = &fakeCapture{}
	if err := m.onAlarm(alarmContext()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if m.status().Unresolved == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	status := m.status()
	if status.Unresolved != 1 || status.Enriched != 0 {
		t.Fatalf("status = %+v", status)
	}
}

func TestAlarmEnrichmentDropsWhenQueueFull(t *testing.T) {
	cfg := testConfig()
	cfg.QueueSize = 1
	m, server := newTestModule(t, cfg)
	streamKey := "gb28181/ch-1"
	if _, err := server.StreamHub().GetOrCreate(streamKey); err != nil {
		t.Fatal(err)
	}
	block := make(chan struct{})
	m.resolver = &fakeResolver{keys: map[string][]string{"dev-1": {streamKey}}}
	m.capture = &fakeCapture{block: block, snapshot: core.CaptureArtifact{ID: "cap_1"}}

	for i := 0; i < 4; i++ {
		if err := m.onAlarm(alarmContext()); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if m.status().Dropped > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if status := m.status(); status.Dropped == 0 {
		t.Fatalf("status = %+v", status)
	}
	close(block)
}

func TestAlarmEnrichmentDisabled(t *testing.T) {
	cfg := testConfig()
	cfg.Enabled = false
	m, _ := newTestModule(t, cfg)
	if err := m.onAlarm(alarmContext()); err != nil {
		t.Fatal(err)
	}
	if status := m.status(); status.Alarms != 0 || status.Dropped != 0 {
		t.Fatalf("status = %+v", status)
	}
}

func TestAlarmEnrichmentClipAndErrors(t *testing.T) {
	cfg := testConfig()
	cfg.Snapshot = false
	cfg.Clip = true
	m, server := newTestModule(t, cfg)
	streamKey := "gb28181/ch-1"
	if _, err := server.StreamHub().GetOrCreate(streamKey); err != nil {
		t.Fatal(err)
	}
	m.resolver = &fakeResolver{keys: map[string][]string{"dev-1": {streamKey}}}
	m.capture = &fakeCapture{
		clip:    core.CaptureArtifact{ID: "cap_clip"},
		clipErr: context.DeadlineExceeded,
	}
	enriched := captureEnriched(t, server)
	if err := m.onAlarm(alarmContext()); err != nil {
		t.Fatal(err)
	}
	select {
	case ctx := <-enriched:
		artifact, ok := ctx.Extra["clip"].(core.CaptureArtifact)
		if !ok || artifact.ID != "cap_clip" {
			t.Fatalf("clip = %+v", ctx.Extra["clip"])
		}
		if _, ok := ctx.Extra["clip_error"]; !ok {
			t.Fatalf("clip_error missing: %+v", ctx.Extra)
		}
		if _, ok := ctx.Extra["snapshot"]; ok {
			t.Fatalf("snapshot should be disabled: %+v", ctx.Extra)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no enriched alarm event")
	}
}

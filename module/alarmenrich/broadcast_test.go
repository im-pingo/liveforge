package alarmenrich

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

type fakeBroadcaster struct {
	mu       sync.Mutex
	requests []core.VoiceBroadcastRequest
	result   core.VoiceBroadcastResult
	err      error
	deadline bool
}

func (f *fakeBroadcaster) Broadcast(ctx context.Context, req core.VoiceBroadcastRequest) (core.VoiceBroadcastResult, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req)
	_, hasDeadline := ctx.Deadline()
	f.deadline = hasDeadline
	result, err := f.result, f.err
	f.mu.Unlock()
	return result, err
}

func (f *fakeBroadcaster) calls() []core.VoiceBroadcastRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]core.VoiceBroadcastRequest(nil), f.requests...)
}

func broadcastConfig() config.AlarmEnrichConfig {
	cfg := testConfig()
	cfg.Snapshot = false
	cfg.Broadcast = config.AlarmEnrichBroadcastConfig{
		Enabled:  true,
		Text:     "Alarm {alarm_id} type {type} on {device_id} ({stream_key})",
		Cooldown: time.Minute,
	}
	return cfg
}

func newBroadcastTestModule(t *testing.T, cfg config.AlarmEnrichConfig) (*Module, *core.Server, <-chan *core.EventContext) {
	t.Helper()
	m, server := newTestModule(t, cfg)
	streamKey := "gb28181/ch-1"
	if _, err := server.StreamHub().GetOrCreate(streamKey); err != nil {
		t.Fatal(err)
	}
	m.resolver = &fakeResolver{keys: map[string][]string{"dev-1": {streamKey}}}
	m.capture = &fakeCapture{}
	return m, server, captureEnriched(t, server)
}

func awaitEnriched(t *testing.T, enriched <-chan *core.EventContext) *core.EventContext {
	t.Helper()
	select {
	case ctx := <-enriched:
		return ctx
	case <-time.After(3 * time.Second):
		t.Fatal("no enriched alarm event")
		return nil
	}
}

func TestAlarmBroadcastPlaysRenderedText(t *testing.T) {
	m, _, enriched := newBroadcastTestModule(t, broadcastConfig())
	broadcaster := &fakeBroadcaster{result: core.VoiceBroadcastResult{ID: "call-1", ChannelID: "ch-1", State: "streaming"}}
	m.broadcast = broadcaster

	if err := m.onAlarm(alarmContext()); err != nil {
		t.Fatal(err)
	}
	ctx := awaitEnriched(t, enriched)
	result, ok := ctx.Extra["broadcast"].(core.VoiceBroadcastResult)
	if !ok || result.ID != "call-1" {
		t.Fatalf("broadcast result = %#v", ctx.Extra["broadcast"])
	}
	if _, failed := ctx.Extra["broadcast_error"]; failed {
		t.Fatalf("unexpected broadcast_error: %v", ctx.Extra["broadcast_error"])
	}
	calls := broadcaster.calls()
	if len(calls) != 1 {
		t.Fatalf("broadcast calls = %d, want 1", len(calls))
	}
	want := core.VoiceBroadcastRequest{
		StreamKey: "gb28181/ch-1",
		DeviceID:  "dev-1",
		Text:      "Alarm 7 type 1 on dev-1 (gb28181/ch-1)",
	}
	if calls[0].StreamKey != want.StreamKey || calls[0].DeviceID != want.DeviceID || calls[0].Text != want.Text {
		t.Fatalf("broadcast request = %+v, want %+v", calls[0], want)
	}
	if !broadcaster.deadline {
		t.Fatal("broadcast context has no deadline")
	}
	status := m.status()
	if !status.BroadcastEnabled || status.Broadcasts != 1 || status.BroadcastSkipped != 0 || status.BroadcastFailed != 0 {
		t.Fatalf("status = %+v", status)
	}
}

func TestAlarmBroadcastCooldownSkipsRepeats(t *testing.T) {
	m, _, enriched := newBroadcastTestModule(t, broadcastConfig())
	broadcaster := &fakeBroadcaster{}
	m.broadcast = broadcaster

	for i := 0; i < 2; i++ {
		if err := m.onAlarm(alarmContext()); err != nil {
			t.Fatal(err)
		}
		awaitEnriched(t, enriched)
	}
	if got := len(broadcaster.calls()); got != 1 {
		t.Fatalf("broadcast calls = %d, want 1 within cooldown", got)
	}
	if status := m.status(); status.Broadcasts != 1 || status.BroadcastSkipped != 1 {
		t.Fatalf("status = %+v", status)
	}
}

func TestAlarmBroadcastWithoutCooldownAlwaysPlays(t *testing.T) {
	cfg := broadcastConfig()
	cfg.Broadcast.Cooldown = 0
	m, _, enriched := newBroadcastTestModule(t, cfg)
	broadcaster := &fakeBroadcaster{}
	m.broadcast = broadcaster
	for i := 0; i < 3; i++ {
		if err := m.onAlarm(alarmContext()); err != nil {
			t.Fatal(err)
		}
		awaitEnriched(t, enriched)
	}
	if got := len(broadcaster.calls()); got != 3 {
		t.Fatalf("broadcast calls = %d, want 3 without cooldown", got)
	}
}

func TestAlarmBroadcastFailureIsRecorded(t *testing.T) {
	m, _, enriched := newBroadcastTestModule(t, broadcastConfig())
	m.broadcast = &fakeBroadcaster{err: errors.New("device rejected broadcast")}
	if err := m.onAlarm(alarmContext()); err != nil {
		t.Fatal(err)
	}
	ctx := awaitEnriched(t, enriched)
	if ctx.Extra["broadcast_error"] != "device rejected broadcast" {
		t.Fatalf("broadcast_error = %#v", ctx.Extra["broadcast_error"])
	}
	if _, ok := ctx.Extra["broadcast"]; ok {
		t.Fatal("failed broadcast attached a result")
	}
	status := m.status()
	if status.BroadcastFailed != 1 || status.Broadcasts != 0 || status.LastError != "broadcast: device rejected broadcast" {
		t.Fatalf("status = %+v", status)
	}
	if status.Enriched != 1 {
		t.Fatalf("enrichment must still complete after a broadcast failure: %+v", status)
	}
}

func TestAlarmBroadcastWithoutServiceIsSkipped(t *testing.T) {
	m, _, enriched := newBroadcastTestModule(t, broadcastConfig())
	if err := m.onAlarm(alarmContext()); err != nil {
		t.Fatal(err)
	}
	ctx := awaitEnriched(t, enriched)
	if ctx.Extra["broadcast_error"] != "voice broadcast service is not available" {
		t.Fatalf("broadcast_error = %#v", ctx.Extra["broadcast_error"])
	}
	if status := m.status(); status.BroadcastSkipped != 1 || status.Broadcasts != 0 {
		t.Fatalf("status = %+v", status)
	}
}

func TestAlarmBroadcastEmptyTextIsSkipped(t *testing.T) {
	cfg := broadcastConfig()
	cfg.Broadcast.Text = "{alarm_time}"
	m, _, enriched := newBroadcastTestModule(t, cfg)
	broadcaster := &fakeBroadcaster{}
	m.broadcast = broadcaster
	if err := m.onAlarm(alarmContext()); err != nil {
		t.Fatal(err)
	}
	awaitEnriched(t, enriched)
	if got := len(broadcaster.calls()); got != 0 {
		t.Fatalf("broadcast calls = %d, want 0 for empty rendered text", got)
	}
	if status := m.status(); status.BroadcastSkipped != 1 {
		t.Fatalf("status = %+v", status)
	}
}

func TestAlarmBroadcastDisabledDoesNotCallService(t *testing.T) {
	cfg := broadcastConfig()
	cfg.Broadcast.Enabled = false
	m, _, enriched := newBroadcastTestModule(t, cfg)
	broadcaster := &fakeBroadcaster{}
	m.broadcast = broadcaster
	if err := m.onAlarm(alarmContext()); err != nil {
		t.Fatal(err)
	}
	ctx := awaitEnriched(t, enriched)
	if _, ok := ctx.Extra["broadcast"]; ok {
		t.Fatal("disabled broadcast attached a result")
	}
	if got := len(broadcaster.calls()); got != 0 {
		t.Fatalf("broadcast calls = %d, want 0", got)
	}
	if status := m.status(); status.BroadcastEnabled {
		t.Fatalf("status = %+v", status)
	}
}

func TestRenderBroadcastText(t *testing.T) {
	extra := map[string]any{
		"alarm_id":   " 42 ",
		"device_id":  "dev-9",
		"priority":   2,
		"method":     "5",
		"type":       nil,
		"alarm_time": "2026-12-25T10:00:00",
	}
	got := renderBroadcastText("{alarm_id}|{device_id}|{priority}|{method}|{type}|{alarm_time}|{stream_key}|{unknown}", extra, "gb28181/ch-9")
	want := "42|dev-9|2|5||2026-12-25T10:00:00|gb28181/ch-9|{unknown}"
	if got != want {
		t.Fatalf("renderBroadcastText = %q, want %q", got, want)
	}
	if got := renderBroadcastText("", extra, "s"); got != "" {
		t.Fatalf("empty template = %q", got)
	}
}

func TestBroadcastCooldownPrunesTrackedStreams(t *testing.T) {
	m := NewModule()
	for i := 0; i < maxTrackedStreams; i++ {
		if !m.broadcastCooldownAllow(time.Hour, fmt.Sprintf("stream-%d", i)) {
			t.Fatalf("first attempt for stream-%d was rejected", i)
		}
	}
	if !m.broadcastCooldownAllow(time.Hour, "stream-overflow") {
		t.Fatal("new stream rejected when the tracking table is full")
	}
	m.broadcastMu.Lock()
	tracked := len(m.broadcastLast)
	m.broadcastMu.Unlock()
	if tracked != maxTrackedStreams {
		t.Fatalf("tracked streams = %d, want bounded at %d", tracked, maxTrackedStreams)
	}
	if m.broadcastCooldownAllow(time.Hour, "stream-overflow") {
		t.Fatal("repeat within cooldown was allowed")
	}
	if !m.broadcastCooldownAllow(0, "stream-overflow") {
		t.Fatal("zero cooldown must always allow")
	}
}

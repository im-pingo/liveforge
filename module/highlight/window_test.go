package highlight

import (
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func TestClipWindow(t *testing.T) {
	tests := []struct {
		name               string
		start, end         int64
		pre, post, maxClip time.Duration
		wantFrom, wantTo   int64
		wantOK             bool
	}{
		{"pre and post roll", 10000, 12000, 5 * time.Second, 5 * time.Second, time.Minute, 5000, 17000, true},
		{"pre roll clamps at zero", 1000, 2000, 5 * time.Second, 0, time.Minute, 0, 2000, true},
		{"post roll trimmed first", 10000, 12000, 2 * time.Second, 30 * time.Second, 10 * time.Second, 8000, 18000, true},
		{"post roll at max keeps the event", 10000, 12000, 0, time.Minute, time.Minute, 10000, 70000, true},
		{"pre roll trimmed after post roll", 10000, 18000, 5 * time.Second, 5 * time.Second, 10 * time.Second, 8000, 18000, true},
		{"long event keeps its start", 1000, 100000, 0, 0, 30 * time.Second, 1000, 31000, true},
		{"long event drops pre roll", 10000, 100000, 5 * time.Second, 5 * time.Second, 30 * time.Second, 10000, 40000, true},
		{"no max clip", 10000, 12000, time.Second, time.Second, 0, 9000, 13000, true},
		{"empty window", 5000, 5000, time.Second, time.Second, time.Minute, 0, 0, false},
		{"reversed window", 6000, 5000, time.Second, time.Second, time.Minute, 0, 0, false},
		{"negative start", -1, 5000, time.Second, time.Second, time.Minute, 0, 0, false},
		{"end near overflow saturates", math.MaxInt64 - 1000, math.MaxInt64 - 10, 0, time.Minute, time.Minute,
			math.MaxInt64 - 1000, math.MaxInt64, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			from, to, ok := clipWindow(tt.start, tt.end, tt.pre, tt.post, tt.maxClip)
			if ok != tt.wantOK || from != tt.wantFrom || to != tt.wantTo {
				t.Fatalf("clipWindow = (%d, %d, %v), want (%d, %d, %v)", from, to, ok, tt.wantFrom, tt.wantTo, tt.wantOK)
			}
			if ok && tt.maxClip > 0 && to-from > tt.maxClip.Milliseconds() {
				t.Fatalf("window %d..%d exceeds max clip %s", from, to, tt.maxClip)
			}
			if ok && from > tt.start {
				t.Fatalf("window %d..%d drops the event start %d", from, to, tt.start)
			}
		})
	}
}

func TestSaturatingAdd(t *testing.T) {
	if got := saturatingAdd(math.MaxInt64-1, 5); got != math.MaxInt64 {
		t.Fatalf("saturatingAdd overflow = %d", got)
	}
	if got := saturatingAdd(10, 5); got != 15 {
		t.Fatalf("saturatingAdd = %d", got)
	}
}

func TestTriggerSchedulesRewindAfterSettle(t *testing.T) {
	cfg := testConfig()
	m := newTestModule(t, cfg)
	base := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	m.now = func() time.Time { return base }

	if err := m.onAnalysis(analysisContext("live/demo", core.AnalysisEvent{
		Type: "object", StartMS: 10000, EndMS: 12000, Confidence: 0.9,
	})); err != nil {
		t.Fatal(err)
	}
	jobs := drainJobs(m)
	// Without a server the DVR segment default (6s) applies:
	// post_roll 5s + segment 6s + margin 2s.
	if len(jobs) != 1 || !jobs[0].notBefore.Equal(base.Add(13*time.Second)) {
		t.Fatalf("jobs = %+v", jobs)
	}

	// Live jobs run immediately.
	if err := m.onAlarm(&core.EventContext{StreamKey: "live/demo", Extra: map[string]any{"type": "fire"}}); err != nil {
		t.Fatal(err)
	}
	jobs = drainJobs(m)
	if len(jobs) != 1 || jobs[0].rewind || !jobs[0].notBefore.IsZero() {
		t.Fatalf("live jobs = %+v", jobs)
	}
}

func TestRewindSettleUsesDVRSegmentDuration(t *testing.T) {
	cfg := testConfig()
	m := newTestModule(t, cfg)
	m.server = core.NewServer(&config.Config{DVR: config.DVRConfig{SegmentDuration: 2 * time.Second}})
	if got := m.rewindSettle(&cfg); got != 9*time.Second {
		t.Fatalf("rewindSettle = %s", got)
	}
}

func TestDroppedTriggerReleasesCooldown(t *testing.T) {
	cfg := testConfig()
	cfg.Cooldown = time.Minute
	cfg.QueueSize = 1
	m := newTestModule(t, cfg)
	alarm := func(key string) {
		t.Helper()
		if err := m.onAlarm(&core.EventContext{StreamKey: key, Extra: map[string]any{"type": "fire"}}); err != nil {
			t.Fatal(err)
		}
	}

	alarm("live/a") // queued; cooldown starts for live/a
	alarm("live/b") // queue full; must not start a cooldown for live/b
	if m.triggered.Load() != 1 || m.dropped.Load() != 1 {
		t.Fatalf("triggered = %d dropped = %d", m.triggered.Load(), m.dropped.Load())
	}
	drainJobs(m)
	alarm("live/b")
	if m.triggered.Load() != 2 || m.skipped.Load() != 0 {
		t.Fatalf("dropped trigger kept its cooldown: triggered = %d skipped = %d", m.triggered.Load(), m.skipped.Load())
	}
	alarm("live/a")
	if m.skipped.Load() != 1 {
		t.Fatalf("queued trigger should keep its cooldown: skipped = %d", m.skipped.Load())
	}
}

func TestCooldownMapIsBounded(t *testing.T) {
	m := NewModule()
	base := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	for i := 0; i < maxTrackedStreams; i++ {
		if !m.reserveCooldown(fmt.Sprintf("live/%d", i), base.Add(time.Duration(i)*time.Millisecond), time.Minute) {
			t.Fatalf("reserve %d refused", i)
		}
	}
	// A new stream evicts the oldest entry when nothing has expired yet.
	if !m.reserveCooldown("live/new", base.Add(time.Second), time.Minute) {
		t.Fatal("reserve for a new stream refused")
	}
	if len(m.cooldown) != maxTrackedStreams {
		t.Fatalf("cooldown entries = %d", len(m.cooldown))
	}
	if _, ok := m.cooldown["live/0"]; ok {
		t.Fatal("oldest cooldown entry should be evicted")
	}
	// Once the cooldown has passed, expired entries are pruned in bulk.
	if !m.reserveCooldown("live/later", base.Add(2*time.Minute), time.Minute) {
		t.Fatal("reserve after expiry refused")
	}
	if len(m.cooldown) != 1 {
		t.Fatalf("expired cooldown entries kept: %d", len(m.cooldown))
	}
	// release only clears the caller's own reservation.
	m.releaseCooldown("live/later", base)
	if _, ok := m.cooldown["live/later"]; !ok {
		t.Fatal("release with a stale reservation cleared a newer one")
	}
	m.releaseCooldown("live/later", base.Add(2*time.Minute))
	if _, ok := m.cooldown["live/later"]; ok {
		t.Fatal("release kept the reservation")
	}
}

func TestOnModerationSkipsManualActions(t *testing.T) {
	cfg := testConfig()
	m := newTestModule(t, cfg)
	if err := m.onModeration(&core.EventContext{
		StreamKey: "live/demo",
		Extra: map[string]any{
			"event_type":      "object",
			"label":           "nsfw",
			"confidence":      0.9,
			"manual":          true,
			"window_start_ms": int64(1000),
			"window_end_ms":   int64(2000),
		},
	}); err != nil {
		t.Fatal(err)
	}
	if jobs := drainJobs(m); len(jobs) != 0 || m.store.count() != 0 {
		t.Fatalf("manual moderation action created a highlight: %+v", jobs)
	}
}

func TestTriggerAfterCloseIsIgnored(t *testing.T) {
	cfg := testConfig()
	m := newTestModule(t, cfg)
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if err := m.onAlarm(&core.EventContext{StreamKey: "live/demo", Extra: map[string]any{"type": "fire"}}); err != nil {
		t.Fatal(err)
	}
	if m.store.count() != 0 || len(m.jobs) != 0 || m.triggered.Load() != 0 {
		t.Fatalf("trigger after close: retained = %d queued = %d", m.store.count(), len(m.jobs))
	}
	if queued, err := m.enqueue(highlightJob{id: "hl_0000000000000000"}); queued || !errors.Is(err, errDisabled) {
		t.Fatalf("enqueue after close = %v, %v", queued, err)
	}
}

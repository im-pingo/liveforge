package highlight

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func testConfig() config.HighlightConfig {
	return config.HighlightConfig{
		Enabled:       true,
		StreamPattern: "*",
		Events:        []string{"analysis", "moderation", "alarm"},
		PreRoll:       5 * time.Second,
		PostRoll:      5 * time.Second,
		Duration:      10 * time.Second,
		MaxClip:       60 * time.Second,
		Rewind:        true,
		Cooldown:      0,
		Workers:       1,
		QueueSize:     8,
		Timeout:       5 * time.Second,
		MaxHighlights: 16,
		Retention:     time.Hour,
	}
}

// newTestModule builds a module with a store and job channel but no workers,
// so tests can inspect queued jobs deterministically.
func newTestModule(t *testing.T, cfg config.HighlightConfig) *Module {
	t.Helper()
	m := NewModule()
	m.cfg.Store(&cfg)
	m.store = newStore(positive(cfg.MaxHighlights, 256), cfg.Retention)
	m.ctx, m.cancel = context.WithCancel(context.Background())
	m.jobs = make(chan highlightJob, positive(cfg.QueueSize, defaultQueueSize))
	t.Cleanup(m.cancel)
	return m
}

func drainJobs(m *Module) []highlightJob {
	var jobs []highlightJob
	for {
		select {
		case job := <-m.jobs:
			jobs = append(jobs, job)
		default:
			return jobs
		}
	}
}

type clipCall struct {
	streamKey string
	duration  time.Duration
}

type rewindCall struct {
	streamKey string
	fromMS    int64
	toMS      int64
}

type fakeCapture struct {
	mu       sync.Mutex
	calls    []clipCall
	artifact core.CaptureArtifact
	err      error
}

func (f *fakeCapture) Snapshot(context.Context, string) (core.CaptureArtifact, error) {
	return core.CaptureArtifact{}, errors.New("snapshot not expected")
}

func (f *fakeCapture) Clip(_ context.Context, streamKey string, duration time.Duration) (core.CaptureArtifact, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, clipCall{streamKey: streamKey, duration: duration})
	if f.err != nil {
		return core.CaptureArtifact{}, f.err
	}
	return f.artifact, nil
}

type fakeRewind struct {
	mu       sync.Mutex
	calls    []rewindCall
	artifact core.CaptureArtifact
	err      error
}

func (f *fakeRewind) RewindClip(_ context.Context, streamKey string, fromMS, toMS int64) (core.CaptureArtifact, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, rewindCall{streamKey: streamKey, fromMS: fromMS, toMS: toMS})
	if f.err != nil {
		return core.CaptureArtifact{}, f.err
	}
	return f.artifact, nil
}

func analysisContext(streamKey string, events ...core.AnalysisEvent) *core.EventContext {
	return &core.EventContext{
		StreamKey: streamKey,
		Extra:     map[string]any{"events": events},
	}
}

func TestOnAnalysisTriggersRewindWindow(t *testing.T) {
	cfg := testConfig()
	cfg.Labels = []string{"fire"}
	cfg.AnalysisTypes = []string{"object"}
	m := newTestModule(t, cfg)

	ctx := analysisContext("live/demo",
		core.AnalysisEvent{Type: "object", Text: "smoke", StartMS: 1000, EndMS: 2000, Confidence: 0.4, Labels: []string{"smoke"}},
		core.AnalysisEvent{Type: "object", Text: "flames", StartMS: 10000, EndMS: 12000, Confidence: 0.9, Labels: []string{"Fire", "smoke"}},
		core.AnalysisEvent{Type: "object", Text: "flames low", StartMS: 30000, EndMS: 32000, Confidence: 0.5, Labels: []string{"fire"}},
	)
	if err := m.onAnalysis(ctx); err != nil {
		t.Fatal(err)
	}
	if m.triggered.Load() != 1 {
		t.Fatalf("triggered = %d", m.triggered.Load())
	}
	jobs := drainJobs(m)
	if len(jobs) != 1 {
		t.Fatalf("jobs = %+v", jobs)
	}
	job := jobs[0]
	if !job.rewind || job.streamKey != "live/demo" || job.fromMS != 5000 || job.toMS != 17000 || job.duration != 10*time.Second {
		t.Fatalf("job = %+v", job)
	}
	item, ok := m.store.get(job.id)
	if !ok || item.State != StatePending || item.Trigger != triggerAnalysis || item.EventType != "object" ||
		item.Label != "Fire" || item.Text != "flames" || item.Confidence != 0.9 ||
		item.WindowStartMS != 5000 || item.WindowEndMS != 17000 {
		t.Fatalf("highlight = %+v", item)
	}
}

func TestOnAnalysisUsesWindowFallbackAndClampsSpan(t *testing.T) {
	cfg := testConfig()
	cfg.PreRoll = 0
	cfg.PostRoll = 0
	cfg.MaxClip = 30 * time.Second
	cfg.Labels = []string{"person"}
	m := newTestModule(t, cfg)

	ctx := analysisContext("live/demo", core.AnalysisEvent{
		Type: "object", Text: "person", StartMS: 0, EndMS: 0, Confidence: 0.8, Labels: []string{"person"},
	})
	ctx.Extra["window"] = core.AnalysisWindow{StartMS: 1000, EndMS: 100000}
	if err := m.onAnalysis(ctx); err != nil {
		t.Fatal(err)
	}
	jobs := drainJobs(m)
	// max_clip keeps the start of the event window rather than its end.
	if len(jobs) != 1 || !jobs[0].rewind || jobs[0].fromMS != 1000 || jobs[0].toMS != 31000 {
		t.Fatalf("jobs = %+v", jobs)
	}
}

func TestOnAnalysisPreRollClampsAtZero(t *testing.T) {
	cfg := testConfig()
	cfg.PreRoll = 5 * time.Second
	cfg.PostRoll = 0
	m := newTestModule(t, cfg)
	if err := m.onAnalysis(analysisContext("live/demo", core.AnalysisEvent{
		Type: "object", StartMS: 1000, EndMS: 2000, Confidence: 0.9,
	})); err != nil {
		t.Fatal(err)
	}
	jobs := drainJobs(m)
	if len(jobs) != 1 || jobs[0].fromMS != 0 || jobs[0].toMS != 2000 {
		t.Fatalf("jobs = %+v", jobs)
	}
}

func TestOnAnalysisFiltersAndStreamPattern(t *testing.T) {
	cfg := testConfig()
	cfg.MinConfidence = 0.6
	cfg.AnalysisTypes = []string{"object"}
	cfg.Labels = []string{"fire"}
	cfg.StreamPattern = "live/*"
	m := newTestModule(t, cfg)

	cases := []*core.EventContext{
		analysisContext("other/demo", core.AnalysisEvent{Type: "object", StartMS: 0, EndMS: 1000, Confidence: 0.9, Labels: []string{"fire"}}),
		analysisContext("live/demo", core.AnalysisEvent{Type: "transcript", StartMS: 0, EndMS: 1000, Confidence: 0.9, Labels: []string{"fire"}}),
		analysisContext("live/demo", core.AnalysisEvent{Type: "object", StartMS: 0, EndMS: 1000, Confidence: 0.9, Labels: []string{"smoke"}}),
		analysisContext("live/demo", core.AnalysisEvent{Type: "object", StartMS: 0, EndMS: 1000, Confidence: 0.5, Labels: []string{"fire"}}),
		analysisContext("live/demo"),
		{StreamKey: "live/demo"},
		nil,
	}
	for i, ctx := range cases {
		if err := m.onAnalysis(ctx); err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
	}
	if got := drainJobs(m); len(got) != 0 {
		t.Fatalf("jobs = %+v", got)
	}
	if m.triggered.Load() != 0 || m.skipped.Load() != 1 {
		t.Fatalf("triggered = %d skipped = %d", m.triggered.Load(), m.skipped.Load())
	}
}

func TestOnModerationTriggerAndLiveFallback(t *testing.T) {
	cfg := testConfig()
	cfg.Labels = []string{"nsfw"}
	m := newTestModule(t, cfg)

	ctx := &core.EventContext{
		StreamKey: "live/demo",
		Extra: map[string]any{
			"event_type":      "object",
			"label":           "nsfw",
			"confidence":      0.85,
			"text":            "explicit frame",
			"window_start_ms": int64(20000),
			"window_end_ms":   int64(22000),
		},
	}
	if err := m.onModeration(ctx); err != nil {
		t.Fatal(err)
	}
	if err := m.onModeration(&core.EventContext{
		StreamKey: "live/demo",
		Extra: map[string]any{
			"event_type": "object",
			"label":      "nsfw",
			"confidence": 0.5,
		},
	}); err != nil {
		t.Fatal(err)
	}
	jobs := drainJobs(m)
	if len(jobs) != 2 {
		t.Fatalf("jobs = %+v", jobs)
	}
	if !jobs[0].rewind || jobs[0].fromMS != 15000 || jobs[0].toMS != 27000 {
		t.Fatalf("rewind job = %+v", jobs[0])
	}
	if jobs[1].rewind || jobs[1].fromMS != 0 || jobs[1].toMS != 0 || jobs[1].duration != 10*time.Second {
		t.Fatalf("live job = %+v", jobs[1])
	}
	item, _ := m.store.get(jobs[0].id)
	if item.Trigger != triggerModeration || item.Label != "nsfw" || item.Text != "explicit frame" || item.Confidence != 0.85 {
		t.Fatalf("highlight = %+v", item)
	}

	// Moderation hits that miss the label allow list are ignored.
	cfg2 := testConfig()
	cfg2.Labels = []string{"violence"}
	m2 := newTestModule(t, cfg2)
	if err := m2.onModeration(ctx); err != nil {
		t.Fatal(err)
	}
	if len(drainJobs(m2)) != 0 {
		t.Fatal("label mismatch should not trigger")
	}
}

func TestOnAlarmTrigger(t *testing.T) {
	cfg := testConfig()
	cfg.Labels = []string{"fire"}
	m := newTestModule(t, cfg)
	ctx := &core.EventContext{
		StreamKey: "live/demo",
		Extra:     map[string]any{"type": "fire", "device_id": "cam-01", "alarm_id": "a1"},
	}
	if err := m.onAlarm(ctx); err != nil {
		t.Fatal(err)
	}
	if err := m.onAlarm(&core.EventContext{
		StreamKey: "live/demo",
		Extra:     map[string]any{"type": "motion", "device_id": "cam-01"},
	}); err != nil {
		t.Fatal(err)
	}
	jobs := drainJobs(m)
	if len(jobs) != 1 || jobs[0].rewind || jobs[0].duration != 10*time.Second {
		t.Fatalf("jobs = %+v", jobs)
	}
	item, _ := m.store.get(jobs[0].id)
	if item.Trigger != triggerAlarm || item.EventType != "fire" || item.Label != "fire" || item.Text != "fire cam-01" {
		t.Fatalf("highlight = %+v", item)
	}
}

func TestTriggerEventsFilterAndDisabled(t *testing.T) {
	cfg := testConfig()
	cfg.Events = []string{"moderation"}
	m := newTestModule(t, cfg)
	if err := m.onAnalysis(analysisContext("live/demo", core.AnalysisEvent{Type: "object", StartMS: 0, EndMS: 1000, Confidence: 1})); err != nil {
		t.Fatal(err)
	}
	if err := m.onAlarm(&core.EventContext{StreamKey: "live/demo", Extra: map[string]any{"type": "fire"}}); err != nil {
		t.Fatal(err)
	}
	if len(drainJobs(m)) != 0 {
		t.Fatal("disabled trigger types should not enqueue")
	}

	cfg.Enabled = false
	disabled := newTestModule(t, cfg)
	if err := disabled.onModeration(&core.EventContext{StreamKey: "live/demo", Extra: map[string]any{"event_type": "object"}}); err != nil {
		t.Fatal(err)
	}
	if len(drainJobs(disabled)) != 0 {
		t.Fatal("disabled module should not enqueue")
	}

	// An empty event list enables every trigger type.
	cfg.Enabled = true
	cfg.Events = nil
	all := newTestModule(t, cfg)
	if err := all.onAlarm(&core.EventContext{StreamKey: "live/demo", Extra: map[string]any{"type": "fire"}}); err != nil {
		t.Fatal(err)
	}
	if len(drainJobs(all)) != 1 {
		t.Fatal("empty events should allow all triggers")
	}
}

func TestTriggerCooldown(t *testing.T) {
	cfg := testConfig()
	cfg.Cooldown = 30 * time.Second
	m := newTestModule(t, cfg)
	base := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	m.now = func() time.Time { return base }

	if err := m.onAlarm(&core.EventContext{StreamKey: "live/demo", Extra: map[string]any{"type": "fire"}}); err != nil {
		t.Fatal(err)
	}
	if err := m.onAlarm(&core.EventContext{StreamKey: "live/demo", Extra: map[string]any{"type": "fire"}}); err != nil {
		t.Fatal(err)
	}
	if err := m.onAlarm(&core.EventContext{StreamKey: "live/other", Extra: map[string]any{"type": "fire"}}); err != nil {
		t.Fatal(err)
	}
	if m.triggered.Load() != 2 || m.skipped.Load() != 1 {
		t.Fatalf("triggered = %d skipped = %d", m.triggered.Load(), m.skipped.Load())
	}
	m.now = func() time.Time { return base.Add(31 * time.Second) }
	if err := m.onAlarm(&core.EventContext{StreamKey: "live/demo", Extra: map[string]any{"type": "fire"}}); err != nil {
		t.Fatal(err)
	}
	if m.triggered.Load() != 3 {
		t.Fatalf("triggered after cooldown = %d", m.triggered.Load())
	}
}

func TestTriggerRewindDisabledRequestsLiveClip(t *testing.T) {
	cfg := testConfig()
	cfg.Rewind = false
	m := newTestModule(t, cfg)
	if err := m.onModeration(&core.EventContext{
		StreamKey: "live/demo",
		Extra:     map[string]any{"event_type": "object", "window_start_ms": int64(1000), "window_end_ms": int64(2000)},
	}); err != nil {
		t.Fatal(err)
	}
	jobs := drainJobs(m)
	if len(jobs) != 1 || jobs[0].rewind || jobs[0].duration != 10*time.Second {
		t.Fatalf("jobs = %+v", jobs)
	}
	item, _ := m.store.get(jobs[0].id)
	if item.WindowStartMS != 0 || item.WindowEndMS != 0 {
		t.Fatalf("live highlight should not record a window: %+v", item)
	}
}

func TestTriggerQueueFullFailsHighlight(t *testing.T) {
	cfg := testConfig()
	cfg.QueueSize = 1
	m := newTestModule(t, cfg)
	for i := 0; i < 2; i++ {
		if err := m.onAlarm(&core.EventContext{StreamKey: "live/demo", Extra: map[string]any{"type": "fire"}}); err != nil {
			t.Fatal(err)
		}
	}
	if m.triggered.Load() != 1 || m.dropped.Load() != 1 || m.failed.Load() != 1 {
		t.Fatalf("triggered = %d dropped = %d failed = %d", m.triggered.Load(), m.dropped.Load(), m.failed.Load())
	}
	items := m.store.list("live/demo", StateFailed, 10)
	if len(items) != 1 || items[0].Error != "highlight queue is full" || items[0].CompletedAt == nil {
		t.Fatalf("failed highlights = %+v", items)
	}
	st := m.status()
	if st.LastError != "highlight queue is full" {
		t.Fatalf("last error = %q", st.LastError)
	}
}

func TestRunJobRewindSuccess(t *testing.T) {
	cfg := testConfig()
	m := newTestModule(t, cfg)
	record, _ := m.store.create(Highlight{StreamKey: "live/demo", Trigger: triggerAnalysis})
	rewind := &fakeRewind{artifact: core.CaptureArtifact{
		ID: "cap_rw", ContentPath: "/captures/rw.mp4", SizeBytes: 2048, DurationMS: 12000,
	}}
	m.rewind = rewind
	m.capture = &fakeCapture{}

	m.runJob(highlightJob{id: record.ID, streamKey: "live/demo", rewind: true, fromMS: 5000, toMS: 17000, duration: 10 * time.Second})

	if len(rewind.calls) != 1 || rewind.calls[0] != (rewindCall{streamKey: "live/demo", fromMS: 5000, toMS: 17000}) {
		t.Fatalf("rewind calls = %+v", rewind.calls)
	}
	if got := m.capture.(*fakeCapture).calls; len(got) != 0 {
		t.Fatalf("live clip should not run after rewind success: %+v", got)
	}
	item, _ := m.store.get(record.ID)
	if item.State != StateReady || item.CaptureID != "cap_rw" || item.ContentPath != "/captures/rw.mp4" ||
		item.SizeBytes != 2048 || item.DurationMS != 12000 || item.CompletedAt == nil {
		t.Fatalf("highlight = %+v", item)
	}
	if m.ready.Load() != 1 || m.failed.Load() != 0 {
		t.Fatalf("ready = %d failed = %d", m.ready.Load(), m.failed.Load())
	}
}

func TestRunJobRewindUnavailableFallsBackToLive(t *testing.T) {
	cfg := testConfig()
	m := newTestModule(t, cfg)
	record, _ := m.store.create(Highlight{
		StreamKey: "live/demo", Trigger: triggerModeration, WindowStartMS: 0, WindowEndMS: 2000,
	})
	m.rewind = &fakeRewind{err: fmt.Errorf("%w: clip range is not retained in DVR", core.ErrRewindUnavailable)}
	live := &fakeCapture{artifact: core.CaptureArtifact{ID: "cap_live", ContentPath: "/captures/live.mp4", DurationMS: 10000}}
	m.capture = live

	m.runJob(highlightJob{id: record.ID, streamKey: "live/demo", rewind: true, fromMS: 0, toMS: 2000, duration: 10 * time.Second})

	if len(live.calls) != 1 || live.calls[0] != (clipCall{streamKey: "live/demo", duration: 10 * time.Second}) {
		t.Fatalf("live calls = %+v", live.calls)
	}
	item, _ := m.store.get(record.ID)
	if item.State != StateReady || item.CaptureID != "cap_live" || item.WindowStartMS != 0 || item.WindowEndMS != 0 {
		t.Fatalf("highlight = %+v", item)
	}
	if st := m.status(); st.LiveFallbacks != 1 {
		t.Fatalf("live fallbacks = %d", st.LiveFallbacks)
	}
}

func TestRunJobRewindErrorDoesNotFallBack(t *testing.T) {
	cfg := testConfig()
	m := newTestModule(t, cfg)
	record, _ := m.store.create(Highlight{StreamKey: "live/demo", Trigger: triggerAnalysis})
	m.rewind = &fakeRewind{err: errors.New(`stream "live/demo" is not enabled for capture`)}
	live := &fakeCapture{artifact: core.CaptureArtifact{ID: "cap_live"}}
	m.capture = live

	m.runJob(highlightJob{id: record.ID, streamKey: "live/demo", rewind: true, fromMS: 0, toMS: 2000, duration: 10 * time.Second})

	if len(live.calls) != 0 {
		t.Fatalf("a refused rewind must not record a live clip: %+v", live.calls)
	}
	item, _ := m.store.get(record.ID)
	if item.State != StateFailed || !strings.Contains(item.Error, "not enabled for capture") {
		t.Fatalf("highlight = %+v", item)
	}
	if st := m.status(); st.LiveFallbacks != 0 {
		t.Fatalf("live fallbacks = %d", st.LiveFallbacks)
	}
}

func TestRunJobRewindTimeoutDoesNotFallBack(t *testing.T) {
	cfg := testConfig()
	m := newTestModule(t, cfg)
	record, _ := m.store.create(Highlight{StreamKey: "live/demo", Trigger: triggerAnalysis})
	m.rewind = &expiringRewind{}
	live := &fakeCapture{artifact: core.CaptureArtifact{ID: "cap_live"}}
	m.capture = live
	m.cancel()

	m.runJob(highlightJob{id: record.ID, streamKey: "live/demo", rewind: true, fromMS: 0, toMS: 2000, duration: 10 * time.Second})

	if len(live.calls) != 0 {
		t.Fatalf("an expired job must not record a live clip: %+v", live.calls)
	}
	item, _ := m.store.get(record.ID)
	if item.State != StateFailed {
		t.Fatalf("highlight = %+v", item)
	}
}

// expiringRewind reports the rewind range as unavailable after the job
// context has already ended.
type expiringRewind struct{}

func (expiringRewind) RewindClip(ctx context.Context, _ string, _, _ int64) (core.CaptureArtifact, error) {
	<-ctx.Done()
	return core.CaptureArtifact{}, fmt.Errorf("%w: %w", core.ErrRewindUnavailable, ctx.Err())
}

func TestRunJobWaitsForRewindSettle(t *testing.T) {
	cfg := testConfig()
	m := newTestModule(t, cfg)
	base := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	m.now = func() time.Time { return base }
	m.store.now = m.now
	var waits []time.Duration
	m.sleep = func(_ context.Context, d time.Duration) bool {
		waits = append(waits, d)
		return true
	}
	rewind := &fakeRewind{artifact: core.CaptureArtifact{ID: "cap_rw", Truncated: true}}
	m.rewind = rewind
	record, _ := m.store.create(Highlight{StreamKey: "live/demo", Trigger: triggerAnalysis})

	m.runJob(highlightJob{
		id: record.ID, streamKey: "live/demo", rewind: true, fromMS: 0, toMS: 2000,
		notBefore: base.Add(13 * time.Second),
	})

	if len(waits) != 1 || waits[0] != 13*time.Second {
		t.Fatalf("waits = %v", waits)
	}
	item, _ := m.store.get(record.ID)
	if item.State != StateReady || !item.Truncated {
		t.Fatalf("highlight = %+v", item)
	}

	// Close during the wait fails the job without requesting a clip.
	m.sleep = func(context.Context, time.Duration) bool { return false }
	stopped, _ := m.store.create(Highlight{StreamKey: "live/demo", Trigger: triggerAnalysis})
	m.runJob(highlightJob{
		id: stopped.ID, streamKey: "live/demo", rewind: true, fromMS: 0, toMS: 2000,
		notBefore: base.Add(time.Second),
	})
	item, _ = m.store.get(stopped.ID)
	if item.State != StateFailed || item.Error != errDisabled.Error() || len(rewind.calls) != 1 {
		t.Fatalf("stopped highlight = %+v calls = %d", item, len(rewind.calls))
	}
}

func TestSleepContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	if !sleepContext(ctx, 0) || !sleepContext(ctx, time.Millisecond) {
		t.Fatal("sleep should complete on a live context")
	}
	cancel()
	if sleepContext(ctx, 0) || sleepContext(ctx, time.Hour) {
		t.Fatal("sleep should stop on a canceled context")
	}
}

func TestRunJobLiveClipAndFailures(t *testing.T) {
	cfg := testConfig()
	m := newTestModule(t, cfg)
	record, _ := m.store.create(Highlight{StreamKey: "live/demo", Trigger: triggerAlarm})
	live := &fakeCapture{artifact: core.CaptureArtifact{ID: "cap_1"}}
	m.capture = live
	m.runJob(highlightJob{id: record.ID, streamKey: "live/demo", duration: 10 * time.Second})
	if len(live.calls) != 1 || live.calls[0].duration != 10*time.Second {
		t.Fatalf("live calls = %+v", live.calls)
	}

	failed, _ := m.store.create(Highlight{StreamKey: "live/demo", Trigger: triggerAlarm})
	live.err = errors.New("capture queue is full")
	m.runJob(highlightJob{id: failed.ID, streamKey: "live/demo", duration: 10 * time.Second})
	item, _ := m.store.get(failed.ID)
	if item.State != StateFailed || item.Error != "capture queue is full" || item.CompletedAt == nil {
		t.Fatalf("failed highlight = %+v", item)
	}
	if m.failed.Load() != 1 {
		t.Fatalf("failed = %d", m.failed.Load())
	}

	// A rewind job without a rewind service falls back to the live path,
	// which fails with a clear error when capture is missing too.
	noCapture := newTestModule(t, cfg)
	orphan, _ := noCapture.store.create(Highlight{StreamKey: "live/demo", Trigger: triggerAnalysis})
	noCapture.runJob(highlightJob{id: orphan.ID, streamKey: "live/demo", rewind: true, fromMS: 0, toMS: 1000})
	item, _ = noCapture.store.get(orphan.ID)
	if item.State != StateFailed || item.Error != "capture module is not enabled" {
		t.Fatalf("no rewind service = %+v", item)
	}

	noLive, _ := noCapture.store.create(Highlight{StreamKey: "live/demo", Trigger: triggerAlarm})
	noCapture.runJob(highlightJob{id: noLive.ID, streamKey: "live/demo"})
	item, _ = noCapture.store.get(noLive.ID)
	if item.State != StateFailed || item.Error != "capture module is not enabled" {
		t.Fatalf("no capture service = %+v", item)
	}
}

func TestRunJobAfterDisableFails(t *testing.T) {
	cfg := testConfig()
	m := newTestModule(t, cfg)
	record, _ := m.store.create(Highlight{StreamKey: "live/demo", Trigger: triggerAlarm})
	disabled := cfg
	disabled.Enabled = false
	m.cfg.Store(&disabled)
	m.capture = &fakeCapture{}
	m.runJob(highlightJob{id: record.ID, streamKey: "live/demo"})
	item, _ := m.store.get(record.ID)
	if item.State != StateFailed || item.Error != errDisabled.Error() {
		t.Fatalf("highlight = %+v", item)
	}
}

func TestModuleInitRegistersRoutesAndHooks(t *testing.T) {
	cfg := testConfig()
	s := core.NewServer(&config.Config{Highlight: cfg})
	m := NewModule()
	s.RegisterModule(m)
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Shutdown() })

	wantRoutes := map[string]string{
		"GET /api/v1/highlights":                "streams:read",
		"GET /api/v1/highlights/status":         "server:read",
		"GET /api/v1/highlights/{highlight_id}": "streams:read",
	}
	handlers := s.APIHandlers()
	for pattern, permission := range wantRoutes {
		handler, ok := handlers[pattern]
		if !ok {
			t.Fatalf("route %s missing: %v", pattern, handlers)
		}
		permissioned, ok := handler.(core.APIPermissionHandler)
		if !ok || permissioned.APIPermission() != permission {
			t.Fatalf("route %s permission = %v", pattern, handler)
		}
	}

	hooks := m.Hooks()
	if len(hooks) != 3 {
		t.Fatalf("hooks = %+v", hooks)
	}
	events := map[core.EventType]bool{}
	for _, hook := range hooks {
		if hook.Mode != core.HookAsync || hook.Consumer != hookConsumer {
			t.Fatalf("hook = %+v", hook)
		}
		events[hook.Event] = true
	}
	for _, event := range []core.EventType{core.EventAnalysisResult, core.EventModeration, core.EventAlarmEnriched} {
		if !events[event] {
			t.Fatalf("hook for %v missing", event)
		}
	}
}

func TestHighlightEventEmittedToBus(t *testing.T) {
	cfg := testConfig()
	s := core.NewServer(&config.Config{Highlight: cfg})
	m := NewModule()
	s.RegisterModule(m)
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Shutdown() })

	received := make(chan *core.EventContext, 1)
	s.GetEventBus().Register(core.HookRegistration{
		Event:    core.EventHighlight,
		Mode:     core.HookAsync,
		Priority: 10,
		Consumer: "test-highlight",
		Handler: func(ctx *core.EventContext) error {
			received <- ctx
			return nil
		},
	})

	record, _ := m.store.create(Highlight{
		StreamKey: "live/demo", Trigger: triggerAnalysis, EventType: "object", Label: "fire",
	})
	m.rewind = &fakeRewind{artifact: core.CaptureArtifact{ID: "cap_9", ContentPath: "/captures/9.mp4"}}
	m.runJob(highlightJob{id: record.ID, streamKey: "live/demo", rewind: true, fromMS: 0, toMS: 1000})

	select {
	case ctx := <-received:
		if ctx.StreamKey != "live/demo" || ctx.Protocol != "highlight" {
			t.Fatalf("ctx = %+v", ctx)
		}
		if ctx.Extra["highlight_id"] != record.ID || ctx.Extra["trigger"] != triggerAnalysis ||
			ctx.Extra["state"] != StateReady || ctx.Extra["capture_id"] != "cap_9" ||
			ctx.Extra["content_path"] != "/captures/9.mp4" || ctx.Extra["label"] != "fire" ||
			ctx.Extra["event_type"] != "object" {
			t.Fatalf("extra = %+v", ctx.Extra)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("highlight event was not emitted")
	}
}

func TestPrepareReloadKeepsLifecycleFields(t *testing.T) {
	cfg := testConfig()
	next := cfg
	next.StreamPattern = "live/*"
	next.PreRoll = time.Second
	next.Retention = 2 * time.Hour
	next.Enabled = false
	next.Workers = 4
	next.QueueSize = 64
	next.MaxHighlights = 1024

	full := config.Config{Highlight: cfg}
	s := core.NewServer(&full)
	m := NewModule()
	if err := m.Init(s); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })

	updated := full
	updated.Highlight = next
	s.UpdateConfig(&updated)
	if err := m.OnReload(s); err != nil {
		t.Fatal(err)
	}
	applied := m.cfg.Load()
	if applied == nil {
		t.Fatal("config was not applied")
	}
	if applied.StreamPattern != "live/*" || applied.PreRoll != time.Second || applied.Retention != 2*time.Hour {
		t.Fatalf("applied = %+v", applied)
	}
	if !applied.Enabled || applied.Workers != cfg.Workers || applied.QueueSize != cfg.QueueSize || applied.MaxHighlights != cfg.MaxHighlights {
		t.Fatalf("lifecycle fields changed: %+v", applied)
	}
	if m.store.retention != 2*time.Hour {
		t.Fatalf("store retention = %v", m.store.retention)
	}
}

func TestCloseFailsQueuedHighlights(t *testing.T) {
	cfg := testConfig()
	cfg.Workers = 1
	m := NewModule()
	m.cfg.Store(&cfg)
	m.store = newStore(16, time.Hour)
	m.ctx, m.cancel = context.WithCancel(context.Background())
	m.jobs = make(chan highlightJob, 4)
	record, _ := m.store.create(Highlight{StreamKey: "live/demo", Trigger: triggerAlarm})
	m.jobs <- highlightJob{id: record.ID, streamKey: "live/demo"}

	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	item, _ := m.store.get(record.ID)
	if item.State != StateFailed || item.Error != errDisabled.Error() {
		t.Fatalf("queued highlight after close = %+v", item)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("second close = %v", err)
	}
}

func TestAPIListGetStatus(t *testing.T) {
	cfg := testConfig()
	m := newTestModule(t, cfg)
	a, _ := m.store.create(Highlight{StreamKey: "live/a", Trigger: triggerAnalysis, EventType: "object"})
	b, _ := m.store.create(Highlight{StreamKey: "live/b", Trigger: triggerModeration})
	m.store.update(b.ID, func(h *Highlight) { h.State = StateReady })

	w := performRequest(t, m.handleList, http.MethodGet, "/api/v1/highlights", "")
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status = %d headers=%v", w.Code, w.Header())
	}
	var list struct {
		Highlights []Highlight `json:"highlights"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Highlights) != 2 || list.Highlights[0].ID != b.ID || list.Highlights[1].ID != a.ID {
		t.Fatalf("list = %+v", list.Highlights)
	}

	w = performRequest(t, m.handleList, http.MethodGet, "/api/v1/highlights?stream_key=live/a&state=pending&limit=1", "")
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Highlights) != 1 || list.Highlights[0].ID != a.ID {
		t.Fatalf("filtered = %+v", list.Highlights)
	}

	for _, target := range []string{
		"/api/v1/highlights?state=done",
		"/api/v1/highlights?limit=0",
		"/api/v1/highlights?limit=abc",
	} {
		if w := performRequest(t, m.handleList, http.MethodGet, target, ""); w.Code != http.StatusBadRequest {
			t.Fatalf("%s status = %d", target, w.Code)
		}
	}

	w = performRequest(t, m.handleGet, http.MethodGet, "/api/v1/highlights/"+a.ID, "")
	if w.Code != http.StatusOK {
		t.Fatalf("get status = %d", w.Code)
	}
	var got Highlight
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.ID != a.ID || got.StreamKey != "live/a" {
		t.Fatalf("get = %+v", got)
	}
	if w := performRequest(t, m.handleGet, http.MethodGet, "/api/v1/highlights/hl_missing", ""); w.Code != http.StatusNotFound {
		t.Fatalf("missing get status = %d", w.Code)
	}

	w = performRequest(t, m.handleStatus, http.MethodGet, "/api/v1/highlights/status", "")
	var st Status
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.Enabled || st.StreamPattern != "*" || !st.Rewind || st.Workers != 1 || st.QueueSize != 8 ||
		st.Retained != 2 || st.Triggered != 0 || len(st.Events) != 3 {
		t.Fatalf("status = %+v", st)
	}
}

func TestAPIDisabledReturnsEmpty(t *testing.T) {
	cfg := testConfig()
	cfg.Enabled = false
	m := newTestModule(t, cfg)
	w := performRequest(t, m.handleList, http.MethodGet, "/api/v1/highlights", "")
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"highlights":[]}` {
		t.Fatalf("disabled list = %d %s", w.Code, w.Body.String())
	}
	if w := performRequest(t, m.handleGet, http.MethodGet, "/api/v1/highlights/hl_x", ""); w.Code != http.StatusNotFound {
		t.Fatalf("disabled get status = %d", w.Code)
	}
	w = performRequest(t, m.handleStatus, http.MethodGet, "/api/v1/highlights/status", "")
	var st Status
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Enabled {
		t.Fatalf("status = %+v", st)
	}
}

func performRequest(t *testing.T, handler http.HandlerFunc, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	if id := strings.TrimPrefix(target, "/api/v1/highlights/"); id != target && id != "" {
		if cut := strings.IndexByte(id, '?'); cut >= 0 {
			id = id[:cut]
		}
		if id != "status" {
			r.SetPathValue("highlight_id", id)
		}
	}
	w := httptest.NewRecorder()
	handler(w, r)
	return w
}

func TestTriggerMatchHelpers(t *testing.T) {
	if !triggerEnabled(nil, triggerAnalysis) || !triggerEnabled([]string{"Moderation"}, triggerModeration) {
		t.Fatal("triggerEnabled should treat empty as all and match case-insensitively")
	}
	if triggerEnabled([]string{"alarm"}, triggerAnalysis) {
		t.Fatal("triggerEnabled should reject unlisted types")
	}
	if !matchPattern("", "live/a") || !matchPattern("*", "live/a") || matchPattern("live/*", "other/a") {
		t.Fatal("matchPattern glob semantics changed")
	}
	if got := truncateUTF8("héllo", 2); got != "h" {
		t.Fatalf("truncateUTF8 = %q", got)
	}
	if got := truncateUTF8("short", 10); got != "short" {
		t.Fatalf("truncateUTF8 = %q", got)
	}
	if got := normalizeText("  a\r\nb\rc  "); got != "a\nb\nc" {
		t.Fatalf("normalizeText = %q", got)
	}
	if window, ok := analysisWindow(&core.AnalysisWindow{StartMS: 0, EndMS: 10}); !ok || window.EndMS != 10 {
		t.Fatalf("analysisWindow pointer = %+v %v", window, ok)
	}
	if _, ok := analysisWindow(core.AnalysisWindow{StartMS: 10, EndMS: 10}); ok {
		t.Fatal("empty window should not match")
	}
	if got := intValue(map[string]any{"v": float64(42)}, "v"); got != 42 {
		t.Fatalf("intValue = %d", got)
	}
	if got := floatValue(map[string]any{"v": int(7)}, "v"); got != 7 {
		t.Fatalf("floatValue = %v", got)
	}
	if got := stringValue(map[string]any{"v": []byte("raw")}, "v"); got != "raw" {
		t.Fatalf("stringValue = %q", got)
	}
}

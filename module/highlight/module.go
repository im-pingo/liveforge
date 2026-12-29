package highlight

import (
	"context"
	"errors"
	"log/slog"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

const (
	apiPrefix        = "/api/v1/highlights"
	hookConsumer     = "highlight"
	defaultListLimit = 50
	maxListLimit     = 200
	defaultQueueSize = 16
	defaultTimeout   = 2 * time.Minute
)

var (
	errDisabled  = errors.New("highlight is disabled")
	errQueueFull = errors.New("highlight queue is full")
)

// Module turns analysis, moderation, and enriched alarm events into capture
// clips. It never decodes media or runs a model: triggers come from external
// backends and the clip itself is produced by the capture module. Events that
// carry a media window request a DVR rewind clip and fall back to a live clip
// when the DVR does not retain the range.
type Module struct {
	server *core.Server
	cfg    atomic.Pointer[config.HighlightConfig]
	store  *store

	// Test overrides; nil resolves the module from the server at call time.
	capture core.CaptureService
	rewind  core.CaptureRewindService

	ctx     context.Context
	cancel  context.CancelFunc
	jobs    chan highlightJob
	workers sync.WaitGroup
	closing atomic.Bool
	// lifecycleMu orders job admission against Close.
	lifecycleMu sync.RWMutex

	cooldownMu sync.Mutex
	cooldown   map[string]time.Time

	triggered  atomic.Uint64
	ready      atomic.Uint64
	failed     atomic.Uint64
	dropped    atomic.Uint64
	skipped    atomic.Uint64
	fallbacks  atomic.Uint64
	activeJobs atomic.Int64
	lastError  atomic.Value

	now func() time.Time
	// sleep waits for d or until ctx ends and reports whether the wait
	// completed; tests override it.
	sleep func(ctx context.Context, d time.Duration) bool
}

// Status is the bounded operator view of the highlight module.
type Status struct {
	Enabled       bool     `json:"enabled"`
	StreamPattern string   `json:"stream_pattern"`
	Events        []string `json:"events"`
	Rewind        bool     `json:"rewind"`
	Workers       int      `json:"workers"`
	QueueSize     int      `json:"queue_size"`
	QueueDepth    int      `json:"queue_depth"`
	ActiveJobs    int64    `json:"active_jobs"`
	Retained      int      `json:"retained"`
	Triggered     uint64   `json:"triggered"`
	Ready         uint64   `json:"ready"`
	Failed        uint64   `json:"failed"`
	Dropped       uint64   `json:"dropped"`
	Skipped       uint64   `json:"skipped"`
	LiveFallbacks uint64   `json:"live_fallbacks"`
	LastError     string   `json:"last_error,omitempty"`
}

// highlightJob is one queued clip request. Rewind jobs carry a media DTS
// range and the wall-clock time before which the DVR cannot have indexed the
// end of that range; live jobs carry a duration.
type highlightJob struct {
	id        string
	streamKey string
	rewind    bool
	fromMS    int64
	toMS      int64
	notBefore time.Time
	duration  time.Duration
}

// NewModule creates a new highlight module.
func NewModule() *Module {
	m := &Module{
		cooldown: make(map[string]time.Time),
		now:      time.Now,
		sleep:    sleepContext,
	}
	m.lastError.Store("")
	return m
}

// Name returns the module name.
func (m *Module) Name() string { return "highlight" }

// Init stores highlight policy, binds the store, and starts the clip workers
// and management endpoints.
func (m *Module) Init(s *core.Server) error {
	m.server = s
	cfg := s.Config().Highlight
	m.cfg.Store(&cfg)
	m.store = newStore(positive(cfg.MaxHighlights, 256), cfg.Retention)
	m.ctx, m.cancel = context.WithCancel(context.Background())
	m.jobs = make(chan highlightJob, positive(cfg.QueueSize, defaultQueueSize))
	registerAPI(s, m)
	workers := positive(cfg.Workers, 1)
	for i := 0; i < workers; i++ {
		m.workers.Add(1)
		go m.worker()
	}
	slog.Info("enabled", "module", "highlight", "pattern", cfg.StreamPattern,
		"events", cfg.Events, "rewind", cfg.Rewind, "workers", workers, "queue", cap(m.jobs))
	return nil
}

// Hooks returns the async trigger hooks. Disabled or unmatched events are
// ignored by the handlers.
func (m *Module) Hooks() []core.HookRegistration {
	return []core.HookRegistration{
		{
			Event:    core.EventAnalysisResult,
			Mode:     core.HookAsync,
			Priority: 60,
			Consumer: hookConsumer,
			Handler:  m.onAnalysis,
		},
		{
			Event:    core.EventModeration,
			Mode:     core.HookAsync,
			Priority: 60,
			Consumer: hookConsumer,
			Handler:  m.onModeration,
		},
		{
			Event:    core.EventAlarmEnriched,
			Mode:     core.HookAsync,
			Priority: 60,
			Consumer: hookConsumer,
			Handler:  m.onAlarm,
		},
	}
}

// PrepareReload validates candidate policy. Enabled state, worker pool bounds,
// and the store capacity are process lifecycle settings and stay at their Init
// values; every other field applies to new triggers.
func (m *Module) PrepareReload(s *core.Server) (func(), error) {
	cfg := s.Config().Highlight
	if current := m.cfg.Load(); current != nil {
		cfg.Enabled = current.Enabled
		cfg.Workers = current.Workers
		cfg.QueueSize = current.QueueSize
		cfg.MaxHighlights = current.MaxHighlights
	}
	return func() {
		m.cfg.Store(&cfg)
		if m.store != nil {
			m.store.setRetention(cfg.Retention)
		}
	}, nil
}

// OnReload applies hot highlight policy to new triggers.
func (m *Module) OnReload(s *core.Server) error {
	commit, err := m.PrepareReload(s)
	if err != nil {
		return err
	}
	commit()
	return nil
}

// Close stops workers and fails queued highlights. An in-flight clip observes
// the canceled module context and is recorded as failed.
func (m *Module) Close() error {
	m.lifecycleMu.Lock()
	alreadyClosing := m.closing.Swap(true)
	m.lifecycleMu.Unlock()
	if alreadyClosing {
		return nil
	}
	if m.cancel != nil {
		m.cancel()
	}
	if m.jobs != nil {
		for {
			select {
			case job := <-m.jobs:
				if job.id != "" {
					m.finish(job.id, core.CaptureArtifact{}, errDisabled)
				}
			default:
				m.workers.Wait()
				return nil
			}
		}
	}
	m.workers.Wait()
	return nil
}

func (m *Module) worker() {
	defer m.workers.Done()
	for {
		select {
		case <-m.ctx.Done():
			return
		case job, ok := <-m.jobs:
			if !ok || job.id == "" {
				return
			}
			m.activeJobs.Add(1)
			m.runJob(job)
			m.activeJobs.Add(-1)
		}
	}
}

// runJob requests the clip through the capture module and records the result.
// A rewind job first waits until the DVR can have indexed its window. It falls
// back to a live clip only when the capture module reports the window as not
// retained (core.ErrRewindUnavailable) or cannot serve rewinds at all; every
// other rewind failure fails the highlight.
func (m *Module) runJob(job highlightJob) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled {
		m.finish(job.id, core.CaptureArtifact{}, errDisabled)
		return
	}
	if !job.notBefore.IsZero() {
		if !m.sleep(m.ctx, job.notBefore.Sub(m.now())) {
			m.finish(job.id, core.CaptureArtifact{}, errDisabled)
			return
		}
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	ctx, cancel := context.WithTimeout(m.ctx, timeout)
	defer cancel()

	if job.rewind {
		if service := m.rewindService(); service != nil {
			artifact, err := service.RewindClip(ctx, job.streamKey, job.fromMS, job.toMS)
			if err == nil || !errors.Is(err, core.ErrRewindUnavailable) || ctx.Err() != nil {
				m.finish(job.id, artifact, err)
				return
			}
			slog.Debug("rewind window unavailable; recording live clip", "module", "highlight",
				"id", job.id, "stream", job.streamKey, "error", err)
		}
		m.fallbacks.Add(1)
		// The live clip does not cover the requested window.
		m.store.update(job.id, func(h *Highlight) {
			h.WindowStartMS = 0
			h.WindowEndMS = 0
		})
	}
	service := m.captureService()
	if service == nil {
		m.finish(job.id, core.CaptureArtifact{}, errors.New("capture module is not enabled"))
		return
	}
	artifact, err := service.Clip(ctx, job.streamKey, job.duration)
	m.finish(job.id, artifact, err)
}

// sleepContext waits for d or until ctx ends and reports whether the full
// wait completed.
func sleepContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// finish records the terminal state of one highlight and emits the highlight
// event consumed by webhooks and the unified timeline.
func (m *Module) finish(id string, artifact core.CaptureArtifact, err error) {
	if m.store == nil {
		return
	}
	now := m.now().UTC()
	var (
		updated Highlight
		ok      bool
	)
	if err != nil {
		m.failed.Add(1)
		message := truncateUTF8(err.Error(), maxErrorBytes)
		m.setLastError(message)
		updated, ok = m.store.update(id, func(h *Highlight) {
			h.State = StateFailed
			h.Error = message
			h.CompletedAt = &now
		})
	} else {
		m.ready.Add(1)
		updated, ok = m.store.update(id, func(h *Highlight) {
			h.State = StateReady
			h.CaptureID = artifact.ID
			h.ContentPath = artifact.ContentPath
			h.SizeBytes = artifact.SizeBytes
			h.DurationMS = artifact.DurationMS
			h.Truncated = artifact.Truncated
			h.CompletedAt = &now
		})
	}
	if !ok {
		return
	}
	m.emit(updated)
}

func (m *Module) emit(h Highlight) {
	if m.server == nil {
		return
	}
	extra := map[string]any{
		"highlight_id": h.ID,
		"trigger":      h.Trigger,
		"state":        h.State,
	}
	if h.EventType != "" {
		extra["event_type"] = h.EventType
	}
	if h.Label != "" {
		extra["label"] = h.Label
	}
	if h.CaptureID != "" {
		extra["capture_id"] = h.CaptureID
	}
	if h.ContentPath != "" {
		extra["content_path"] = h.ContentPath
	}
	if h.Truncated {
		extra["truncated"] = true
	}
	if h.Error != "" {
		extra["error"] = h.Error
	}
	if err := m.server.GetEventBus().EmitAsync(core.EventHighlight, &core.EventContext{
		StreamKey: h.StreamKey,
		Protocol:  "highlight",
		Extra:     extra,
	}); err != nil {
		m.setLastError("emit highlight: " + err.Error())
		slog.Warn("highlight event admission failed", "module", "highlight", "id", h.ID, "error", err)
	}
}

func (m *Module) captureService() core.CaptureService {
	if m.capture != nil {
		return m.capture
	}
	if m.server == nil {
		return nil
	}
	service, _ := m.server.ModuleByName("capture").(core.CaptureService)
	return service
}

func (m *Module) rewindService() core.CaptureRewindService {
	if m.rewind != nil {
		return m.rewind
	}
	if m.server == nil {
		return nil
	}
	service, _ := m.server.ModuleByName("capture").(core.CaptureRewindService)
	return service
}

func (m *Module) setLastError(message string) {
	if len(message) > 512 {
		message = message[:512]
	}
	m.lastError.Store(message)
}

func (m *Module) status() Status {
	cfg := m.cfg.Load()
	st := Status{
		ActiveJobs: m.activeJobs.Load(),
		Triggered:  m.triggered.Load(),
		Ready:      m.ready.Load(),
		Failed:     m.failed.Load(),
		Dropped:    m.dropped.Load(),
		Skipped:    m.skipped.Load(),

		LiveFallbacks: m.fallbacks.Load(),
	}
	if cfg != nil {
		st.Enabled = cfg.Enabled
		st.StreamPattern = cfg.StreamPattern
		st.Events = append([]string(nil), cfg.Events...)
		st.Rewind = cfg.Rewind
		st.Workers = cfg.Workers
	}
	if m.jobs != nil {
		st.QueueSize = cap(m.jobs)
		st.QueueDepth = len(m.jobs)
	}
	if m.store != nil {
		st.Retained = m.store.count()
	}
	if value, ok := m.lastError.Load().(string); ok {
		st.LastError = value
	}
	return st
}

// matchPattern applies the same complete-key glob semantics as capture,
// record, DVR, analyze, and moderation.
func matchPattern(pattern, key string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" || pattern == "*" {
		return true
	}
	matched, err := path.Match(pattern, key)
	return err == nil && matched
}

func positive(value, fallback int) int {
	if value > 0 {
		return value
	}
	return fallback
}

var (
	_ core.Reloadable     = (*Module)(nil)
	_ core.ReloadPreparer = (*Module)(nil)
)

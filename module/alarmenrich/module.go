package alarmenrich

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

const (
	apiPrefix           = "/api/v1/alarm-enrich"
	hookConsumer        = "alarm-enrich"
	analysisEventsExtra = "events"
	maxTrackedStreams   = 1024
)

// Module correlates GB28181 alarms with live device streams, captures a
// snapshot (and optionally a clip) through the capture module, attaches
// recent analysis events, and emits EventAlarmEnriched for notify/webhooks.
type Module struct {
	server *core.Server
	cfg    atomic.Pointer[config.AlarmEnrichConfig]

	// Test overrides; nil resolves the module from the server at call time.
	resolver  core.AlarmStreamResolver
	capture   core.CaptureService
	broadcast core.VoiceBroadcastService

	ctx     context.Context
	cancel  context.CancelFunc
	jobs    chan alarmJob
	workers sync.WaitGroup
	closing atomic.Bool

	recentMu sync.Mutex
	recent   map[string][]core.AnalysisEvent

	broadcastMu   sync.Mutex
	broadcastLast map[string]time.Time

	alarms           atomic.Uint64
	enriched         atomic.Uint64
	dropped          atomic.Uint64
	unresolved       atomic.Uint64
	failed           atomic.Uint64
	broadcasts       atomic.Uint64
	broadcastSkipped atomic.Uint64
	broadcastFailed  atomic.Uint64
	lastError        atomic.Value
}

type alarmJob struct {
	extra map[string]any
}

// Status is the bounded operator view of alarm enrichment.
type Status struct {
	Enabled       bool   `json:"enabled"`
	StreamPattern string `json:"stream_pattern"`
	Snapshot      bool   `json:"snapshot"`
	Clip          bool   `json:"clip"`
	Workers       int    `json:"workers"`
	QueueSize     int    `json:"queue_size"`
	QueueDepth    int    `json:"queue_depth"`
	RecentStreams int    `json:"recent_streams"`
	Alarms        uint64 `json:"alarms"`
	Enriched      uint64 `json:"enriched"`
	Dropped       uint64 `json:"dropped"`
	Unresolved    uint64 `json:"unresolved"`
	Failed        uint64 `json:"failed"`
	// Voice broadcast counters: alarm announcements played on device speakers.
	BroadcastEnabled bool   `json:"broadcast_enabled"`
	Broadcasts       uint64 `json:"broadcasts"`
	BroadcastSkipped uint64 `json:"broadcast_skipped"`
	BroadcastFailed  uint64 `json:"broadcast_failed"`
	LastError        string `json:"last_error,omitempty"`
}

// NewModule creates a new alarm enrichment module.
func NewModule() *Module {
	m := &Module{}
	m.lastError.Store("")
	return m
}

// Name returns the module name.
func (m *Module) Name() string { return "alarm-enrich" }

// Init binds the module to the server and starts its bounded workers.
func (m *Module) Init(s *core.Server) error {
	m.server = s
	cfg := s.Config().AlarmEnrich
	m.cfg.Store(&cfg)
	workers := cfg.Workers
	if workers < 1 {
		workers = 1
	}
	queueSize := cfg.QueueSize
	if queueSize < 1 {
		queueSize = 8
	}
	m.ctx, m.cancel = context.WithCancel(context.Background())
	m.jobs = make(chan alarmJob, queueSize)
	m.recent = make(map[string][]core.AnalysisEvent)
	m.broadcastLast = make(map[string]time.Time)
	for i := 0; i < workers; i++ {
		m.workers.Add(1)
		go m.worker()
	}
	s.RegisterAPIHandler("GET "+apiPrefix+"/status",
		core.WithAPIPermission("server:read", http.HandlerFunc(m.handleStatus)))
	slog.Info("enabled", "module", "alarm-enrich", "pattern", cfg.StreamPattern,
		"snapshot", cfg.Snapshot, "clip", cfg.Clip, "workers", workers, "queue", queueSize)
	return nil
}

// Hooks returns the alarm and analysis-context hooks.
func (m *Module) Hooks() []core.HookRegistration {
	return []core.HookRegistration{
		{
			Event:    core.EventAlarm,
			Mode:     core.HookAsync,
			Priority: 70,
			Consumer: hookConsumer,
			Handler:  m.onAlarm,
		},
		{
			Event:    core.EventAnalysisResult,
			Mode:     core.HookAsync,
			Priority: 70,
			Consumer: hookConsumer + "-context",
			Handler:  m.onAnalysisResult,
		},
	}
}

// PrepareReload validates the candidate configuration before it is committed.
func (m *Module) PrepareReload(s *core.Server) (func(), error) {
	cfg := s.Config().AlarmEnrich
	return func() { m.cfg.Store(&cfg) }, nil
}

// OnReload applies hot alarm enrichment fields.
func (m *Module) OnReload(s *core.Server) error {
	commit, err := m.PrepareReload(s)
	if err != nil {
		return err
	}
	commit()
	return nil
}

// Close stops accepting jobs and waits for in-flight workers.
func (m *Module) Close() error {
	if m.closing.Swap(true) {
		return nil
	}
	if m.cancel != nil {
		m.cancel()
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
		case job := <-m.jobs:
			if m.closing.Load() {
				return
			}
			m.runJob(job)
		}
	}
}

func (m *Module) onAlarm(ctx *core.EventContext) error {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled {
		return nil
	}
	m.alarms.Add(1)
	job := alarmJob{extra: copyExtra(ctx.Extra)}
	select {
	case m.jobs <- job:
	case <-m.ctx.Done():
	default:
		m.dropped.Add(1)
		m.setLastError("alarm enrichment queue is full")
	}
	return nil
}

func (m *Module) onAnalysisResult(ctx *core.EventContext) error {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled || cfg.MaxRecentEvents <= 0 {
		return nil
	}
	events, ok := ctx.Extra[analysisEventsExtra].([]core.AnalysisEvent)
	if !ok || len(events) == 0 || strings.TrimSpace(ctx.StreamKey) == "" {
		return nil
	}
	copied := make([]core.AnalysisEvent, 0, len(events))
	for _, event := range events {
		copied = append(copied, copyAnalysisEvent(event))
	}
	m.recentMu.Lock()
	defer m.recentMu.Unlock()
	if _, exists := m.recent[ctx.StreamKey]; !exists && len(m.recent) >= maxTrackedStreams {
		for key := range m.recent {
			delete(m.recent, key)
			break
		}
	}
	list := append(m.recent[ctx.StreamKey], copied...)
	if len(list) > cfg.MaxRecentEvents {
		list = list[len(list)-cfg.MaxRecentEvents:]
	}
	m.recent[ctx.StreamKey] = append([]core.AnalysisEvent(nil), list...)
	return nil
}

func (m *Module) runJob(job alarmJob) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled {
		return
	}
	deviceID := stringValue(job.extra, "device_id")
	streamKey, ok := m.resolveStream(cfg, deviceID)
	if !ok {
		m.unresolved.Add(1)
		return
	}

	ctx, cancel := context.WithTimeout(m.ctx, cfg.Timeout)
	defer cancel()
	extra := copyExtra(job.extra)
	if cfg.Snapshot {
		if service := m.captureService(); service != nil {
			artifact, err := service.Snapshot(ctx, streamKey)
			extra["snapshot"] = artifact
			if err != nil {
				extra["snapshot_error"] = err.Error()
				m.setLastError("snapshot: " + err.Error())
			}
		} else {
			extra["snapshot_error"] = "capture module is not enabled"
		}
	}
	if cfg.Clip {
		if service := m.captureService(); service != nil {
			artifact, err := service.Clip(ctx, streamKey, cfg.ClipDuration)
			extra["clip"] = artifact
			if err != nil {
				extra["clip_error"] = err.Error()
				m.setLastError("clip: " + err.Error())
			}
		} else {
			extra["clip_error"] = "capture module is not enabled"
		}
	}
	if events := m.recentEvents(streamKey); len(events) > 0 {
		extra["recent_events"] = events
	}
	if cfg.Broadcast.Enabled {
		m.broadcastAlarm(cfg, streamKey, deviceID, extra)
	}

	// Count the enrichment before publishing the event: subscribers receive the
	// event asynchronously and may read status immediately, so the counter must
	// already reflect this enrichment when they observe the event.
	m.enriched.Add(1)
	if err := m.server.GetEventBus().EmitAsync(core.EventAlarmEnriched, &core.EventContext{
		StreamKey: streamKey,
		Protocol:  "alarm-enrich",
		Extra:     extra,
	}); err != nil {
		m.enriched.Add(^uint64(0))
		m.failed.Add(1)
		m.setLastError("emit alarm enriched: " + err.Error())
		slog.Warn("alarm enrichment event admission failed", "module", "alarm-enrich",
			"stream", streamKey, "error", err)
		return
	}
}

func (m *Module) resolveStream(cfg *config.AlarmEnrichConfig, deviceID string) (string, bool) {
	resolver := m.alarmResolver()
	if resolver == nil || strings.TrimSpace(deviceID) == "" {
		return "", false
	}
	for _, key := range resolver.StreamKeysForDevice(deviceID) {
		if !matchStreamPattern(cfg.StreamPattern, key) {
			continue
		}
		if stream, ok := m.server.StreamHub().Find(key); ok && stream.State() != core.StreamStateDestroying {
			return key, true
		}
	}
	return "", false
}

func (m *Module) alarmResolver() core.AlarmStreamResolver {
	if m.resolver != nil {
		return m.resolver
	}
	if m.server == nil {
		return nil
	}
	resolver, _ := m.server.ModuleByName("gb28181").(core.AlarmStreamResolver)
	return resolver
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

func (m *Module) broadcastService() core.VoiceBroadcastService {
	if m.broadcast != nil {
		return m.broadcast
	}
	if m.server == nil {
		return nil
	}
	service, _ := m.server.ModuleByName("gb28181").(core.VoiceBroadcastService)
	return service
}

// broadcastAlarm renders cfg.Broadcast.Text and plays it through the GB28181
// voice broadcast service. Per-stream cooldown limits repeated announcements.
func (m *Module) broadcastAlarm(cfg *config.AlarmEnrichConfig, streamKey, deviceID string, extra map[string]any) {
	service := m.broadcastService()
	if service == nil {
		m.broadcastSkipped.Add(1)
		extra["broadcast_error"] = "voice broadcast service is not available"
		return
	}
	text := strings.TrimSpace(renderBroadcastText(cfg.Broadcast.Text, extra, streamKey))
	if text == "" {
		m.broadcastSkipped.Add(1)
		return
	}
	if !m.broadcastCooldownAllow(cfg.Broadcast.Cooldown, streamKey) {
		m.broadcastSkipped.Add(1)
		return
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(m.ctx, timeout)
	defer cancel()
	result, err := service.Broadcast(ctx, core.VoiceBroadcastRequest{
		StreamKey: streamKey,
		DeviceID:  deviceID,
		Text:      text,
	})
	if err != nil {
		m.broadcastFailed.Add(1)
		extra["broadcast_error"] = err.Error()
		m.setLastError("broadcast: " + err.Error())
		return
	}
	extra["broadcast"] = result
	m.broadcasts.Add(1)
}

// broadcastCooldownAllow records an attempt for streamKey and reports whether
// the cooldown window has passed.
func (m *Module) broadcastCooldownAllow(cooldown time.Duration, streamKey string) bool {
	if cooldown <= 0 {
		return true
	}
	now := time.Now()
	m.broadcastMu.Lock()
	defer m.broadcastMu.Unlock()
	if m.broadcastLast == nil {
		m.broadcastLast = make(map[string]time.Time)
	}
	if last, ok := m.broadcastLast[streamKey]; ok && now.Sub(last) < cooldown {
		return false
	}
	if len(m.broadcastLast) >= maxTrackedStreams {
		for key, last := range m.broadcastLast {
			if now.Sub(last) >= cooldown {
				delete(m.broadcastLast, key)
			}
		}
		if len(m.broadcastLast) >= maxTrackedStreams {
			var oldestKey string
			var oldest time.Time
			for key, last := range m.broadcastLast {
				if oldestKey == "" || last.Before(oldest) {
					oldestKey, oldest = key, last
				}
			}
			delete(m.broadcastLast, oldestKey)
		}
	}
	m.broadcastLast[streamKey] = now
	return true
}

// renderBroadcastText replaces alarm placeholders such as {type} or
// {alarm_id} with alarm context fields.
func renderBroadcastText(template string, extra map[string]any, streamKey string) string {
	if template == "" {
		return ""
	}
	values := map[string]string{
		"alarm_id":   extraText(extra, "alarm_id"),
		"device_id":  extraText(extra, "device_id"),
		"priority":   extraText(extra, "priority"),
		"method":     extraText(extra, "method"),
		"type":       extraText(extra, "type"),
		"alarm_time": extraText(extra, "alarm_time"),
		"stream_key": streamKey,
	}
	pairs := make([]string, 0, len(values)*2)
	for key, value := range values {
		pairs = append(pairs, "{"+key+"}", value)
	}
	return strings.NewReplacer(pairs...).Replace(template)
}

func extraText(extra map[string]any, key string) string {
	value, ok := extra[key]
	if !ok || value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return strings.TrimSpace(text)
	}
	return fmt.Sprint(value)
}

func (m *Module) recentEvents(streamKey string) []core.AnalysisEvent {
	m.recentMu.Lock()
	defer m.recentMu.Unlock()
	events := m.recent[streamKey]
	if len(events) == 0 {
		return nil
	}
	return append([]core.AnalysisEvent(nil), events...)
}

func (m *Module) status() Status {
	cfg := m.cfg.Load()
	st := Status{}
	if cfg != nil {
		st.Enabled = cfg.Enabled
		st.StreamPattern = cfg.StreamPattern
		st.Snapshot = cfg.Snapshot
		st.Clip = cfg.Clip
		st.Workers = cfg.Workers
		st.QueueSize = cfg.QueueSize
	}
	if m.jobs != nil {
		st.QueueDepth = len(m.jobs)
	}
	m.recentMu.Lock()
	st.RecentStreams = len(m.recent)
	m.recentMu.Unlock()
	st.Alarms = m.alarms.Load()
	st.Enriched = m.enriched.Load()
	st.Dropped = m.dropped.Load()
	st.Unresolved = m.unresolved.Load()
	st.Failed = m.failed.Load()
	st.Broadcasts = m.broadcasts.Load()
	st.BroadcastSkipped = m.broadcastSkipped.Load()
	st.BroadcastFailed = m.broadcastFailed.Load()
	if cfg != nil {
		st.BroadcastEnabled = cfg.Broadcast.Enabled
	}
	if value, ok := m.lastError.Load().(string); ok {
		st.LastError = value
	}
	return st
}

func (m *Module) handleStatus(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(m.status())
}

func (m *Module) setLastError(message string) {
	if len(message) > 512 {
		message = message[:512]
	}
	m.lastError.Store(message)
}

func copyExtra(extra map[string]any) map[string]any {
	out := make(map[string]any, len(extra))
	for key, value := range extra {
		out[key] = value
	}
	return out
}

func stringValue(extra map[string]any, key string) string {
	value, _ := extra[key].(string)
	return strings.TrimSpace(value)
}

func copyAnalysisEvent(event core.AnalysisEvent) core.AnalysisEvent {
	out := event
	out.Labels = append([]string(nil), event.Labels...)
	if event.Data != nil {
		out.Data = make(map[string]any, len(event.Data))
		for key, value := range event.Data {
			out.Data[key] = value
		}
	}
	return out
}

// matchStreamPattern reports whether a stream key matches the configured
// glob pattern.
func matchStreamPattern(pattern, streamKey string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" || pattern == "*" {
		return true
	}
	matched, err := path.Match(pattern, streamKey)
	return err == nil && matched
}

var (
	_ core.Reloadable     = (*Module)(nil)
	_ core.ReloadPreparer = (*Module)(nil)
)

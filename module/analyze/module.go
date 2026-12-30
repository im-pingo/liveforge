package analyze

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/internal/genai"
)

// Module implements the optional out-of-process media analysis pipeline. It
// taps encoded frames from matching streams and posts bounded jobs to an
// external HTTP backend. It never decodes media or runs a model in-process.
type Module struct {
	server  *core.Server
	cfg     atomic.Pointer[config.AnalyzeConfig]
	client  *http.Client
	command commandFunc
	metrics *analyzeMetrics

	ctx    context.Context
	cancel context.CancelFunc

	mu       sync.Mutex
	sessions map[string]*session // keyed by session id
	closing  bool
	wg       sync.WaitGroup

	cooldownMu sync.Mutex
	cooldowns  map[string]time.Time

	jobs    chan *job
	workers sync.WaitGroup

	jobsSent            atomic.Uint64
	jobsFailed          atomic.Uint64
	jobsDropped         atomic.Uint64
	clusterSkips        atomic.Uint64
	quotaRejects        atomic.Uint64
	consentSkips        atomic.Uint64
	eventsSent          atomic.Uint64
	overwrites          atomic.Uint64
	decodeErrors        atomic.Uint64
	vadSkips            atomic.Uint64
	triggerStarted      atomic.Uint64
	triggerSkipped      atomic.Uint64
	sessionLimitRejects atomic.Uint64

	streamWindowsSent    atomic.Uint64
	streamWindowsDropped atomic.Uint64
	streamReconnects     atomic.Uint64
	streamEvents         atomic.Uint64

	lastError atomic.Value
}

// Status is the bounded operator view of the analysis pipeline.
type Status struct {
	Enabled              bool     `json:"enabled"`
	Mode                 string   `json:"mode"`
	Endpoint             string   `json:"endpoint,omitempty"`
	StreamPattern        string   `json:"stream_pattern"`
	Backends             []string `json:"backends,omitempty"`
	TriggersEnabled      bool     `json:"triggers_enabled"`
	ActiveStreams        int      `json:"active_streams"`
	ActiveSessions       int      `json:"active_sessions"`
	StreamSessions       int      `json:"stream_sessions"`
	JobsSent             uint64   `json:"jobs_sent"`
	JobsFailed           uint64   `json:"jobs_failed"`
	JobsDropped          uint64   `json:"jobs_dropped"`
	ClusterSkips         uint64   `json:"cluster_skips"`
	QuotaRejects         uint64   `json:"quota_rejects"`
	ConsentSkips         uint64   `json:"consent_skips"`
	SessionLimitRejects  uint64   `json:"session_limit_rejects"`
	TriggerStarted       uint64   `json:"trigger_started"`
	TriggerSkipped       uint64   `json:"trigger_skipped"`
	EventsEmitted        uint64   `json:"events_emitted"`
	ReaderOverwrites     uint64   `json:"reader_overwrites"`
	DecodeErrors         uint64   `json:"decode_errors"`
	VADSkips             uint64   `json:"vad_skips"`
	StreamWindowsSent    uint64   `json:"stream_windows_sent"`
	StreamWindowsDropped uint64   `json:"stream_windows_dropped"`
	StreamReconnects     uint64   `json:"stream_reconnects"`
	StreamEvents         uint64   `json:"stream_events"`
	LastError            string   `json:"last_error,omitempty"`
}

// NewModule creates a new analysis module.
func NewModule() *Module {
	ctx, cancel := context.WithCancel(context.Background())
	m := &Module{
		sessions:  make(map[string]*session),
		cooldowns: make(map[string]time.Time),
		command:   exec.CommandContext,
		metrics:   newAnalyzeMetrics(),
		ctx:       ctx,
		cancel:    cancel,
		client: &http.Client{
			// The backend URL is trusted configuration. Do not forward encoded
			// media to a redirect target chosen by the response.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
	m.lastError.Store("")
	return m
}

// Name returns the module name.
func (m *Module) Name() string { return "analyze" }

// Init starts the bounded worker pool and status endpoint.
func (m *Module) Init(s *core.Server) error {
	m.server = s
	cfg := s.Config().Analyze
	m.cfg.Store(&cfg)
	m.jobs = make(chan *job, cfg.QueueSize)
	for i := 0; i < cfg.Workers; i++ {
		m.workers.Add(1)
		go m.worker()
	}
	s.RegisterAPIHandler("GET /api/v1/analyze/status", http.HandlerFunc(m.handleStatus))
	s.RegisterAPIHandler("POST /api/v1/analyze/sessions",
		core.WithAPIPermission("analyze:write", http.HandlerFunc(m.handleStartSession)))
	s.RegisterAPIHandler("DELETE /api/v1/analyze/sessions/{session_id}",
		core.WithAPIPermission("analyze:write", http.HandlerFunc(m.handleStopSession)))
	s.RegisterAPIHandler("GET /api/v1/analyze/sessions",
		core.WithAPIPermission("server:read", http.HandlerFunc(m.handleListSessions)))
	slog.Info("enabled", "module", "analyze", "endpoint", redactEndpoint(cfg.Endpoint),
		"pattern", cfg.StreamPattern, "interval", cfg.Interval, "workers", cfg.Workers)
	return nil
}

// Hooks returns async publish lifecycle hooks.
func (m *Module) Hooks() []core.HookRegistration {
	return []core.HookRegistration{
		{
			Event:    core.EventPublish,
			Mode:     core.HookAsync,
			Priority: 50,
			Consumer: "analyze",
			Handler:  m.onPublish,
		},
		{
			Event:    core.EventPublishStop,
			Mode:     core.HookAsync,
			Priority: 50,
			Consumer: "analyze",
			Handler:  m.onPublishStop,
		},
		{
			Event:    core.EventAlarm,
			Mode:     core.HookAsync,
			Priority: 60,
			Consumer: "analyze-trigger-alarm",
			Handler:  m.onAlarmTrigger,
		},
		{
			Event:    core.EventModeration,
			Mode:     core.HookAsync,
			Priority: 60,
			Consumer: "analyze-trigger-moderation",
			Handler:  m.onModerationTrigger,
		},
	}
}

// PrepareReload validates and constructs candidate analysis policy before any
// module is mutated. The commit is an atomic pointer swap.
func (m *Module) PrepareReload(s *core.Server) (func(), error) {
	cfg := s.Config().Analyze
	return func() { m.cfg.Store(&cfg) }, nil
}

// OnReload applies analysis policy changes for new sessions and jobs. Active
// sessions retain their creation policy.
func (m *Module) OnReload(s *core.Server) error {
	commit, err := m.PrepareReload(s)
	if err != nil {
		return err
	}
	commit()
	return nil
}

// Close stops sessions, cancels in-flight backend requests, and waits for the
// worker pool. Pending queued jobs are dropped on shutdown.
func (m *Module) Close() error {
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return nil
	}
	m.closing = true
	sessions := make([]*session, 0, len(m.sessions))
	for _, sess := range m.sessions {
		sessions = append(sessions, sess)
	}
	m.mu.Unlock()

	for _, sess := range sessions {
		sess.stop()
	}
	for _, sess := range sessions {
		sess.wait()
	}
	m.wg.Wait()
	m.cancel()
	m.workers.Wait()
	return nil
}

func (m *Module) onPublish(ctx *core.EventContext) error {
	key := ctx.StreamKey
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled {
		return nil
	}
	if cfg.ClusterDedup && ctx.Extra != nil {
		if relay, ok := ctx.Extra["cluster_relay"].(bool); ok && relay {
			m.clusterSkips.Add(1)
			return nil
		}
	}
	var matched []config.ResolvedAnalyzeBackend
	for _, backend := range config.ResolveAnalyzeBackends(*cfg) {
		if matchPattern(backend.Config.StreamPattern, key) {
			matched = append(matched, backend)
		}
	}
	if len(matched) == 0 {
		return nil
	}
	stream, ok := m.server.StreamHub().Find(key)
	if !ok {
		return nil
	}

	publisherID := ctx.PublisherID
	if publisherID == "" {
		if pub := stream.Publisher(); pub != nil {
			publisherID = pub.ID()
		}
	}
	if publisherID == "" {
		return nil
	}
	if !m.consentAllowed(key, core.ConsentAnalyze) {
		m.consentSkips.Add(1)
		return nil
	}
	for _, backend := range matched {
		if !m.ensurePublishSession(stream, key, publisherID, ctx.PublisherGeneration, backend) {
			return nil
		}
	}
	return nil
}

// ensurePublishSession keeps one automatic session per stream and backend for
// the current publisher. It reports whether the caller may continue with the
// remaining backends.
func (m *Module) ensurePublishSession(stream *core.Stream, key, publisherID string, generation uint64, backend config.ResolvedAnalyzeBackend) bool {
	for {
		if pub := stream.Publisher(); pub != nil && pub.ID() != publisherID {
			return false
		}
		m.mu.Lock()
		if m.closing {
			m.mu.Unlock()
			return false
		}
		var existing *session
		for _, sess := range m.sessions {
			if sess.key == key && sess.backend == backend.Name && sess.trigger == "publish" {
				existing = sess
				break
			}
		}
		if existing != nil {
			if existing.publisherID == publisherID {
				m.mu.Unlock()
				return true
			}
			existing.stop()
			m.mu.Unlock()
			existing.wait()
			continue
		}
		cfg := m.cfg.Load()
		if cfg == nil {
			m.mu.Unlock()
			return false
		}
		if m.sessionsForStreamLocked(key) >= cfg.EffectiveMaxSessionsPerStream() {
			m.sessionLimitRejects.Add(1)
			m.mu.Unlock()
			slog.Warn("analysis session limit reached", "module", "analyze", "stream", key, "backend", backend.Name)
			return false
		}
		sess, err := newSession(m, stream, key, publisherID, generation, backend.Config, sessionOptions{
			backend: backend.Name,
			trigger: "publish",
		})
		if err != nil {
			m.mu.Unlock()
			slog.Warn("analysis session policy rejected", "module", "analyze", "stream", key, "backend", backend.Name, "error", err)
			return false
		}
		if err := m.admitSessionLocked(sess); err != nil {
			m.mu.Unlock()
			slog.Warn("analysis session rejected by quota", "module", "analyze", "stream", key, "error", err)
			return false
		}
		m.mu.Unlock()
		return true
	}
}

func (m *Module) sessionsForStreamLocked(key string) int {
	count := 0
	for _, sess := range m.sessions {
		if sess.key == key {
			count++
		}
	}
	return count
}

// admitSessionLocked acquires quota, registers the session, and starts its
// goroutine. The caller must hold m.mu.
func (m *Module) admitSessionLocked(sess *session) error {
	if quota := m.quotaService(); quota != nil {
		if err := quota.AcquireAnalyzeSession(sess.key, sess.id); err != nil {
			m.quotaRejects.Add(1)
			sess.cancel()
			return err
		}
	}
	sess.onDone = func() {
		m.releaseSessionQuota(sess)
		m.mu.Lock()
		if m.sessions[sess.id] == sess {
			delete(m.sessions, sess.id)
		}
		m.mu.Unlock()
	}
	m.sessions[sess.id] = sess
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		sess.run()
	}()
	return nil
}

func (m *Module) onPublishStop(ctx *core.EventContext) error {
	m.mu.Lock()
	var stopped []*session
	for _, sess := range m.sessions {
		if sess.key != ctx.StreamKey {
			continue
		}
		if ctx.PublisherID != "" && sess.publisherID != "" && sess.publisherID != ctx.PublisherID {
			continue
		}
		sess.stop()
		stopped = append(stopped, sess)
	}
	m.mu.Unlock()

	if len(stopped) == 0 {
		return nil
	}
	deadline := time.Now().Add(m.drainTimeout())
	for _, sess := range stopped {
		if sess.waitUntil(deadline) {
			slog.Info("stopped analysis session", "module", "analyze", "stream", ctx.StreamKey, "session", sess.id)
		}
	}
	return nil
}

func (m *Module) enqueue(j *job) bool {
	if j == nil || !j.hasMedia() || m.ctx.Err() != nil {
		return false
	}
	select {
	case m.jobs <- j:
		return true
	default:
		m.jobsDropped.Add(1)
		slog.Warn("analysis queue full; dropping job", "module", "analyze", "stream", j.StreamKey)
		return false
	}
}

func (m *Module) worker() {
	defer m.workers.Done()
	for {
		select {
		case <-m.ctx.Done():
			return
		case j, ok := <-m.jobs:
			if !ok {
				return
			}
			m.process(j)
		}
	}
}

func (m *Module) process(j *job) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled {
		return
	}
	backendCfg := *cfg
	if j.endpoint != "" {
		backendCfg.Endpoint = j.endpoint
	}
	if j.headers != nil {
		backendCfg.Headers = j.headers
	}
	timeout := backendCfg.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(m.ctx, timeout)
	defer cancel()

	started := time.Now()
	events, usage, hasUsage, err := postJob(ctx, m.client, backendCfg, j)
	elapsed := time.Since(started)
	m.observeRoundtrip(modeJobs, j.Backend, elapsed, err)
	if err != nil {
		genai.ObserveOperation(operationAnalyze, elapsed, genai.Usage{}, err)
		m.jobsFailed.Add(1)
		m.setLastError(err.Error())
		slog.Warn("analysis job failed", "module", "analyze", "stream", j.StreamKey, "job", j.JobID, "error", err)
		return
	}
	if !hasUsage {
		usage = genai.Usage{}
	}
	genai.ObserveOperation(operationAnalyze, elapsed, usage, nil)
	m.jobsSent.Add(1)
	if len(events) == 0 {
		return
	}
	m.eventsSent.Add(uint64(len(events)))

	extra := map[string]any{
		"job_id": j.JobID,
		"window": core.AnalysisWindow{StartMS: j.Window.StartMS, EndMS: j.Window.EndMS},
		"events": events,
	}
	if j.SessionID != "" {
		extra["session_id"] = j.SessionID
	}
	if j.Backend != "" {
		extra["backend"] = j.Backend
	}
	if err := m.server.GetEventBus().EmitAsync(core.EventAnalysisResult, &core.EventContext{
		StreamKey:           j.StreamKey,
		StreamInstanceID:    j.StreamInstanceID,
		PublisherGeneration: j.PublisherGeneration,
		PublisherID:         j.PublisherID,
		Protocol:            "analyze",
		Extra:               extra,
	}); err != nil {
		m.setLastError("emit analysis result: " + err.Error())
		slog.Warn("analysis result admission failed", "module", "analyze", "stream", j.StreamKey, "job", j.JobID, "error", err)
	}
}

func (m *Module) drainTimeout() time.Duration {
	cfg := m.cfg.Load()
	if cfg == nil {
		return 10 * time.Second
	}
	timeout := cfg.Timeout + time.Second
	if timeout > 30*time.Second {
		timeout = 30 * time.Second
	}
	return timeout
}

func (m *Module) setLastError(message string) {
	m.lastError.Store(truncateRunes(message, 512))
}

func (m *Module) status() Status {
	cfg := m.cfg.Load()
	st := Status{}
	if cfg != nil {
		st.Enabled = cfg.Enabled
		st.Mode = sessionMode(*cfg)
		st.Endpoint = redactEndpoint(cfg.Endpoint)
		st.StreamPattern = cfg.StreamPattern
		st.TriggersEnabled = cfg.Triggers.Enabled
		for _, backend := range config.ResolveAnalyzeBackends(*cfg) {
			st.Backends = append(st.Backends, backend.Name)
		}
	}
	m.mu.Lock()
	st.ActiveSessions = len(m.sessions)
	streams := make(map[string]struct{}, len(m.sessions))
	for _, sess := range m.sessions {
		streams[sess.key] = struct{}{}
		if sessionMode(sess.cfg) == "stream" {
			st.StreamSessions++
		}
	}
	st.ActiveStreams = len(streams)
	m.mu.Unlock()
	st.JobsSent = m.jobsSent.Load()
	st.JobsFailed = m.jobsFailed.Load()
	st.JobsDropped = m.jobsDropped.Load()
	st.ClusterSkips = m.clusterSkips.Load()
	st.QuotaRejects = m.quotaRejects.Load()
	st.ConsentSkips = m.consentSkips.Load()
	st.SessionLimitRejects = m.sessionLimitRejects.Load()
	st.TriggerStarted = m.triggerStarted.Load()
	st.TriggerSkipped = m.triggerSkipped.Load()
	st.EventsEmitted = m.eventsSent.Load()
	st.ReaderOverwrites = m.overwrites.Load()
	st.DecodeErrors = m.decodeErrors.Load()
	st.VADSkips = m.vadSkips.Load()
	st.StreamWindowsSent = m.streamWindowsSent.Load()
	st.StreamWindowsDropped = m.streamWindowsDropped.Load()
	st.StreamReconnects = m.streamReconnects.Load()
	st.StreamEvents = m.streamEvents.Load()
	if value, ok := m.lastError.Load().(string); ok {
		st.LastError = value
	}
	return st
}

func (m *Module) handleStatus(w http.ResponseWriter, _ *http.Request) {
	writeAnalyzeJSON(w, http.StatusOK, m.status())
}

type sessionRequest struct {
	StreamKey   string `json:"stream_key"`
	Backend     string `json:"backend,omitempty"`
	IntervalMS  int64  `json:"interval_ms,omitempty"`
	Video       *bool  `json:"video,omitempty"`
	Audio       *bool  `json:"audio,omitempty"`
	Sampling    string `json:"sampling,omitempty"`
	Format      string `json:"format,omitempty"`
	AudioFormat string `json:"audio_format,omitempty"`
	VAD         *bool  `json:"vad,omitempty"`
	DurationMS  int64  `json:"duration_ms,omitempty"`
}

var errModuleClosing = errors.New("module is shutting down")

func (m *Module) handleStartSession(w http.ResponseWriter, r *http.Request) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled {
		writeAnalyzeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "analyze is disabled"})
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	var request sessionRequest
	if err := decoder.Decode(&request); err != nil {
		writeAnalyzeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid analysis session request"})
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeAnalyzeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid analysis session request"})
		return
	}
	sess, err := m.StartAnalyzeSession(r.Context(), core.AnalyzeSessionRequest{
		StreamKey:   request.StreamKey,
		Backend:     request.Backend,
		IntervalMS:  request.IntervalMS,
		Video:       request.Video,
		Audio:       request.Audio,
		Sampling:    request.Sampling,
		Format:      request.Format,
		AudioFormat: request.AudioFormat,
		VAD:         request.VAD,
		DurationMS:  request.DurationMS,
	})
	if err != nil {
		writeAnalyzeJSON(w, analyzeHTTPStatus(err), map[string]string{"error": err.Error()})
		return
	}
	writeAnalyzeJSON(w, http.StatusCreated, map[string]any{"session": sess})
}

func (m *Module) startManualSession(stream *core.Stream, key, publisherID string, generation uint64, cfg config.AnalyzeConfig) (*session, error) {
	return m.startSession(stream, key, publisherID, generation, cfg, sessionOptions{
		backend: config.DefaultAnalyzeBackend,
		trigger: "manual",
		manual:  true,
	})
}

func (m *Module) startSession(stream *core.Stream, key, publisherID string, generation uint64, cfg config.AnalyzeConfig, opts sessionOptions) (*session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closing {
		return nil, errModuleClosing
	}
	current := m.cfg.Load()
	if current != nil && m.sessionsForStreamLocked(key) >= current.EffectiveMaxSessionsPerStream() {
		m.sessionLimitRejects.Add(1)
		return nil, errSessionLimit
	}
	sess, err := newSession(m, stream, key, publisherID, generation, cfg, opts)
	if err != nil {
		return nil, err
	}
	if err := m.admitSessionLocked(sess); err != nil {
		return nil, err
	}
	return sess, nil
}

func (m *Module) handleStopSession(w http.ResponseWriter, r *http.Request) {
	sessionID := strings.TrimSpace(r.PathValue("session_id"))
	if err := m.StopAnalyzeSession(sessionID); err != nil {
		writeAnalyzeJSON(w, analyzeHTTPStatus(err), map[string]string{"error": err.Error()})
		return
	}
	writeAnalyzeJSON(w, http.StatusOK, map[string]any{"stopped": true, "session_id": sessionID})
}

func (m *Module) handleListSessions(w http.ResponseWriter, _ *http.Request) {
	writeAnalyzeJSON(w, http.StatusOK, map[string]any{"sessions": m.AnalyzeSessions()})
}

func writeAnalyzeJSON(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}

// redactEndpoint keeps scheme, host, and path for operators while removing
// userinfo, query strings, and fragments that may carry credentials.
func redactEndpoint(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String()
}

// quotaService resolves the optional tenant quota module.
// consentService returns the privacy module's consent service when loaded.
func (m *Module) consentService() core.ConsentService {
	if m.server == nil {
		return nil
	}
	module := m.server.ModuleByName("privacy")
	if module == nil {
		return nil
	}
	service, _ := module.(core.ConsentService)
	return service
}

// consentAllowed preserves the pre-privacy behavior when the module is off.
func (m *Module) consentAllowed(streamKey string, purpose core.ConsentPurpose) bool {
	service := m.consentService()
	return service == nil || service.ConsentAllowed(streamKey, purpose)
}

func (m *Module) quotaService() core.QuotaService {
	if m == nil || m.server == nil {
		return nil
	}
	service, _ := m.server.ModuleByName("quota").(core.QuotaService)
	return service
}

// releaseSessionQuota returns the session slot and reports the media bytes
// consumed to every registered usage recorder (quota rolling windows and
// billing meters).
func (m *Module) releaseSessionQuota(sess *session) {
	if sess == nil {
		return
	}
	if quota := m.quotaService(); quota != nil {
		quota.ReleaseAnalyzeSession(sess.id)
	}
	if bytes := sess.mediaBytes.Load(); bytes > 0 {
		m.server.RecordAnalyzeBytes(sess.key, int64(bytes)) // #nosec G115 -- media bytes sum non-negative frame payload sizes.
	}
}

var (
	_ core.Reloadable     = (*Module)(nil)
	_ core.ReloadPreparer = (*Module)(nil)
)

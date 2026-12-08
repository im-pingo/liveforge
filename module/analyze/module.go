package analyze

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

// Module implements the optional out-of-process media analysis pipeline. It
// taps encoded frames from matching streams and posts bounded jobs to an
// external HTTP backend. It never decodes media or runs a model in-process.
type Module struct {
	server *core.Server
	cfg    atomic.Pointer[config.AnalyzeConfig]
	client *http.Client

	ctx    context.Context
	cancel context.CancelFunc

	mu       sync.Mutex
	sessions map[string]*session
	closing  bool
	wg       sync.WaitGroup

	jobs    chan *job
	workers sync.WaitGroup

	jobsSent    atomic.Uint64
	jobsFailed  atomic.Uint64
	jobsDropped atomic.Uint64
	eventsSent  atomic.Uint64
	overwrites  atomic.Uint64
	lastError   atomic.Value
}

// Status is the bounded operator view of the analysis pipeline.
type Status struct {
	Enabled          bool   `json:"enabled"`
	Endpoint         string `json:"endpoint,omitempty"`
	StreamPattern    string `json:"stream_pattern"`
	ActiveStreams    int    `json:"active_streams"`
	JobsSent         uint64 `json:"jobs_sent"`
	JobsFailed       uint64 `json:"jobs_failed"`
	JobsDropped      uint64 `json:"jobs_dropped"`
	EventsEmitted    uint64 `json:"events_emitted"`
	ReaderOverwrites uint64 `json:"reader_overwrites"`
	LastError        string `json:"last_error,omitempty"`
}

// NewModule creates a new analysis module.
func NewModule() *Module {
	ctx, cancel := context.WithCancel(context.Background())
	m := &Module{
		sessions: make(map[string]*session),
		ctx:      ctx,
		cancel:   cancel,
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
	if cfg == nil || !cfg.Enabled || !matchPattern(cfg.StreamPattern, key) {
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

	for {
		if pub := stream.Publisher(); pub != nil && publisherID != "" && pub.ID() != publisherID {
			return nil
		}
		m.mu.Lock()
		if m.closing {
			m.mu.Unlock()
			return nil
		}
		if existing := m.sessions[key]; existing != nil {
			if existing.publisherID == publisherID {
				m.mu.Unlock()
				return nil
			}
			existing.stop()
			m.mu.Unlock()
			existing.wait()
			continue
		}

		sess := newSession(m, stream, key, publisherID, ctx.PublisherGeneration, *cfg)
		sess.onDone = func() {
			m.mu.Lock()
			if m.sessions[key] == sess {
				delete(m.sessions, key)
			}
			m.mu.Unlock()
		}
		m.sessions[key] = sess
		m.wg.Add(1)
		m.mu.Unlock()
		go func() {
			defer m.wg.Done()
			sess.run()
		}()
		return nil
	}
}

func (m *Module) onPublishStop(ctx *core.EventContext) error {
	m.mu.Lock()
	sess := m.sessions[ctx.StreamKey]
	if sess != nil && ctx.PublisherID != "" && sess.publisherID != "" && sess.publisherID != ctx.PublisherID {
		sess = nil
	}
	if sess != nil {
		sess.stop()
	}
	m.mu.Unlock()

	if sess != nil {
		if sess.waitUntil(time.Now().Add(m.drainTimeout())) {
			slog.Info("stopped analysis session", "module", "analyze", "stream", ctx.StreamKey)
		}
	}
	return nil
}

func (m *Module) enqueue(j *job) {
	if j == nil || !j.hasMedia() || m.ctx.Err() != nil {
		return
	}
	select {
	case m.jobs <- j:
	default:
		m.jobsDropped.Add(1)
		slog.Warn("analysis queue full; dropping job", "module", "analyze", "stream", j.StreamKey)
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
	ctx, cancel := context.WithTimeout(m.ctx, cfg.Timeout)
	defer cancel()

	events, err := postJob(ctx, m.client, *cfg, j)
	if err != nil {
		m.jobsFailed.Add(1)
		m.setLastError(err.Error())
		slog.Warn("analysis job failed", "module", "analyze", "stream", j.StreamKey, "job", j.JobID, "error", err)
		return
	}
	m.jobsSent.Add(1)
	if len(events) == 0 {
		return
	}
	m.eventsSent.Add(uint64(len(events)))

	if err := m.server.GetEventBus().EmitAsync(core.EventAnalysisResult, &core.EventContext{
		StreamKey:           j.StreamKey,
		StreamInstanceID:    j.StreamInstanceID,
		PublisherGeneration: j.PublisherGeneration,
		PublisherID:         j.PublisherID,
		Protocol:            "analyze",
		Extra: map[string]any{
			"job_id": j.JobID,
			"window": j.Window,
			"events": events,
		},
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
		st.Endpoint = redactEndpoint(cfg.Endpoint)
		st.StreamPattern = cfg.StreamPattern
	}
	m.mu.Lock()
	st.ActiveStreams = len(m.sessions)
	m.mu.Unlock()
	st.JobsSent = m.jobsSent.Load()
	st.JobsFailed = m.jobsFailed.Load()
	st.JobsDropped = m.jobsDropped.Load()
	st.EventsEmitted = m.eventsSent.Load()
	st.ReaderOverwrites = m.overwrites.Load()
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

var (
	_ core.Reloadable     = (*Module)(nil)
	_ core.ReloadPreparer = (*Module)(nil)
)

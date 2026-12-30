package transcript

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/internal/docstore"
)

const (
	apiPrefix           = "/api/v1/transcripts"
	hookConsumer        = "transcript"
	analysisEventsExtra = "events"
	maxSegmentDuration  = 10 * time.Minute
	maxIDBytes          = 128
	maxLanguageBytes    = 32
	maxSpeakerBytes     = 64
	defaultQueryLimit   = 200
	maxQueryLimit       = 1000
	defaultSearchLimit  = 50
	maxSearchLimit      = 200
	maxSearchBytes      = 256
)

var errDisabled = errors.New("transcripts are disabled")

// Module turns analysis results and direct ingest requests into a bounded
// rolling transcript. It stores text only and never decodes media.
type Module struct {
	server *core.Server
	cfg    atomic.Pointer[config.TranscriptConfig]
	store  *store

	accepted     atomic.Uint64
	dropped      atomic.Uint64
	redacted     atomic.Uint64
	consentDrops atomic.Uint64

	// docs is the optional durable transcript store, set once in Init.
	docs        docstore.Store
	persistCfg  config.PersistConfig
	persistMu   sync.Mutex
	restored    int
	expired     atomic.Uint64
	lastPersist atomic.Value
	sweepCancel context.CancelFunc
	sweepDone   chan struct{}
}

// Status is the bounded operator view of the transcript store.
type Status struct {
	Enabled       bool          `json:"enabled"`
	StreamPattern string        `json:"stream_pattern"`
	FromAnalysis  bool          `json:"from_analysis"`
	Streams       int           `json:"streams"`
	Segments      int           `json:"segments"`
	Insights      int           `json:"insights"`
	Accepted      uint64        `json:"accepted"`
	Dropped       uint64        `json:"dropped"`
	Redacted      uint64        `json:"redacted"`
	ConsentDrops  uint64        `json:"consent_drops"`
	Persist       PersistStatus `json:"persist"`
}

// NewModule creates a new transcript module.
func NewModule() *Module {
	m := &Module{store: newStore()}
	m.lastPersist.Store("")
	return m
}

// Name returns the module name.
func (m *Module) Name() string { return "transcript" }

// Init binds the module to the server and publishes its endpoints.
func (m *Module) Init(s *core.Server) error {
	m.server = s
	cfg := s.Config().Transcript
	m.cfg.Store(&cfg)
	m.store = newStore()
	if cfg.Enabled && cfg.Persist.Enabled {
		if err := m.openPersist(s, cfg.Persist); err != nil {
			return err
		}
	}
	s.RegisterAPIHandler("POST "+apiPrefix+"/{stream_key...}",
		core.WithAPIPermission("transcripts:write", http.HandlerFunc(m.handleIngest)))
	s.RegisterAPIHandler("DELETE "+apiPrefix+"/{stream_key...}",
		core.WithAPIPermission("transcripts:write", http.HandlerFunc(m.handleClear)))
	s.RegisterAPIHandler("DELETE "+apiPrefix,
		core.WithAPIPermission("transcripts:write", http.HandlerFunc(m.handleEraseAll)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/status",
		core.WithAPIPermission("server:read", http.HandlerFunc(m.handleStatus)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/export",
		core.WithAPIPermission("transcripts:write", http.HandlerFunc(m.handleExport)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/search",
		core.WithAPIPermission("streams:read", http.HandlerFunc(m.handleSearch)))
	s.RegisterAPIHandler("PUT "+apiPrefix+"/insights/{stream_key...}",
		core.WithAPIPermission("transcripts:write", http.HandlerFunc(m.handlePutInsight)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/insights/{stream_key...}",
		core.WithAPIPermission("streams:read", http.HandlerFunc(m.handleGetInsight)))
	s.RegisterAPIHandler("DELETE "+apiPrefix+"/insights/{stream_key...}",
		core.WithAPIPermission("transcripts:write", http.HandlerFunc(m.handleDeleteInsight)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/{stream_key...}",
		core.WithAPIPermission("streams:read", http.HandlerFunc(m.handleQuery)))
	slog.Info("enabled", "module", "transcript", "pattern", cfg.StreamPattern,
		"from_analysis", cfg.FromAnalysis, "max_segments", cfg.MaxSegments,
		"max_streams", cfg.MaxStreams, "retention", cfg.Retention,
		"persist", m.persistCfg.Enabled, "backend", m.persistStatus().Backend, "restored", m.restored)
	return nil
}

// Hooks returns the async analysis-result hook.
func (m *Module) Hooks() []core.HookRegistration {
	return []core.HookRegistration{
		{
			Event:    core.EventAnalysisResult,
			Mode:     core.HookAsync,
			Priority: 65,
			Consumer: hookConsumer,
			Handler:  m.onAnalysisResult,
		},
	}
}

// PrepareReload validates and constructs the candidate configuration before
// any state is mutated. The commit swaps the atomic configuration pointer.
func (m *Module) PrepareReload(s *core.Server) (func(), error) {
	cfg := s.Config().Transcript
	return func() { m.cfg.Store(&cfg) }, nil
}

// OnReload applies transcript configuration changes.
func (m *Module) OnReload(s *core.Server) error {
	commit, err := m.PrepareReload(s)
	if err != nil {
		return err
	}
	commit()
	return nil
}

// Close stops the retention sweeper and releases the durable transcript store.
func (m *Module) Close() error {
	if m.sweepCancel != nil {
		m.sweepCancel()
		<-m.sweepDone
		m.sweepCancel = nil
		m.sweepDone = nil
	}
	if m.docs != nil {
		return m.docs.Close()
	}
	return nil
}

// Transcript implements core.TranscriptReader for the management plane.
func (m *Module) Transcript(streamKey string, sinceMS, untilMS int64, query string, limit int) (core.TranscriptResult, error) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled {
		return core.TranscriptResult{}, errDisabled
	}
	streamKey = strings.TrimSpace(streamKey)
	if streamKey == "" {
		return core.TranscriptResult{}, errors.New("stream key must not be empty")
	}
	if sinceMS < 0 || untilMS < 0 || (untilMS > 0 && untilMS <= sinceMS) {
		return core.TranscriptResult{}, errors.New("invalid time window")
	}
	if limit <= 0 {
		limit = defaultQueryLimit
	}
	if limit > maxQueryLimit {
		limit = maxQueryLimit
	}
	if cfg.MaxSegments > 0 && limit > cfg.MaxSegments {
		limit = cfg.MaxSegments
	}
	result := m.store.query(streamKey, sinceMS, untilMS, query, limit, cfg.Retention)
	if insight, ok := m.store.insight(streamKey, cfg.Retention); ok {
		result.Insight = &insight
	}
	return result, nil
}

// AppendTranscript stores externally produced segments, for example the
// result of transcribing a recorded call. Segments are normalized and
// validated with the same bounds as analysis events.
func (m *Module) AppendTranscript(streamKey string, segments []core.TranscriptSegment) (int, error) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled {
		return 0, errDisabled
	}
	streamKey = strings.TrimSpace(streamKey)
	if streamKey == "" {
		return 0, errors.New("stream key must not be empty")
	}
	if !m.consentAllowed(streamKey) {
		return 0, core.ErrConsentDenied
	}
	now := time.Now().UTC()
	accepted := make([]core.TranscriptSegment, 0, len(segments))
	for _, segment := range segments {
		text := truncateUTF8(normalizeText(segment.Text), cfg.MaxTextBytes)
		if text == "" {
			continue
		}
		text = m.redactText(text)
		if segment.StartMS < 0 || segment.EndMS <= segment.StartMS ||
			segment.EndMS-segment.StartMS > maxSegmentDuration.Milliseconds() {
			continue
		}
		cleaned := core.TranscriptSegment{
			ID:         truncateUTF8(strings.TrimSpace(segment.ID), maxIDBytes),
			StreamKey:  streamKey,
			StartMS:    segment.StartMS,
			EndMS:      segment.EndMS,
			Text:       text,
			Language:   truncateUTF8(strings.TrimSpace(segment.Language), maxLanguageBytes),
			Speaker:    truncateUTF8(strings.TrimSpace(segment.Speaker), maxSpeakerBytes),
			Confidence: clampConfidence(segment.Confidence),
			Source:     "voiceai",
			ReceivedAt: now,
		}
		accepted = append(accepted, cleaned)
	}
	if len(accepted) == 0 {
		return 0, nil
	}
	evicted := m.store.add(streamKey, accepted, *cfg)
	m.persistChanged(streamKey, evicted)
	m.accepted.Add(uint64(len(accepted)))
	m.emitTranscriptEvent(streamKey, accepted)
	return len(accepted), nil
}

// emitTranscriptEvent publishes the transcript change for subscription
// consumers such as the MCP control plane. The accepted segments are attached
// so opt-in bridges (for example subtitles) can reuse the redacted text.
func (m *Module) emitTranscriptEvent(streamKey string, segments []core.TranscriptSegment) {
	if m.server == nil {
		return
	}
	if err := m.server.GetEventBus().Emit(core.EventTranscript, &core.EventContext{
		StreamKey: streamKey,
		Extra: map[string]any{
			"segments":            len(segments),
			"transcript_segments": append([]core.TranscriptSegment(nil), segments...),
		},
	}); err != nil {
		slog.Error("transcript event admission failed", "module", "transcript", "stream", streamKey, "error", err)
	}
}

func (m *Module) onAnalysisResult(ctx *core.EventContext) error {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled || !cfg.FromAnalysis || !matchStreamPattern(cfg.StreamPattern, ctx.StreamKey) {
		return nil
	}
	events, ok := ctx.Extra[analysisEventsExtra].([]core.AnalysisEvent)
	if !ok || len(events) == 0 {
		return nil
	}
	now := time.Now().UTC()
	segments := make([]core.TranscriptSegment, 0, len(events))
	for _, event := range events {
		if !strings.EqualFold(strings.TrimSpace(event.Type), "transcript") {
			continue
		}
		if final, ok := event.Data["final"].(bool); ok && !final {
			continue
		}
		if !m.consentAllowed(ctx.StreamKey) {
			m.consentDrops.Add(1)
			continue
		}
		segment, ok := segmentFromAnalysis(ctx.StreamKey, event, *cfg, now)
		if !ok {
			m.dropped.Add(1)
			continue
		}
		segment.Text = m.redactText(segment.Text)
		segments = append(segments, segment)
	}
	if len(segments) == 0 {
		return nil
	}
	evicted := m.store.add(ctx.StreamKey, segments, *cfg)
	m.persistChanged(ctx.StreamKey, evicted)
	m.accepted.Add(uint64(len(segments)))
	m.emitTranscriptEvent(ctx.StreamKey, segments)
	return nil
}

func segmentFromAnalysis(streamKey string, event core.AnalysisEvent, cfg config.TranscriptConfig, now time.Time) (core.TranscriptSegment, bool) {
	text := truncateUTF8(normalizeText(event.Text), cfg.MaxTextBytes)
	if text == "" {
		return core.TranscriptSegment{}, false
	}
	if event.StartMS < 0 || event.EndMS <= event.StartMS || event.EndMS-event.StartMS > maxSegmentDuration.Milliseconds() {
		return core.TranscriptSegment{}, false
	}
	segment := core.TranscriptSegment{
		StreamKey:  streamKey,
		StartMS:    event.StartMS,
		EndMS:      event.EndMS,
		Text:       text,
		Confidence: clampConfidence(event.Confidence),
		Source:     "analysis",
		ReceivedAt: now,
	}
	if raw, ok := event.Data["segment_id"].(string); ok {
		segment.ID = truncateUTF8(strings.TrimSpace(raw), maxIDBytes)
	}
	if raw, ok := event.Data["language"].(string); ok {
		segment.Language = truncateUTF8(strings.TrimSpace(raw), maxLanguageBytes)
	}
	if raw, ok := event.Data["speaker"].(string); ok {
		segment.Speaker = truncateUTF8(strings.TrimSpace(raw), maxSpeakerBytes)
	}
	return segment, true
}

func (m *Module) status() Status {
	cfg := m.cfg.Load()
	st := Status{}
	if cfg != nil {
		st.Enabled = cfg.Enabled
		st.StreamPattern = cfg.StreamPattern
		st.FromAnalysis = cfg.FromAnalysis
	}
	if m.store != nil {
		st.Streams, st.Segments = m.store.stats()
		st.Insights = m.store.insightCount()
	}
	st.Accepted = m.accepted.Load()
	st.Dropped = m.dropped.Load()
	st.Redacted = m.redacted.Load()
	st.ConsentDrops = m.consentDrops.Load()
	st.Persist = m.persistStatus()
	return st
}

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

func (m *Module) consentAllowed(streamKey string) bool {
	service := m.consentService()
	return service == nil || service.ConsentAllowed(streamKey, core.ConsentTranscript)
}

// redactText returns the privacy module's cleaned text and counts replacements.
func (m *Module) redactText(text string) string {
	if m.server == nil {
		return text
	}
	module := m.server.ModuleByName("privacy")
	if module == nil {
		return text
	}
	redactor, _ := module.(core.TextRedactor)
	if redactor == nil {
		return text
	}
	cleaned, count := redactor.Redact(text)
	if count > 0 {
		m.redacted.Add(uint64(count))
	}
	return cleaned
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

// normalizeText strips control characters while keeping line breaks and tabs.
func normalizeText(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r < 0x20 || r == 0x7F:
			continue
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

func truncateUTF8(text string, limit int) string {
	if limit <= 0 || len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && (text[cut]&0xC0) == 0x80 {
		cut--
	}
	return text[:cut]
}

func clampConfidence(value float64) float64 {
	switch {
	case value < 0:
		return 0
	case value > 1:
		return 1
	default:
		return value
	}
}

var (
	_ core.Reloadable       = (*Module)(nil)
	_ core.ReloadPreparer   = (*Module)(nil)
	_ core.TranscriptReader = (*Module)(nil)
)

var _ core.TranscriptWriter = (*Module)(nil)

package analyze

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

var (
	errAnalyzeDisabled     = errors.New("analyze is disabled")
	errStreamKeyInvalid    = errors.New("stream_key must be 1-256 bytes")
	errStreamNotFound      = errors.New("stream not found")
	errStreamNotPublishing = errors.New("stream is not publishing")
	errIntervalInvalid     = errors.New("interval_ms must be between 100 and 600000")
	errNoTracks            = errors.New("video or audio must be enabled")
	errNoPublisher         = errors.New("stream has no publisher")
	errSessionIDRequired   = errors.New("missing session id")
	errSessionNotFound     = errors.New("analysis session not found")
	errSessionLimit        = errors.New("maximum analysis sessions per stream reached")
	errBackendNotFound     = errors.New("analysis backend not found")
	errDurationInvalid     = errors.New("duration_ms must be between 1000 and 3600000")
	errUnsupportedAudio    = errors.New("audio codec cannot be converted to pcm16k")
)

// analyzeHTTPStatus maps controller errors to management HTTP status codes.
func analyzeHTTPStatus(err error) int {
	switch {
	case errors.Is(err, errModuleClosing), errors.Is(err, errAnalyzeDisabled):
		return http.StatusServiceUnavailable
	case errors.Is(err, core.ErrQuotaExceeded):
		return http.StatusTooManyRequests
	case errors.Is(err, core.ErrConsentDenied):
		return http.StatusForbidden
	case errors.Is(err, errStreamNotFound), errors.Is(err, errSessionNotFound):
		return http.StatusNotFound
	case errors.Is(err, errStreamNotPublishing), errors.Is(err, errSessionLimit), errors.Is(err, errNoPublisher):
		return http.StatusConflict
	case errors.Is(err, errUnsupportedAudio):
		return http.StatusUnprocessableEntity
	default:
		return http.StatusBadRequest
	}
}

// AnalyzeSessions implements core.AnalyzeSessionController: it lists active
// sessions ordered by stream key, backend, and start time.
func (m *Module) AnalyzeSessions() []core.AnalyzeSession {
	m.mu.Lock()
	sessions := make([]core.AnalyzeSession, 0, len(m.sessions))
	for _, sess := range m.sessions {
		sessions = append(sessions, sess.snapshotInfo())
	}
	m.mu.Unlock()
	sort.Slice(sessions, func(i, j int) bool {
		if sessions[i].StreamKey != sessions[j].StreamKey {
			return sessions[i].StreamKey < sessions[j].StreamKey
		}
		if sessions[i].Backend != sessions[j].Backend {
			return sessions[i].Backend < sessions[j].Backend
		}
		if !sessions[i].StartedAt.Equal(sessions[j].StartedAt) {
			return sessions[i].StartedAt.Before(sessions[j].StartedAt)
		}
		return sessions[i].ID < sessions[j].ID
	})
	return sessions
}

// StartAnalyzeSession implements core.AnalyzeSessionController. The context is
// advisory only; sessions run under the module lifecycle or their bounded
// duration.
func (m *Module) StartAnalyzeSession(_ context.Context, req core.AnalyzeSessionRequest) (core.AnalyzeSession, error) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled {
		return core.AnalyzeSession{}, errAnalyzeDisabled
	}
	streamKey := strings.TrimSpace(req.StreamKey)
	if streamKey == "" || len(streamKey) > 256 {
		return core.AnalyzeSession{}, errStreamKeyInvalid
	}
	stream, ok := m.server.StreamHub().Find(streamKey)
	if !ok {
		return core.AnalyzeSession{}, errStreamNotFound
	}
	if stream.State() != core.StreamStatePublishing {
		return core.AnalyzeSession{}, errStreamNotPublishing
	}
	backend, ok := config.ResolveAnalyzeBackend(*cfg, req.Backend)
	if !ok {
		return core.AnalyzeSession{}, errBackendNotFound
	}
	startCfg := backend.Config
	if req.IntervalMS != 0 {
		if req.IntervalMS < 100 || req.IntervalMS > 600000 {
			return core.AnalyzeSession{}, errIntervalInvalid
		}
		startCfg.Interval = time.Duration(req.IntervalMS) * time.Millisecond
	}
	if req.Video != nil {
		startCfg.Video = *req.Video
	}
	if req.Audio != nil {
		startCfg.Audio = *req.Audio
	}
	if req.Sampling != "" {
		startCfg.Sampling = req.Sampling
	}
	if req.Format != "" {
		startCfg.Format = req.Format
	}
	if req.AudioFormat != "" {
		startCfg.AudioFormat = req.AudioFormat
	}
	if req.VAD != nil {
		startCfg.VAD = *req.VAD
	}
	if !startCfg.Video && !startCfg.Audio {
		return core.AnalyzeSession{}, errNoTracks
	}
	policy, err := newSamplingPolicy(startCfg)
	if err != nil {
		return core.AnalyzeSession{}, err
	}
	var duration time.Duration
	if req.DurationMS != 0 {
		if req.DurationMS < 1000 || req.DurationMS > 3600000 {
			return core.AnalyzeSession{}, errDurationInvalid
		}
		duration = time.Duration(req.DurationMS) * time.Millisecond
	}
	snapshot := stream.StartupSnapshot()
	if policy.audioFormat == config.AnalyzeAudioFormatPCM16K && startCfg.Audio &&
		snapshot.MediaInfo.HasAudio() && !audioCodecToPCM16KSupported(snapshot.MediaInfo.AudioCodec) {
		return core.AnalyzeSession{}, errUnsupportedAudio
	}
	publisherID := snapshot.PublisherID
	if publisherID == "" {
		if pub := stream.Publisher(); pub != nil {
			publisherID = pub.ID()
		}
	}
	if publisherID == "" {
		return core.AnalyzeSession{}, errNoPublisher
	}
	if !m.consentAllowed(streamKey, core.ConsentAnalyze) {
		return core.AnalyzeSession{}, core.ErrConsentDenied
	}
	sess, err := m.startSession(stream, streamKey, publisherID, snapshot.Generation, startCfg, sessionOptions{
		backend:  backend.Name,
		trigger:  "manual",
		manual:   true,
		duration: duration,
	})
	if err != nil {
		return core.AnalyzeSession{}, err
	}
	return sess.snapshotInfo(), nil
}

// StopAnalyzeSession implements core.AnalyzeSessionController.
func (m *Module) StopAnalyzeSession(sessionID string) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return errSessionIDRequired
	}
	m.mu.Lock()
	found := m.sessions[sessionID]
	if found != nil {
		found.stop()
	}
	m.mu.Unlock()
	if found == nil {
		return errSessionNotFound
	}
	return nil
}

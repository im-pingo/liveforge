package analyze

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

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
	case errors.Is(err, errStreamNotPublishing), errors.Is(err, errSessionExists), errors.Is(err, errNoPublisher):
		return http.StatusConflict
	default:
		return http.StatusBadRequest
	}
}

// AnalyzeSessions implements core.AnalyzeSessionController: it lists active
// sessions ordered by stream key.
func (m *Module) AnalyzeSessions() []core.AnalyzeSession {
	m.mu.Lock()
	sessions := make([]core.AnalyzeSession, 0, len(m.sessions))
	for _, sess := range m.sessions {
		sessions = append(sessions, sess.snapshotInfo())
	}
	m.mu.Unlock()
	sort.Slice(sessions, func(i, j int) bool { return sessions[i].StreamKey < sessions[j].StreamKey })
	return sessions
}

// StartAnalyzeSession implements core.AnalyzeSessionController. The context is
// advisory only; sessions run under the module lifecycle.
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
	startCfg := *cfg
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
	if !startCfg.Video && !startCfg.Audio {
		return core.AnalyzeSession{}, errNoTracks
	}
	snapshot := stream.StartupSnapshot()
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
	sess, err := m.startManualSession(stream, streamKey, publisherID, snapshot.Generation, startCfg)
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
	var found *session
	for _, sess := range m.sessions {
		if sess.id == sessionID {
			found = sess
			break
		}
	}
	if found != nil {
		found.stop()
	}
	m.mu.Unlock()
	if found == nil {
		return errSessionNotFound
	}
	return nil
}

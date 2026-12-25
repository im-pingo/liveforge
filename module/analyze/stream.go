package analyze

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/internal/genai"
)

const (
	streamReadLimit  = 4 << 20
	streamMinBackoff = time.Second
	streamMaxBackoff = 30 * time.Second
	// maxPendingWindows bounds send timestamps kept for round-trip metrics.
	maxPendingWindows = 256
)

// streamSession keeps one WebSocket session with an external analysis backend.
// Windows are queued while the connection is down and dropped under
// backpressure; the media ingress path never waits for the backend.
type streamSession struct {
	session  *session
	startMsg *streamStart
	endpoint string
	headers  http.Header
	timeout  time.Duration
	queue    chan *job
	done     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup

	pendingMu sync.Mutex
	pending   map[string]time.Time
}

func newStreamSession(s *session, startMsg *streamStart) *streamSession {
	queueSize := s.cfg.QueueSize
	if queueSize <= 0 {
		queueSize = 1
	}
	timeout := s.cfg.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	headers := make(http.Header, len(s.cfg.Headers))
	for name, value := range s.cfg.Headers {
		headers.Set(name, value)
	}
	return &streamSession{
		session:  s,
		startMsg: startMsg,
		endpoint: analyzeStreamEndpoint(s.cfg),
		headers:  headers,
		timeout:  timeout,
		queue:    make(chan *job, queueSize),
		done:     make(chan struct{}),
		pending:  make(map[string]time.Time),
	}
}

// analyzeStreamEndpoint resolves the WebSocket URL, converting http(s) to
// ws(s) when no dedicated stream endpoint is configured.
func analyzeStreamEndpoint(cfg config.AnalyzeConfig) string {
	raw := strings.TrimSpace(cfg.StreamEndpoint)
	if raw == "" {
		raw = strings.TrimSpace(cfg.Endpoint)
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	switch parsed.Scheme {
	case "http":
		parsed.Scheme = "ws"
	case "https":
		parsed.Scheme = "wss"
	}
	return parsed.String()
}

func (s *streamSession) start() {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.run()
	}()
}

func (s *streamSession) stop() {
	s.stopOnce.Do(func() { close(s.done) })
}

func (s *streamSession) wait() { s.wg.Wait() }

func (s *streamSession) isDone() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

func (s *streamSession) enqueue(j *job) bool {
	if j == nil {
		return false
	}
	j.Type = "window"
	j.SchemaVersion = streamSchemaVersion
	select {
	case <-s.done:
		return false
	default:
	}
	select {
	case s.queue <- j:
		return true
	default:
		return false
	}
}

func (s *streamSession) run() {
	backoff := streamMinBackoff
	for {
		if s.isDone() {
			return
		}
		conn, err := s.connect()
		if err != nil {
			s.fail("connect analysis stream: " + errorText(err))
			if !s.sleep(backoff) {
				return
			}
			backoff = nextStreamBackoff(backoff)
			continue
		}
		backoff = streamMinBackoff
		s.session.setState("streaming")
		err = s.pump(conn)
		_ = conn.Close(websocket.StatusNormalClosure, "")
		s.clearPending()
		if s.isDone() {
			return
		}
		s.fail("analysis stream closed: " + errorText(err))
		if !s.sleep(backoff) {
			return
		}
		backoff = nextStreamBackoff(backoff)
	}
}

func (s *streamSession) fail(message string) {
	s.session.noteError(message)
	s.session.setState("reconnecting")
	s.session.module.streamReconnects.Add(1)
}

func (s *streamSession) sleep(d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-s.done:
		return false
	case <-s.session.ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func nextStreamBackoff(current time.Duration) time.Duration {
	next := current * 2
	if next > streamMaxBackoff {
		return streamMaxBackoff
	}
	return next
}

func errorText(err error) string {
	if err == nil {
		return "closed"
	}
	return truncateRunes(err.Error(), 512)
}

func (s *streamSession) connect() (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(s.session.ctx, s.timeout)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, s.endpoint, &websocket.DialOptions{HTTPHeader: s.headers})
	if resp != nil && resp.Body != nil {
		// Dial sets Body to nil on a successful upgrade; only handshake error
		// responses carry a body worth closing.
		defer func() { _ = resp.Body.Close() }()
	}
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(streamReadLimit)
	data, err := json.Marshal(s.startMsg)
	if err != nil {
		_ = conn.Close(websocket.StatusInternalError, "")
		return nil, err
	}
	writeCtx, writeCancel := context.WithTimeout(s.session.ctx, s.timeout)
	defer writeCancel()
	if err := conn.Write(writeCtx, websocket.MessageText, data); err != nil {
		_ = conn.Close(websocket.StatusInternalError, "")
		return nil, err
	}
	return conn, nil
}

func (s *streamSession) pump(conn *websocket.Conn) error {
	ctx, cancel := context.WithCancel(s.session.ctx)
	defer cancel()

	readErr := make(chan error, 1)
	go func() {
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				readErr <- err
				return
			}
			s.handleMessage(data)
		}
	}()

	for {
		select {
		case <-s.done:
			s.writeStop(conn)
			return nil
		case err := <-readErr:
			return err
		case j := <-s.queue:
			data, err := json.Marshal(j)
			if err != nil {
				continue
			}
			writeCtx, writeCancel := context.WithTimeout(s.session.ctx, s.timeout)
			err = conn.Write(writeCtx, websocket.MessageText, data)
			writeCancel()
			if err != nil {
				return err
			}
			s.recordSent(j.JobID)
			s.session.windowsSent.Add(1)
			if j.MediaBytes > 0 {
				s.session.mediaBytes.Add(uint64(j.MediaBytes)) // #nosec G115 -- MediaBytes sums non-negative frame payload sizes.
			}
			s.session.module.streamWindowsSent.Add(1)
		}
	}
}

func (s *streamSession) writeStop(conn *websocket.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
	defer cancel()
	_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"stop"}`))
}

// recordSent remembers when one window was written so the matching events
// response can be timed. The map is bounded; the oldest admitted window is
// evicted when it is full.
func (s *streamSession) recordSent(jobID string) {
	if jobID == "" {
		return
	}
	now := time.Now()
	s.pendingMu.Lock()
	if s.pending == nil {
		s.pending = make(map[string]time.Time)
	}
	if len(s.pending) >= maxPendingWindows {
		for id := range s.pending {
			delete(s.pending, id)
			break
		}
	}
	s.pending[jobID] = now
	s.pendingMu.Unlock()
}

func (s *streamSession) takeSent(jobID string) (time.Time, bool) {
	if jobID == "" {
		return time.Time{}, false
	}
	s.pendingMu.Lock()
	sent, ok := s.pending[jobID]
	if ok {
		delete(s.pending, jobID)
	}
	s.pendingMu.Unlock()
	return sent, ok
}

func (s *streamSession) clearPending() {
	s.pendingMu.Lock()
	clear(s.pending)
	s.pendingMu.Unlock()
}

func (s *streamSession) handleMessage(data []byte) {
	var message streamEventMessage
	if err := json.Unmarshal(data, &message); err != nil {
		return
	}
	if message.Type == "events" {
		if sent, ok := s.takeSent(message.JobID); ok {
			elapsed := time.Since(sent)
			s.session.module.observeRoundtrip(modeStream, s.session.backend, elapsed, nil)
			usage, _ := genai.Parse(message.GenAI)
			genai.ObserveOperation(operationAnalyze, elapsed, usage, nil)
		}
	}
	if message.Type != "events" || len(message.Events) == 0 {
		return
	}
	events := boundEvents(message.Events)
	if len(events) == 0 {
		return
	}
	window := jobWindow{}
	if message.Window != nil {
		window = *message.Window
	}
	s.session.events.Add(uint64(len(events)))
	s.session.module.streamEvents.Add(uint64(len(events)))
	if err := s.session.module.server.GetEventBus().EmitAsync(core.EventAnalysisResult, &core.EventContext{
		StreamKey:           s.session.key,
		StreamInstanceID:    s.session.instanceID.Load(),
		PublisherGeneration: s.session.generation.Load(),
		PublisherID:         s.session.publisherID,
		Protocol:            "analyze",
		Extra: map[string]any{
			"job_id":     message.JobID,
			"window":     core.AnalysisWindow{StartMS: window.StartMS, EndMS: window.EndMS},
			"events":     events,
			"session_id": s.session.id,
		},
	}); err != nil {
		s.session.noteError("emit analysis result: " + err.Error())
	}
}

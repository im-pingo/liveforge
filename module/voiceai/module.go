package voiceai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/internal/objectstore"
)

const (
	apiPrefix    = "/api/v1/voiceai"
	hookConsumer = "voiceai"
)

var (
	errVoiceAIDisabled           = errors.New("voice AI is disabled")
	errVoiceAIOutboundDisabled   = errors.New("voice AI outbound calls are disabled")
	errVoiceAIGatewayUnavailable = errors.New("SIP gateway is unavailable")
	errVoiceAITargetRequired     = errors.New("SIP target is required")
	errVoiceAICallIDRequired     = errors.New("call ID is required")
	errVoiceAITargetDenied       = errors.New("voice AI call target is not allowed")
	errVoiceAIRateLimited        = errors.New("voice AI call rate limit exceeded")
)

// Module bridges SIP call audio to an external duplex voice backend. It never
// runs ASR, an LLM, or TTS in-process: call audio leaves as PCM16 over
// WebSocket and returned PCM is encoded back into the call. Calls can be
// inbound (a publishing call) or outbound (this process dials the target).
type Module struct {
	server  *core.Server
	gateway audioBridge
	cfg     atomic.Pointer[config.VoiceAIConfig]
	metrics *voiceaiMetrics

	ctx    context.Context
	cancel context.CancelFunc

	mu              sync.Mutex
	bridges         map[string]*bridge
	closing         bool
	wg              sync.WaitGroup
	transcript      core.TranscriptWriter
	dialLimiter     callRateLimiter
	transferLimiter callRateLimiter

	storeMu sync.Mutex
	store   objectstore.Store

	active              atomic.Int64
	framesSent          atomic.Uint64
	bytesSent           atomic.Uint64
	playback            atomic.Uint64
	clears              atomic.Uint64
	reconnects          atomic.Uint64
	speechStarts        atomic.Uint64
	bargeIns            atomic.Uint64
	dtmfSent            atomic.Uint64
	dtmfReceived        atomic.Uint64
	transfers           atomic.Uint64
	transferRejects     atomic.Uint64
	transferRateLimited atomic.Uint64
	dialRejects         atomic.Uint64
	dialRateLimited     atomic.Uint64
	marks               atomic.Uint64
	recordings          atomic.Uint64
	recordingMS         atomic.Uint64
	transcriptions      atomic.Uint64
	transcribeFailed    atomic.Uint64
	archiveFailed       atomic.Uint64
	dropped             atomic.Uint64
	quotaRejects        atomic.Uint64
	consentSkips        atomic.Uint64
	aigcNotices         atomic.Uint64
	lastError           atomic.Value
}

// Status is the bounded operator view of the voice bridge.
type Status struct {
	Enabled              bool   `json:"enabled"`
	Endpoint             string `json:"endpoint,omitempty"`
	Protocol             string `json:"protocol,omitempty"`
	SampleRate           int    `json:"sample_rate,omitempty"`
	StreamPattern        string `json:"stream_pattern"`
	OutboundEnabled      bool   `json:"outbound_enabled"`
	OutboundStreamPrefix string `json:"outbound_stream_prefix,omitempty"`
	ActiveCalls          int    `json:"active_calls"`
	FramesSent           uint64 `json:"frames_sent"`
	BytesSent            uint64 `json:"bytes_sent"`
	PlaybackFrames       uint64 `json:"playback_frames"`
	Clears               uint64 `json:"clears"`
	Reconnects           uint64 `json:"reconnects"`
	SpeechStarts         uint64 `json:"speech_starts"`
	BargeIns             uint64 `json:"barge_ins"`
	DTMFReceived         uint64 `json:"dtmf_received"`
	DTMFSent             uint64 `json:"dtmf_sent"`
	Transfers            uint64 `json:"transfers"`
	TransferRejects      uint64 `json:"transfer_rejects"`
	TransferRateLimited  uint64 `json:"transfer_rate_limited"`
	DialRejects          uint64 `json:"dial_rejects"`
	DialRateLimited      uint64 `json:"dial_rate_limited"`
	Marks                uint64 `json:"marks"`
	Recordings           uint64 `json:"recordings"`
	RecordingMS          uint64 `json:"recording_ms"`
	Transcriptions       uint64 `json:"transcriptions"`
	TranscribeFailures   uint64 `json:"transcribe_failures"`
	ArchiveFailures      uint64 `json:"archive_failures"`
	Dropped              uint64 `json:"dropped"`
	QuotaRejects         uint64 `json:"quota_rejects"`
	ConsentSkips         uint64 `json:"consent_skips"`
	AIGCNoticeEnabled    bool   `json:"aigc_notice_enabled"`
	AIGCNotices          uint64 `json:"aigc_notices"`
	LastError            string `json:"last_error,omitempty"`
}

// CallSnapshot is one active voice bridge.
type CallSnapshot struct {
	StreamKey   string    `json:"stream_key"`
	CallID      string    `json:"call_id,omitempty"`
	Direction   string    `json:"direction"`
	PublisherID string    `json:"publisher_id"`
	State       string    `json:"state"`
	StartedAt   time.Time `json:"started_at"`
	Reconnects  uint64    `json:"reconnects"`
	FramesSent  uint64    `json:"frames_sent"`
}

// NewModule creates a voice AI module bound to the SIP gateway audio bridge.
func NewModule(gateway audioBridge) *Module {
	ctx, cancel := context.WithCancel(context.Background())
	m := &Module{
		gateway: gateway,
		bridges: make(map[string]*bridge),
		metrics: newVoiceAIMetrics(),
		ctx:     ctx,
		cancel:  cancel,
	}
	m.lastError.Store("")
	return m
}

// Name returns the module name.
func (m *Module) Name() string { return "voiceai" }

// Init binds the module to the server and publishes its status endpoint.
func (m *Module) Init(s *core.Server) error {
	m.server = s
	cfg := s.Config().VoiceAI
	m.cfg.Store(&cfg)
	s.RegisterAPIHandler("GET "+apiPrefix+"/status", core.WithAPIPermission("server:read", http.HandlerFunc(m.handleStatus)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/calls", core.WithAPIPermission("server:read", http.HandlerFunc(m.handleCalls)))
	s.RegisterAPIHandler("POST "+apiPrefix+"/calls", core.WithAPIPermission("voiceai:call", http.HandlerFunc(m.handleDial)))
	s.RegisterAPIHandler("DELETE "+apiPrefix+"/calls/{call_id}", core.WithAPIPermission("voiceai:call", http.HandlerFunc(m.handleHangup)))
	s.RegisterAPIHandler("POST "+twilioCallsPath, core.WithSelfAuthentication(http.HandlerFunc(m.handleTwilioHangup)))
	slog.Info("enabled", "module", "voiceai", "endpoint", redactEndpoint(cfg.Endpoint),
		"pattern", cfg.StreamPattern, "protocol", cfg.Protocol, "sample_rate", effectiveSampleRate(cfg),
		"queue", cfg.QueueSize, "outbound", cfg.Outbound.Enabled)
	return nil
}

// Hooks returns async publish lifecycle hooks.
func (m *Module) Hooks() []core.HookRegistration {
	return []core.HookRegistration{
		{
			Event:    core.EventPublish,
			Mode:     core.HookAsync,
			Priority: 55,
			Consumer: hookConsumer,
			Handler:  m.onPublish,
		},
		{
			Event:    core.EventPublishStop,
			Mode:     core.HookAsync,
			Priority: 55,
			Consumer: hookConsumer,
			Handler:  m.onPublishStop,
		},
		{
			Event:    core.EventCallDTMF,
			Mode:     core.HookAsync,
			Priority: 55,
			Consumer: hookConsumer + "-dtmf",
			Handler:  m.onDTMF,
		},
	}
}

// PrepareReload constructs the candidate policy before any module mutates.
func (m *Module) PrepareReload(s *core.Server) (func(), error) {
	cfg := s.Config().VoiceAI
	return func() { m.cfg.Store(&cfg) }, nil
}

// OnReload applies policy changes to new calls.
func (m *Module) OnReload(s *core.Server) error {
	commit, err := m.PrepareReload(s)
	if err != nil {
		return err
	}
	commit()
	return nil
}

// Close stops all bridges and waits for their goroutines.
func (m *Module) Close() error {
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return nil
	}
	m.closing = true
	bridges := make([]*bridge, 0, len(m.bridges))
	for _, b := range m.bridges {
		bridges = append(bridges, b)
	}
	m.mu.Unlock()

	for _, b := range bridges {
		b.stop()
	}
	for _, b := range bridges {
		b.wait()
	}
	m.wg.Wait()
	m.cancel()
	m.storeMu.Lock()
	if m.store != nil {
		_ = m.store.Close()
		m.store = nil
	}
	m.storeMu.Unlock()
	return nil
}

func (m *Module) onPublish(ctx *core.EventContext) error {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled || m.gateway == nil || !matchPattern(cfg.StreamPattern, ctx.StreamKey) {
		return nil
	}
	direction, callID := callMetadata(ctx)
	return m.ensureBridge(ctx.StreamKey, ctx.PublisherID, direction, callID)
}

func (m *Module) onPublishStop(ctx *core.EventContext) error {
	m.mu.Lock()
	b := m.bridges[ctx.StreamKey]
	if b != nil && ctx.PublisherID != "" && b.publisherID != "" && b.publisherID != ctx.PublisherID {
		b = nil
	}
	if b != nil {
		b.stop()
	}
	m.mu.Unlock()
	if b != nil {
		b.wait()
	}
	return nil
}

// processRecording transcribes and archives one completed recording. It runs
// after the call ends; failures are counted and never affect call teardown.
func (m *Module) processRecording(streamKey, callID, path string, duration time.Duration) {
	cfg := m.cfg.Load()
	if cfg == nil {
		_ = os.Remove(path)
		return
	}
	m.recordings.Add(1)
	m.recordingMS.Add(uint64(duration.Milliseconds())) //nolint:gosec // recordings always report a positive duration
	if cfg.Transcribe.Enabled {
		started := time.Now()
		ctx, cancel := context.WithTimeout(m.ctx, cfg.Transcribe.Timeout)
		err := m.transcribeRecording(ctx, *cfg, streamKey, callID, path, duration)
		cancel()
		m.observeASR(time.Since(started), err)
		if err != nil {
			m.transcribeFailed.Add(1)
			m.setLastError("voiceai transcribe: " + err.Error())
		} else {
			m.transcriptions.Add(1)
		}
	}
	if strings.EqualFold(strings.TrimSpace(cfg.Recording.Storage), "s3") {
		ctx, cancel := context.WithTimeout(m.ctx, time.Minute)
		err := m.archiveRecording(ctx, path)
		cancel()
		if err != nil {
			m.archiveFailed.Add(1)
			m.setLastError("voiceai archive: " + err.Error())
			return
		}
	}
}

// archiveRecording uploads a completed local recording and removes the local
// copy on success.
func (m *Module) archiveRecording(ctx context.Context, path string) error {
	store, err := m.objectStore()
	if err != nil {
		return err
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	key := "voiceai/" + filepath.Base(path)
	if _, err := store.Put(ctx, key, file, info.Size(), "audio/wav"); err != nil {
		return err
	}
	return os.Remove(path)
}

func (m *Module) objectStore() (objectstore.Store, error) {
	m.storeMu.Lock()
	defer m.storeMu.Unlock()
	if m.store != nil {
		return m.store, nil
	}
	if m.server == nil {
		return nil, errors.New("object storage is unavailable")
	}
	store, err := objectstore.NewS3Store(m.server.Config().Storage.S3)
	if err != nil {
		return nil, err
	}
	m.store = store
	return store, nil
}

// onDTMF forwards a SIP key press to the matching backend session.
func (m *Module) onDTMF(ctx *core.EventContext) error {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled || ctx.Extra == nil {
		return nil
	}
	callID, _ := ctx.Extra["call_id"].(string)
	digit, _ := ctx.Extra["digit"].(string)
	durationMS, _ := ctx.Extra["duration_ms"].(int)
	if digit == "" {
		return nil
	}
	m.mu.Lock()
	var target *bridge
	for _, candidate := range m.bridges {
		if callID != "" && candidate.callID == callID {
			target = candidate
			break
		}
		if target == nil && candidate.key == ctx.StreamKey {
			target = candidate
		}
	}
	m.mu.Unlock()
	if target == nil {
		return nil
	}
	target.sendControl(controlMessage{Type: "dtmf", Digit: digit, DurationMS: durationMS})
	m.dtmfReceived.Add(1)
	return nil
}

// ensureBridge installs one bridge per live publisher. It is safe to call
// from both the publish hook and the outbound API path.
func (m *Module) ensureBridge(key, publisherID, direction, callID string) error {
	stream, ok := m.server.StreamHub().Find(key)
	if !ok {
		return nil
	}
	if publisherID == "" {
		if pub := stream.Publisher(); pub != nil {
			publisherID = pub.ID()
		}
	}
	if publisherID == "" {
		return nil
	}
	for {
		m.mu.Lock()
		if m.closing {
			m.mu.Unlock()
			return nil
		}
		if existing := m.bridges[key]; existing != nil {
			if existing.publisherID == publisherID {
				m.mu.Unlock()
				return nil
			}
			existing.stop()
			m.mu.Unlock()
			existing.wait()
			continue
		}
		cfg := m.cfg.Load()
		if cfg == nil || !cfg.Enabled {
			m.mu.Unlock()
			return nil
		}
		b := newBridge(m, stream, key, publisherID, *cfg)
		if direction != "" {
			b.direction = direction
		}
		b.callID = callID
		b.onDone = func() {
			m.mu.Lock()
			if m.bridges[key] == b {
				delete(m.bridges, key)
			}
			m.mu.Unlock()
			m.active.Add(-1)
		}
		m.bridges[key] = b
		m.active.Add(1)
		m.wg.Add(1)
		m.mu.Unlock()
		go func() {
			defer m.wg.Done()
			b.run()
		}()
		return nil
	}
}

// dialOutbound starts a duplex SIP call and attaches a voice bridge to it.
func (m *Module) dialOutbound(ctx context.Context, target, streamKey string) (string, string, error) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled {
		return "", "", errVoiceAIDisabled
	}
	if !cfg.Outbound.Enabled {
		return "", "", errVoiceAIOutboundDisabled
	}
	dialer, ok := m.gateway.(outboundDialer)
	if !ok || dialer == nil {
		return "", "", errVoiceAIGatewayUnavailable
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return "", "", errVoiceAITargetRequired
	}
	if !targetAllowed(cfg.Outbound.Allowlist, target) {
		m.dialRejects.Add(1)
		m.setLastError("voiceai outbound target denied")
		return "", "", errVoiceAITargetDenied
	}
	if !m.dialLimiter.allow(cfg.Outbound.RateLimit, cfg.Outbound.RateWindow, time.Now()) {
		m.dialRateLimited.Add(1)
		m.setLastError("voiceai outbound rate limit exceeded")
		return "", "", errVoiceAIRateLimited
	}
	streamKey = strings.TrimSpace(streamKey)
	if streamKey == "" {
		streamKey = strings.TrimSuffix(cfg.Outbound.StreamPrefix, "/") + "/" + uuid.NewString()
	}
	callID, err := dialer.DialInteractive(ctx, target, streamKey)
	if err != nil {
		return "", "", err
	}
	if quota := m.quotaService(); quota != nil {
		if err := quota.AcquireVoiceCall(streamKey, callID); err != nil {
			m.quotaRejects.Add(1)
			_ = dialer.Hangup(callID)
			return "", "", err
		}
	}
	if bridgeErr := m.ensureBridge(streamKey, "sip-"+callID, "outbound", callID); bridgeErr != nil {
		m.setLastError("voiceai outbound bridge: " + bridgeErr.Error())
		if quota := m.quotaService(); quota != nil {
			quota.ReleaseVoiceCall(callID)
		}
	}
	return callID, streamKey, nil
}

func (m *Module) hangupCall(callID string) error {
	if strings.TrimSpace(callID) == "" {
		return errVoiceAICallIDRequired
	}
	hanger, ok := m.gateway.(outboundDialer)
	if !ok || hanger == nil {
		return errVoiceAIGatewayUnavailable
	}
	m.mu.Lock()
	var matched []*bridge
	for _, b := range m.bridges {
		if b.callID == callID {
			matched = append(matched, b)
		}
	}
	m.mu.Unlock()
	for _, b := range matched {
		b.stop()
	}
	for _, b := range matched {
		b.wait()
	}
	if quota := m.quotaService(); quota != nil {
		// Bridges release on teardown; this covers calls that never got one.
		quota.ReleaseVoiceCall(callID)
	}
	return hanger.Hangup(callID)
}

func (m *Module) calls() []CallSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]CallSnapshot, 0, len(m.bridges))
	for key, b := range m.bridges {
		state := "reconnecting"
		if b.connected.Load() {
			state = "connected"
		}
		out = append(out, CallSnapshot{
			StreamKey:   key,
			CallID:      b.callID,
			Direction:   b.direction,
			PublisherID: b.publisherID,
			State:       state,
			StartedAt:   b.startedAt,
			Reconnects:  b.reconnects.Load(),
			FramesSent:  b.framesSent.Load(),
		})
	}
	return out
}

func (m *Module) status() Status {
	cfg := m.cfg.Load()
	st := Status{}
	if cfg != nil {
		st.Enabled = cfg.Enabled
		st.Endpoint = redactEndpoint(cfg.Endpoint)
		st.Protocol = cfg.Protocol
		st.SampleRate = effectiveSampleRate(*cfg)
		st.StreamPattern = cfg.StreamPattern
		st.OutboundEnabled = cfg.Outbound.Enabled
		st.OutboundStreamPrefix = cfg.Outbound.StreamPrefix
		st.AIGCNoticeEnabled = cfg.AIGCNotice.Enabled
	}
	st.ActiveCalls = int(m.active.Load())
	st.FramesSent = m.framesSent.Load()
	st.BytesSent = m.bytesSent.Load()
	st.PlaybackFrames = m.playback.Load()
	st.Clears = m.clears.Load()
	st.Reconnects = m.reconnects.Load()
	st.SpeechStarts = m.speechStarts.Load()
	st.BargeIns = m.bargeIns.Load()
	st.DTMFReceived = m.dtmfReceived.Load()
	st.DTMFSent = m.dtmfSent.Load()
	st.Transfers = m.transfers.Load()
	st.TransferRejects = m.transferRejects.Load()
	st.TransferRateLimited = m.transferRateLimited.Load()
	st.DialRejects = m.dialRejects.Load()
	st.DialRateLimited = m.dialRateLimited.Load()
	st.Marks = m.marks.Load()
	st.Recordings = m.recordings.Load()
	st.RecordingMS = m.recordingMS.Load()
	st.Transcriptions = m.transcriptions.Load()
	st.TranscribeFailures = m.transcribeFailed.Load()
	st.ArchiveFailures = m.archiveFailed.Load()
	st.Dropped = m.dropped.Load()
	st.QuotaRejects = m.quotaRejects.Load()
	st.ConsentSkips = m.consentSkips.Load()
	st.AIGCNotices = m.aigcNotices.Load()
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

func (m *Module) handleCalls(w http.ResponseWriter, _ *http.Request) {
	calls := m.calls()
	writeVoiceJSON(w, http.StatusOK, map[string]any{"calls": calls})
}

type dialRequest struct {
	Target    string `json:"target"`
	StreamKey string `json:"stream_key"`
}

func (m *Module) handleDial(w http.ResponseWriter, r *http.Request) {
	var input dialRequest
	decoder := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		writeVoiceError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	callID, streamKey, err := m.dialOutbound(r.Context(), input.Target, input.StreamKey)
	if err != nil {
		m.writeDialError(w, err)
		return
	}
	writeVoiceJSON(w, http.StatusCreated, map[string]string{"call_id": callID, "stream_key": streamKey})
}

func (m *Module) handleHangup(w http.ResponseWriter, r *http.Request) {
	callID := r.PathValue("call_id")
	if err := m.hangupCall(callID); err != nil {
		switch {
		case errors.Is(err, errVoiceAICallIDRequired):
			writeVoiceError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, errVoiceAIGatewayUnavailable):
			writeVoiceError(w, http.StatusServiceUnavailable, err.Error())
		case strings.Contains(err.Error(), "not found"):
			writeVoiceError(w, http.StatusNotFound, "call not found")
		default:
			writeVoiceError(w, http.StatusBadGateway, boundedError(err))
		}
		return
	}
	writeVoiceJSON(w, http.StatusOK, map[string]string{"call_id": callID})
}

func (m *Module) writeDialError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errVoiceAITargetRequired):
		writeVoiceError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, errVoiceAITargetDenied):
		writeVoiceError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, errVoiceAIRateLimited), errors.Is(err, core.ErrQuotaExceeded):
		writeVoiceError(w, http.StatusTooManyRequests, err.Error())
	case errors.Is(err, errVoiceAIDisabled), errors.Is(err, errVoiceAIOutboundDisabled):
		writeVoiceError(w, http.StatusConflict, err.Error())
	case errors.Is(err, errVoiceAIGatewayUnavailable), errors.Is(err, context.Canceled):
		writeVoiceError(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		writeVoiceError(w, http.StatusGatewayTimeout, "SIP dial timed out")
	case strings.Contains(err.Error(), "maximum calls"):
		writeVoiceError(w, http.StatusTooManyRequests, "SIP gateway call capacity reached")
	case strings.Contains(err.Error(), "already has a publisher"):
		writeVoiceError(w, http.StatusConflict, "stream already has a publisher")
	default:
		writeVoiceError(w, http.StatusBadGateway, boundedError(err))
	}
}

func writeVoiceJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeVoiceError(w http.ResponseWriter, status int, message string) {
	writeVoiceJSON(w, status, map[string]string{"error": message})
}

func boundedError(err error) string {
	message := err.Error()
	if len(message) > 512 {
		message = message[:512]
	}
	return message
}

// quotaService resolves the optional tenant quota module.
// recordingAllowed reports whether the stream consents to call recording.
// Without the privacy module every recording is allowed.
func (m *Module) recordingAllowed(streamKey string) bool {
	if m == nil || m.server == nil {
		return true
	}
	module := m.server.ModuleByName("privacy")
	if module == nil {
		return true
	}
	service, _ := module.(core.ConsentService)
	return service == nil || service.ConsentAllowed(streamKey, core.ConsentRecording)
}

func (m *Module) quotaService() core.QuotaService {
	if m == nil || m.server == nil {
		return nil
	}
	service, _ := m.server.ModuleByName("quota").(core.QuotaService)
	return service
}

// finishBridgeQuota returns the call slot and reports connected call time to
// every registered usage recorder (quota rolling windows and billing meters).
// It is safe to call from teardown paths that race with an explicit hangup.
func (m *Module) finishBridgeQuota(b *bridge) {
	if m == nil || b == nil || b.callID == "" {
		return
	}
	if quota := m.quotaService(); quota != nil {
		quota.ReleaseVoiceCall(b.callID)
	}
	if !b.startedAt.IsZero() {
		if seconds := int64(time.Since(b.startedAt).Seconds()); seconds > 0 {
			m.server.RecordVoiceSeconds(b.key, seconds)
		}
	}
}

func (m *Module) setLastError(message string) {
	if len(message) > 512 {
		message = message[:512]
	}
	m.lastError.Store(message)
}

// targetAllowed reports whether a dial or transfer target matches any
// configured glob pattern. Patterns and targets compare case-insensitively;
// an empty allowlist denies every target.
func targetAllowed(allowlist []string, target string) bool {
	target = strings.ToLower(strings.TrimSpace(target))
	if target == "" {
		return false
	}
	for _, pattern := range allowlist {
		pattern = strings.ToLower(strings.TrimSpace(pattern))
		if pattern == "" {
			continue
		}
		if pattern == "*" {
			return true
		}
		if matched, err := path.Match(pattern, target); err == nil && matched {
			return true
		}
	}
	return false
}

// callRateLimiter is a sliding-window limiter shared by outbound dials and
// call transfers. A limit of zero disables limiting.
type callRateLimiter struct {
	mu   sync.Mutex
	hits []time.Time
}

func (l *callRateLimiter) allow(limit int, window time.Duration, now time.Time) bool {
	if limit <= 0 {
		return true
	}
	if window <= 0 {
		window = time.Minute
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-window)
	kept := l.hits[:0]
	for _, hit := range l.hits {
		if hit.After(cutoff) {
			kept = append(kept, hit)
		}
	}
	l.hits = kept
	if len(l.hits) >= limit {
		return false
	}
	l.hits = append(l.hits, now)
	return true
}

func matchPattern(pattern, streamKey string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" || pattern == "*" {
		return true
	}
	matched, err := path.Match(pattern, streamKey)
	return err == nil && matched
}

// redactEndpoint keeps scheme, host, and path while removing userinfo, query
// strings, and fragments that may carry credentials.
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

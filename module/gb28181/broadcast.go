package gb28181

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/emiago/sipgo/sip"
	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	sipmod "github.com/im-pingo/liveforge/module/sip"
	"github.com/im-pingo/liveforge/pkg/portalloc"
	"github.com/im-pingo/liveforge/pkg/sdp"
	pionrtp "github.com/pion/rtp/v2"
)

var (
	// ErrVoiceBroadcastDisabled is returned when voice broadcast is not enabled.
	ErrVoiceBroadcastDisabled = errors.New("gb28181 voice broadcast is disabled")
	// ErrVoiceBroadcastChannelNotFound is returned when the target channel is unknown.
	ErrVoiceBroadcastChannelNotFound = errors.New("voice broadcast channel not found")
	// ErrVoiceBroadcastTTSFailed marks text-to-speech backend failures.
	ErrVoiceBroadcastTTSFailed = errors.New("voice broadcast TTS synthesis failed")
	// ErrVoiceBroadcastTimeout means the device did not send its audio INVITE in time.
	ErrVoiceBroadcastTimeout = errors.New("voice broadcast timed out waiting for device INVITE")
	// ErrVoiceBroadcastRejected means the device INVITE offer was not acceptable.
	ErrVoiceBroadcastRejected = errors.New("voice broadcast rejected by device")
	// ErrVoiceBroadcastCanceled means the broadcast was stopped or replaced.
	ErrVoiceBroadcastCanceled = errors.New("voice broadcast canceled")
)

// VoiceBroadcastSnapshot describes an in-flight voice broadcast.
type VoiceBroadcastSnapshot struct {
	ID         string    `json:"id,omitempty"`
	DeviceID   string    `json:"device_id"`
	ChannelID  string    `json:"channel_id"`
	Text       string    `json:"text,omitempty"`
	Codec      string    `json:"codec"`
	AudioBytes int       `json:"audio_bytes"`
	DurationMS int64     `json:"duration_ms"`
	State      string    `json:"state"`
	FramesSent uint64    `json:"frames_sent"`
	StartedAt  time.Time `json:"started_at"`
	LastError  string    `json:"last_error,omitempty"`
}

type broadcastOutcome struct {
	session *broadcastSession
	err     error
}

type pendingBroadcast struct {
	channelID  string
	deviceID   string
	deviceHost string
	text       string
	pcm        []int16
	createdAt  time.Time
	outcome    chan broadcastOutcome
}

// broadcastManager owns GB28181 platform-to-device voice broadcast sessions.
// It sends a Broadcast Notify, waits for the device audio INVITE, and streams
// G.711 RTP audio to the device's offered port.
type broadcastManager struct {
	cfg        config.GB28181VoiceBroadcastConfig
	sipService sipmod.SIPService
	registry   *DeviceRegistry
	ports      *portalloc.PortAllocator
	prefix     string
	tts        *ttsClient

	mu       sync.Mutex
	pending  map[string]*pendingBroadcast
	active   map[string]*broadcastSession
	byCallID map[string]*broadcastSession

	sn        atomic.Uint64
	started   atomic.Uint64
	completed atomic.Uint64
	failed    atomic.Uint64
}

func newBroadcastManager(
	cfg config.GB28181VoiceBroadcastConfig,
	sipService sipmod.SIPService,
	registry *DeviceRegistry,
	ports *portalloc.PortAllocator,
	prefix string,
) *broadcastManager {
	return &broadcastManager{
		cfg:        cfg,
		sipService: sipService,
		registry:   registry,
		ports:      ports,
		prefix:     prefix,
		tts:        newTTSClient(),
		pending:    make(map[string]*pendingBroadcast),
		active:     make(map[string]*broadcastSession),
		byCallID:   make(map[string]*broadcastSession),
	}
}

// Broadcast synthesizes or decodes audio and starts a voice broadcast toward
// the requested channel. It returns once the device accepts the audio INVITE;
// audio streaming continues in the background until the audio ends or the
// device sends BYE.
func (m *broadcastManager) Broadcast(ctx context.Context, req core.VoiceBroadcastRequest) (core.VoiceBroadcastResult, error) {
	if m == nil || !m.cfg.Enabled {
		return core.VoiceBroadcastResult{}, ErrVoiceBroadcastDisabled
	}
	if m.registry == nil || m.ports == nil || m.sipService == nil {
		return core.VoiceBroadcastResult{}, errors.New("gb28181 voice broadcast dependencies are not ready")
	}
	channelID, device, err := m.resolveTarget(req)
	if err != nil {
		return core.VoiceBroadcastResult{}, err
	}
	if _, ok := normalizeBroadcastCodec(m.cfg.Codec); !ok {
		return core.VoiceBroadcastResult{}, fmt.Errorf("%w: unsupported codec %q", ErrVoiceBroadcastInvalid, m.cfg.Codec)
	}
	pcm, err := m.buildAudio(ctx, req)
	if err != nil {
		return core.VoiceBroadcastResult{}, err
	}

	pending := &pendingBroadcast{
		channelID:  channelID,
		deviceID:   device.DeviceID,
		deviceHost: extractIP(device.RemoteAddr),
		text:       strings.TrimSpace(req.Text),
		pcm:        pcm,
		createdAt:  time.Now(),
		outcome:    make(chan broadcastOutcome, 1),
	}
	if oldActive := m.registerPending(pending); oldActive != nil {
		oldActive.terminate(false)
	}

	notifyCtx, cancelNotify := context.WithTimeout(ctx, broadcastNotifyTimeout)
	notifyErr := sendSIPMessage(notifyCtx, m.sipService, device, channelID,
		BuildBroadcastNotify(int(m.sn.Add(1)), m.sipService.ServerID(), channelID)) // #nosec G115 -- per-process message counter, cannot reach MaxInt
	cancelNotify()
	if notifyErr != nil {
		m.cancelPending(pending)
		m.failed.Add(1)
		return core.VoiceBroadcastResult{}, fmt.Errorf("send broadcast notify: %w", notifyErr)
	}

	timeout := m.cfg.InviteTimeout
	if timeout <= 0 {
		timeout = defaultBroadcastInviteTimeout
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case out := <-pending.outcome:
		if out.err != nil {
			return core.VoiceBroadcastResult{}, out.err
		}
		m.started.Add(1)
		return out.session.result(), nil
	case <-timer.C:
		if m.cancelPending(pending) {
			m.failed.Add(1)
			return core.VoiceBroadcastResult{}, ErrVoiceBroadcastTimeout
		}
		// The device claimed the pending broadcast before the deadline; the
		// outcome will be delivered by the INVITE handler.
		out := <-pending.outcome
		if out.err != nil {
			return core.VoiceBroadcastResult{}, out.err
		}
		m.started.Add(1)
		return out.session.result(), nil
	case <-ctx.Done():
		if m.cancelPending(pending) {
			m.failed.Add(1)
			return core.VoiceBroadcastResult{}, ctx.Err()
		}
		go func() {
			out := <-pending.outcome
			if out.session != nil {
				out.session.terminate(false)
			}
		}()
		return core.VoiceBroadcastResult{}, ctx.Err()
	}
}

const (
	defaultBroadcastInviteTimeout = 10 * time.Second
	broadcastNotifyTimeout        = 5 * time.Second
	broadcastFrameInterval        = 20 * time.Millisecond
	broadcastFinalHold            = 100 * time.Millisecond
)

func (m *broadcastManager) resolveTarget(req core.VoiceBroadcastRequest) (string, *Device, error) {
	if channelID := strings.TrimSpace(req.ChannelID); channelID != "" {
		return m.channelTarget(channelID)
	}
	if streamKey := strings.TrimSpace(req.StreamKey); streamKey != "" {
		channelID, device, err := m.channelTarget(channelIDFromStreamKey(m.prefix, streamKey))
		if err == nil || strings.TrimSpace(req.DeviceID) == "" {
			return channelID, device, err
		}
		// A custom stream key may not map to a channel ID; fall back to the
		// device when the caller supplied one.
	}
	if deviceID := strings.TrimSpace(req.DeviceID); deviceID != "" {
		if device, channel := m.registry.FindChannel(deviceID); device != nil && channel != nil {
			return deviceID, device, nil
		}
		device := m.registry.Get(deviceID)
		if device == nil {
			return "", nil, fmt.Errorf("%w: %s", ErrVoiceBroadcastChannelNotFound, deviceID)
		}
		channels := make([]string, 0, len(device.Channels))
		for id := range device.Channels {
			channels = append(channels, id)
		}
		sort.Strings(channels)
		if len(channels) == 0 {
			return "", nil, fmt.Errorf("%w: device %s has no channels", ErrVoiceBroadcastChannelNotFound, deviceID)
		}
		return channels[0], device, nil
	}
	return "", nil, fmt.Errorf("%w: channel_id, stream_key or device_id is required", ErrVoiceBroadcastInvalid)
}

func (m *broadcastManager) channelTarget(channelID string) (string, *Device, error) {
	device, channel := m.registry.FindChannel(channelID)
	if device == nil || channel == nil {
		return "", nil, fmt.Errorf("%w: %s", ErrVoiceBroadcastChannelNotFound, channelID)
	}
	return channelID, device, nil
}

func channelIDFromStreamKey(prefix, streamKey string) string {
	streamKey = strings.TrimSpace(streamKey)
	if prefix != "" && strings.HasPrefix(streamKey, prefix+"/") {
		return strings.TrimPrefix(streamKey, prefix+"/")
	}
	if idx := strings.LastIndex(streamKey, "/"); idx >= 0 && idx+1 < len(streamKey) {
		return streamKey[idx+1:]
	}
	return streamKey
}

func (m *broadcastManager) buildAudio(ctx context.Context, req core.VoiceBroadcastRequest) ([]int16, error) {
	var (
		pcm []int16
		err error
	)
	if len(req.Audio) > 0 {
		pcm, err = decodeBroadcastAudio(req.Audio, req.ContentType)
		if err != nil {
			return nil, err
		}
	} else if text := strings.TrimSpace(req.Text); text != "" {
		if max := m.cfg.MaxTextLength; max > 0 && utf8.RuneCountInString(text) > max {
			return nil, fmt.Errorf("%w: text exceeds %d characters", ErrVoiceBroadcastInvalid, max)
		}
		if m.tts == nil {
			return nil, fmt.Errorf("%w: TTS client is not configured", ErrVoiceBroadcastTTSFailed)
		}
		audio, contentType, synthErr := m.tts.synthesize(ctx, m.cfg, text)
		if synthErr != nil {
			return nil, synthErr
		}
		pcm, err = decodeBroadcastAudio(audio, contentType)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrVoiceBroadcastTTSFailed, err)
		}
	} else {
		return nil, fmt.Errorf("%w: text or audio is required", ErrVoiceBroadcastInvalid)
	}
	if len(pcm) == 0 {
		return nil, fmt.Errorf("%w: decoded audio is empty", ErrVoiceBroadcastInvalid)
	}
	if max := m.cfg.MaxAudioDuration; max > 0 {
		maxSamples := int(max.Seconds() * broadcastSampleRate)
		if maxSamples > 0 && len(pcm) > maxSamples {
			pcm = pcm[:maxSamples]
		}
	}
	return pcm, nil
}

func (m *broadcastManager) registerPending(p *pendingBroadcast) *broadcastSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	if old := m.pending[p.channelID]; old != nil {
		delete(m.pending, p.channelID)
		select {
		case old.outcome <- broadcastOutcome{err: ErrVoiceBroadcastCanceled}:
		default:
		}
	}
	m.pending[p.channelID] = p
	return m.active[p.channelID]
}

func (m *broadcastManager) cancelPending(p *pendingBroadcast) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending[p.channelID] != p {
		return false
	}
	delete(m.pending, p.channelID)
	return true
}

func (m *broadcastManager) claimPending(p *pendingBroadcast) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending[p.channelID] != p {
		return false
	}
	delete(m.pending, p.channelID)
	return true
}

func (m *broadcastManager) activate(p *pendingBroadcast, s *broadcastSession) {
	m.mu.Lock()
	m.active[s.channelID] = s
	if s.callID != "" {
		m.byCallID[s.callID] = s
	}
	m.mu.Unlock()
	select {
	case p.outcome <- broadcastOutcome{session: s}:
	default:
	}
}

func (m *broadcastManager) failPending(p *pendingBroadcast, err error) {
	m.failed.Add(1)
	m.setLastError(err)
	select {
	case p.outcome <- broadcastOutcome{err: err}:
	default:
	}
}

func (m *broadcastManager) removeSession(s *broadcastSession) {
	m.mu.Lock()
	if m.active[s.channelID] == s {
		delete(m.active, s.channelID)
	}
	if s.callID != "" && m.byCallID[s.callID] == s {
		delete(m.byCallID, s.callID)
	}
	m.mu.Unlock()
}

// handleInvite claims an incoming audio INVITE that matches a pending
// broadcast. It returns true when the INVITE belongs to a broadcast.
func (m *broadcastManager) handleInvite(req *sip.Request, tx sip.ServerTransaction) bool {
	if m == nil || !m.cfg.Enabled || req == nil || tx == nil || len(req.Body()) == 0 {
		return false
	}
	offer, err := sdp.Parse(req.Body())
	if err != nil {
		return false
	}
	audio := findAudioMedia(offer)
	if audio == nil {
		return false
	}
	fromUser := ""
	if from := req.From(); from != nil {
		fromUser = from.Address.User
	}
	toUser := ""
	if to := req.To(); to != nil {
		toUser = to.Address.User
	}
	sourceHost := extractIP(req.Source())
	subjectChannel := broadcastSubjectChannel(req)

	m.mu.Lock()
	var pending *pendingBroadcast
	for _, candidate := range []string{subjectChannel, toUser, fromUser} {
		if candidate == "" {
			continue
		}
		p := m.pending[candidate]
		if p == nil {
			continue
		}
		if fromUser == p.deviceID || fromUser == p.channelID || (p.deviceHost != "" && sourceHost == p.deviceHost) {
			pending = p
			break
		}
	}
	m.mu.Unlock()
	if pending == nil {
		return false
	}

	claimServerTransaction(tx)
	if !m.claimPending(pending) {
		respondSIPError(tx, req, 480, "Temporarily Unavailable")
		return true
	}
	codec, ok := broadcastCodecFromOffer(audio, m.cfg.Codec)
	if !ok {
		m.failPending(pending, fmt.Errorf("%w: offer has no supported G.711 audio codec", ErrVoiceBroadcastRejected))
		respondSIPError(tx, req, 488, "Not Acceptable Here")
		return true
	}
	remote := broadcastRemoteAddr(offer, audio, req.Source())
	if remote == nil {
		m.failPending(pending, fmt.Errorf("%w: offer has no usable media address", ErrVoiceBroadcastRejected))
		respondSIPError(tx, req, 488, "Not Acceptable Here")
		return true
	}
	pair, err := m.ports.AllocateBoundUDPPair("udp", nil)
	if err != nil {
		m.failPending(pending, fmt.Errorf("allocate voice broadcast ports: %w", err))
		respondSIPError(tx, req, 500, "Internal Server Error")
		return true
	}
	ssrc, err := randomBroadcastSSRC()
	if err != nil {
		closeBoundUDPPair(pair)
		m.ports.Free(pair.RTPPort, pair.RTCPPort)
		m.failPending(pending, fmt.Errorf("generate voice broadcast SSRC: %w", err))
		respondSIPError(tx, req, 500, "Internal Server Error")
		return true
	}
	pcm := pending.pcm
	encoded := encodeBroadcastG711(pcm, codec)
	frames := splitBroadcastFrames(encoded, codec)
	session := &broadcastSession{
		manager:    m,
		callID:     getCallID(req),
		channelID:  pending.channelID,
		deviceID:   pending.deviceID,
		text:       pending.text,
		codec:      codec,
		ssrc:       ssrc,
		pair:       pair,
		localPort:  pair.RTPPort,
		remote:     remote,
		frames:     frames,
		audioBytes: len(frames) * broadcastFrameBytes,
		durationMS: int64(len(pcm)) * 1000 / broadcastSampleRate,
		invite:     req,
		startedAt:  time.Now(),
	}
	session.ctx, session.cancel = context.WithCancel(context.Background())
	session.done = make(chan struct{})

	localIP := getLocalIP()
	if localIP == "" || localIP == "0.0.0.0" {
		if addr, ok := pair.RTPConn.LocalAddr().(*net.UDPAddr); ok && addr.IP != nil {
			localIP = addr.IP.String()
		}
	}
	response := sip.NewResponseFromRequest(req, 200, "OK", buildBroadcastSDP(localIP, pair.RTPPort, codec, ssrc))
	response.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	ensureResponseToTag(response)
	session.response = response
	if err := tx.Respond(response); err != nil {
		closeBoundUDPPair(pair)
		m.ports.Free(pair.RTPPort, pair.RTCPPort)
		m.failPending(pending, fmt.Errorf("send voice broadcast answer: %w", err))
		return true
	}
	go session.run()
	m.activate(pending, session)
	slog.Info("voice broadcast started", "module", "gb28181",
		"channel", session.channelID, "device", session.deviceID,
		"codec", codec.name, "duration_ms", session.durationMS)
	return true
}

// handleBye terminates the broadcast dialog ended by the device.
func (m *broadcastManager) handleBye(callID string) bool {
	if m == nil || callID == "" {
		return false
	}
	m.mu.Lock()
	s := m.byCallID[callID]
	m.mu.Unlock()
	if s == nil {
		return false
	}
	s.terminate(true)
	select {
	case <-s.done:
	case <-time.After(time.Second):
	}
	slog.Info("voice broadcast ended by BYE", "module", "gb28181",
		"channel", s.channelID, "device", s.deviceID)
	return true
}

// Stop terminates a pending or active broadcast for a channel.
func (m *broadcastManager) Stop(channelID string) bool {
	if m == nil || channelID == "" {
		return false
	}
	m.mu.Lock()
	pending := m.pending[channelID]
	if pending != nil {
		delete(m.pending, channelID)
	}
	active := m.active[channelID]
	m.mu.Unlock()
	stopped := false
	if pending != nil {
		select {
		case pending.outcome <- broadcastOutcome{err: ErrVoiceBroadcastCanceled}:
		default:
		}
		stopped = true
	}
	if active != nil {
		active.terminate(false)
		stopped = true
	}
	return stopped
}

// List returns active and pending broadcasts ordered by start time.
func (m *broadcastManager) List() []VoiceBroadcastSnapshot {
	if m == nil {
		return []VoiceBroadcastSnapshot{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]VoiceBroadcastSnapshot, 0, len(m.pending)+len(m.active))
	codec, _ := normalizeBroadcastCodec(m.cfg.Codec)
	for _, p := range m.pending {
		frames := (len(p.pcm) + broadcastFrameSamples - 1) / broadcastFrameSamples
		out = append(out, VoiceBroadcastSnapshot{
			DeviceID:   p.deviceID,
			ChannelID:  p.channelID,
			Text:       p.text,
			Codec:      codec.name,
			AudioBytes: frames * broadcastFrameBytes,
			DurationMS: int64(len(p.pcm)) * 1000 / broadcastSampleRate,
			State:      "inviting",
			StartedAt:  p.createdAt,
		})
	}
	for _, s := range m.active {
		out = append(out, s.snapshot())
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].ChannelID < out[j].ChannelID
		}
		return out[i].StartedAt.Before(out[j].StartedAt)
	})
	return out
}

// Close stops all pending and active broadcasts.
func (m *broadcastManager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	pending := make([]*pendingBroadcast, 0, len(m.pending))
	for _, p := range m.pending {
		pending = append(pending, p)
	}
	m.pending = make(map[string]*pendingBroadcast)
	active := make([]*broadcastSession, 0, len(m.active))
	for _, s := range m.active {
		active = append(active, s)
	}
	m.active = make(map[string]*broadcastSession)
	m.byCallID = make(map[string]*broadcastSession)
	m.mu.Unlock()
	for _, p := range pending {
		select {
		case p.outcome <- broadcastOutcome{err: ErrVoiceBroadcastCanceled}:
		default:
		}
	}
	for _, s := range active {
		s.terminate(false)
	}
	for _, s := range active {
		select {
		case <-s.done:
		case <-time.After(2 * time.Second):
		}
	}
}

func (m *broadcastManager) recordCompleted() { m.completed.Add(1) }

func (m *broadcastManager) setLastError(err error) {
	if m == nil || err == nil {
		return
	}
	slog.Debug("voice broadcast error", "module", "gb28181", "error", err)
}

// --- broadcast session ---

type broadcastSession struct {
	manager    *broadcastManager
	callID     string
	channelID  string
	deviceID   string
	text       string
	codec      broadcastCodec
	ssrc       uint32
	pair       *portalloc.BoundUDPPair
	localPort  int
	remote     *net.UDPAddr
	frames     [][]byte
	audioBytes int
	durationMS int64
	invite     *sip.Request
	response   *sip.Response
	startedAt  time.Time

	ctx        context.Context
	cancel     context.CancelFunc
	done       chan struct{}
	peerEnded  atomic.Bool
	canceled   atomic.Bool
	framesSent atomic.Uint64
	state      atomic.Value
	lastError  atomic.Value
}

func (s *broadcastSession) setState(state string) { s.state.Store(state) }

func (s *broadcastSession) stateString() string {
	value, _ := s.state.Load().(string)
	return value
}

func (s *broadcastSession) setError(err error) {
	if err == nil {
		return
	}
	s.lastError.Store(err.Error())
}

func (s *broadcastSession) errorString() string {
	value, _ := s.lastError.Load().(string)
	return value
}

func (s *broadcastSession) terminate(peerEnded bool) {
	if s == nil {
		return
	}
	if peerEnded {
		s.peerEnded.Store(true)
	} else {
		s.canceled.Store(true)
	}
	if s.cancel != nil {
		s.cancel()
	}
}

func (s *broadcastSession) result() core.VoiceBroadcastResult {
	state := s.stateString()
	if state == "" {
		state = "streaming"
	}
	return core.VoiceBroadcastResult{
		ID:         s.callID,
		DeviceID:   s.deviceID,
		ChannelID:  s.channelID,
		Text:       s.text,
		Codec:      s.codec.name,
		AudioBytes: s.audioBytes,
		DurationMS: s.durationMS,
		State:      state,
	}
}

func (s *broadcastSession) snapshot() VoiceBroadcastSnapshot {
	return VoiceBroadcastSnapshot{
		ID:         s.callID,
		DeviceID:   s.deviceID,
		ChannelID:  s.channelID,
		Text:       s.text,
		Codec:      s.codec.name,
		AudioBytes: s.audioBytes,
		DurationMS: s.durationMS,
		State:      s.stateString(),
		FramesSent: s.framesSent.Load(),
		StartedAt:  s.startedAt,
		LastError:  s.errorString(),
	}
}

func (s *broadcastSession) run() {
	defer close(s.done)
	defer s.cleanup()
	s.setState("streaming")
	err := s.stream()
	switch {
	case s.peerEnded.Load():
		s.setState("stopped")
	case s.canceled.Load() || errors.Is(err, context.Canceled):
		s.setState("stopped")
	case err != nil:
		s.setError(err)
		s.setState("failed")
	default:
		s.setState("completed")
	}
}

func (s *broadcastSession) stream() error {
	if len(s.frames) == 0 {
		return errors.New("voice broadcast has no audio frames")
	}
	ticker := time.NewTicker(broadcastFrameInterval)
	defer ticker.Stop()
	var seq uint16
	var timestamp uint32
	for i, payload := range s.frames {
		if i == 0 {
			if err := s.ctx.Err(); err != nil {
				return err
			}
		} else {
			select {
			case <-s.ctx.Done():
				return s.ctx.Err()
			case <-ticker.C:
			}
		}
		packet := pionrtp.Packet{
			Header: pionrtp.Header{
				Version:        2,
				PayloadType:    s.codec.payloadType,
				SequenceNumber: seq,
				Timestamp:      timestamp,
				SSRC:           s.ssrc,
				Marker:         i == 0,
			},
			Payload: payload,
		}
		raw, err := packet.Marshal()
		if err != nil {
			return fmt.Errorf("marshal voice broadcast RTP: %w", err)
		}
		if _, err := s.pair.RTPConn.WriteToUDP(raw, s.remote); err != nil {
			if s.ctx.Err() != nil {
				return s.ctx.Err()
			}
			return fmt.Errorf("send voice broadcast RTP: %w", err)
		}
		seq++
		timestamp += broadcastFrameSamples
		s.framesSent.Add(1)
	}
	// Hold the dialog briefly so the device finishes playing the final frame
	// before BYE releases the media port.
	select {
	case <-s.ctx.Done():
		return s.ctx.Err()
	case <-time.After(broadcastFinalHold):
	}
	return nil
}

func (s *broadcastSession) cleanup() {
	if !s.peerEnded.Load() {
		s.sendBYE()
	}
	if s.pair != nil {
		closeBoundUDPPair(s.pair)
	}
	if s.manager != nil {
		if s.manager.ports != nil && s.localPort > 0 {
			s.manager.ports.Free(s.localPort, s.localPort+1)
		}
		if s.stateString() == "completed" {
			s.manager.recordCompleted()
		}
		s.manager.removeSession(s)
	}
}

func (s *broadcastSession) sendBYE() {
	dialog := newUASDialog(s.invite, s.response)
	if dialog == nil || s.manager == nil || s.manager.sipService == nil {
		return
	}
	req := dialog.buildBYE()
	if req == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), dialogTerminationTimeout)
	defer cancel()
	if _, err := s.manager.sipService.SendRequest(ctx, req); err != nil {
		slog.Debug("failed to send voice broadcast BYE", "module", "gb28181",
			"channel", s.channelID, "device", s.deviceID, "error", err)
	}
}

// --- helpers ---

func findAudioMedia(offer *sdp.SessionDescription) *sdp.MediaDescription {
	if offer == nil {
		return nil
	}
	for _, media := range offer.Media {
		if media != nil && strings.EqualFold(media.Type, "audio") && strings.EqualFold(media.Proto, "RTP/AVP") {
			return media
		}
	}
	return nil
}

func broadcastCodecFromOffer(audio *sdp.MediaDescription, configured string) (broadcastCodec, bool) {
	preferred, ok := normalizeBroadcastCodec(configured)
	if !ok {
		preferred = broadcastCodecPCMA()
	}
	for _, pt := range audio.Formats {
		if pt == int(preferred.payloadType) {
			return preferred, true
		}
	}
	for _, pt := range audio.Formats {
		switch pt {
		case 8:
			return broadcastCodecPCMA(), true
		case 0:
			return broadcastCodecPCMU(), true
		}
	}
	for _, pt := range audio.Formats {
		info := audio.RTPMap(pt)
		if info == nil {
			continue
		}
		switch strings.ToUpper(info.EncodingName) {
		case "PCMA":
			return broadcastCodecPCMA(), true
		case "PCMU":
			return broadcastCodecPCMU(), true
		}
	}
	return preferred, false
}

func broadcastRemoteAddr(offer *sdp.SessionDescription, audio *sdp.MediaDescription, source string) *net.UDPAddr {
	if audio == nil || audio.Port <= 0 || audio.Port > 65535 {
		return nil
	}
	ip := ""
	if audio.Connection != nil && audio.Connection.Address != "" {
		ip = audio.Connection.Address
	} else if offer != nil && offer.Connection != nil && offer.Connection.Address != "" {
		ip = offer.Connection.Address
	}
	parsed := net.ParseIP(ip)
	if parsed == nil || parsed.IsUnspecified() {
		parsed = net.ParseIP(extractIP(source))
	}
	if parsed == nil {
		return nil
	}
	return &net.UDPAddr{IP: parsed, Port: audio.Port}
}

func broadcastSubjectChannel(req *sip.Request) string {
	header := req.GetHeader("Subject")
	if header == nil {
		return ""
	}
	value := strings.TrimSpace(header.Value())
	if value == "" {
		return ""
	}
	if idx := strings.IndexAny(value, ":,"); idx >= 0 {
		value = value[:idx]
	}
	return strings.Trim(value, "<> ")
}

func buildBroadcastSDP(localIP string, port int, codec broadcastCodec, ssrc uint32) []byte {
	return []byte(fmt.Sprintf(
		"v=0\r\no=- 0 0 IN IP4 %s\r\ns=LiveForge\r\nc=IN IP4 %s\r\nt=0 0\r\nm=audio %d RTP/AVP %d\r\na=sendonly\r\na=rtpmap:%d %s/8000\r\na=ssrc:%d\r\n",
		localIP, localIP, port, codec.payloadType, codec.payloadType, codec.rtpmapName, ssrc,
	))
}

func randomBroadcastSSRC() (uint32, error) {
	var raw [4]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return 0, err
	}
	ssrc := binary.BigEndian.Uint32(raw[:])
	if ssrc == 0 {
		ssrc = 1
	}
	return ssrc, nil
}

func claimServerTransaction(tx sip.ServerTransaction) {
	if claimer, ok := tx.(interface{ Claim() }); ok {
		claimer.Claim()
	}
}

func respondSIPError(tx sip.ServerTransaction, req *sip.Request, status int, reason string) {
	_ = tx.Respond(sip.NewResponseFromRequest(req, status, reason, nil))
}

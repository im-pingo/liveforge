package voiceai

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/im-pingo/liveforge/pkg/util"
)

// audioBridge is implemented by the SIP gateway module. It is declared here
// so the voice module depends on the behavior it needs, not the gateway type.
type audioBridge interface {
	PlayAudio(streamKey string, payload []byte) bool
	ClearPlayback(streamKey string)
}

// outboundDialer is implemented by the SIP gateway module. Outbound calls
// publish the remote side into a stream and accept playback audio, which is
// the duplex shape the bridge needs.
type outboundDialer interface {
	DialInteractive(ctx context.Context, targetURI, streamKey string) (string, error)
	Hangup(callID string) error
}

// dtmfSender is implemented by the SIP gateway module.
type dtmfSender interface {
	SendDTMF(ctx context.Context, callID, digit string, duration time.Duration) error
}

// transferer is implemented by the SIP gateway module.
type transferer interface {
	Transfer(ctx context.Context, callID, target string) error
}

const (
	voiceSampleRate = 8000
	minReconnect    = time.Second
	maxReconnect    = 30 * time.Second
)

// bridge taps one publishing call and keeps one duplex WebSocket to the voice
// backend for its lifetime. The WebSocket is re-established with bounded
// exponential backoff while the call stays up.
type bridge struct {
	module      *Module
	stream      *core.Stream
	key         string
	publisherID string
	callID      string
	direction   string
	cfg         config.VoiceAIConfig

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	onDone func()

	startedAt time.Time
	codec     avframe.CodecType
	decoder   callDecoder
	encoder   callEncoder
	vad       *vadState
	recorder  *callRecorder
	audio     chan []byte
	control   chan []byte
	writeMu   sync.Mutex

	connected  atomic.Bool
	reconnects atomic.Uint64
	framesSent atomic.Uint64
}

type startMessage struct {
	Type       string `json:"type"`
	StreamKey  string `json:"stream_key"`
	CallID     string `json:"call_id,omitempty"`
	Direction  string `json:"direction"`
	Codec      string `json:"codec"`
	SampleRate int    `json:"sample_rate"`
	Channels   int    `json:"channels"`
	Format     string `json:"format"`
	Resume     bool   `json:"resume,omitempty"`
	AIGCNotice string `json:"aigc_notice,omitempty"`
}

type controlMessage struct {
	Type       string `json:"type"`
	Digit      string `json:"digit,omitempty"`
	DurationMS int    `json:"duration_ms,omitempty"`
	Target     string `json:"target,omitempty"`
}

func newBridge(m *Module, stream *core.Stream, key, publisherID string, cfg config.VoiceAIConfig) *bridge {
	ctx, cancel := context.WithCancel(m.ctx)
	return &bridge{
		module:      m,
		stream:      stream,
		key:         key,
		publisherID: publisherID,
		direction:   "inbound",
		cfg:         cfg,
		ctx:         ctx,
		cancel:      cancel,
		done:        make(chan struct{}),
		startedAt:   time.Now().UTC(),
		audio:       make(chan []byte, cfg.QueueSize),
		control:     make(chan []byte, 16),
	}
}

func (b *bridge) stop() { b.cancel() }

func (b *bridge) wait() { <-b.done }

func (b *bridge) run() {
	defer close(b.done)
	if b.onDone != nil {
		defer b.onDone()
	}
	defer b.cancel()
	defer b.module.finishBridgeQuota(b)

	snapshot, ok := b.stream.WaitForStartup(b.ctx)
	if !ok {
		return
	}
	codec := snapshot.MediaInfo.AudioCodec
	decoder, err := newCallDecoder(codec)
	if err != nil {
		b.module.setLastError(err.Error())
		return
	}
	defer decoder.Close()
	encoder, err := newCallEncoder(codec)
	if err != nil {
		b.module.setLastError(err.Error())
		return
	}
	defer encoder.Close()
	b.codec = codec
	b.decoder = decoder
	b.encoder = encoder
	if b.cfg.VAD.Enabled {
		b.vad = newVADState(b.cfg.VAD)
	}
	if b.cfg.Recording.Enabled {
		if b.module.recordingAllowed(b.key) {
			recorder, err := newCallRecorder(b.cfg.Recording.Dir, b.cfg.Recording.MaxDuration, b.cfg.Recording.Retention)
			if err != nil {
				b.module.setLastError("voiceai recording: " + err.Error())
			} else {
				b.recorder = recorder
			}
		} else {
			b.module.consentSkips.Add(1)
		}
	}
	defer b.finishRecording()

	reader := b.stream.RingBuffer().NewReaderAt(snapshot.LiveCursor)
	defer reader.Close()

	pumpDone := make(chan struct{})
	go func() {
		defer close(pumpDone)
		b.pump(reader, codec)
	}()
	b.playNotice(encoder)
	b.drainAudio()
	sessionDone := make(chan struct{})
	go func() {
		defer close(sessionDone)
		b.sessions()
	}()

	select {
	case <-b.ctx.Done():
	case <-pumpDone:
	case <-sessionDone:
	}
}

// pump reads call audio and hands PCM to the active backend session. Audio is
// dropped when no session is consuming it; the backend receives live audio
// only and must re-establish state after resume.
func (b *bridge) pump(reader *util.RingReader[*avframe.AVFrame], codec avframe.CodecType) {
	defer b.cancel()
	for {
		frame, ok, readErr := core.ReadFrameContext(b.ctx, reader)
		if readErr != nil {
			if errors.Is(readErr, core.ErrReaderOverwritten) {
				b.module.dropped.Add(1)
				continue
			}
			b.module.setLastError("voiceai reader: " + readErr.Error())
			return
		}
		if !ok {
			return
		}
		if frame.MediaType != avframe.MediaTypeAudio || frame.Codec != codec {
			continue
		}
		pcm, decodeErr := b.decoder.Decode(frame.Payload)
		if decodeErr != nil || len(pcm) == 0 {
			continue
		}
		b.recorder.write(pcm)
		b.detectSpeech(pcm)
		select {
		case b.audio <- pcm:
		default:
			b.module.dropped.Add(1)
		}
	}
}

// detectSpeech emits speech edges and clears queued playback on barge-in.
func (b *bridge) detectSpeech(pcm []byte) {
	if b.vad == nil {
		return
	}
	started, ended := b.vad.process(pcm)
	if started {
		b.module.speechStarts.Add(1)
		bargeIn := b.cfg.VAD.BargeIn
		if bargeIn && b.module.gateway != nil {
			b.module.gateway.ClearPlayback(b.key)
			b.module.bargeIns.Add(1)
		}
		b.sendControl(map[string]any{"type": "speech_start", "barge_in": bargeIn})
	}
	if ended {
		b.sendControl(map[string]any{"type": "speech_end"})
	}
}

// sendControl queues one backend text message. Control messages are dropped
// when no connection is draining them instead of delaying call audio.
func (b *bridge) sendControl(value any) {
	data, err := json.Marshal(value)
	if err != nil {
		return
	}
	select {
	case b.control <- data:
	default:
	}
}

// sessions keeps one backend WebSocket alive for the life of the call. A
// failed dial or a dropped connection retries with exponential backoff until
// the call ends, the backend sends stop, or reconnect is disabled.
func (b *bridge) sessions() {
	backoff := minReconnect
	maxDelay := b.cfg.ReconnectMax
	if maxDelay <= 0 {
		maxDelay = maxReconnect
	}
	resume := false
	for {
		if b.ctx.Err() != nil {
			return
		}
		connected := b.session(resume)
		if b.ctx.Err() != nil {
			return
		}
		if !b.cfg.Reconnect {
			b.cancel()
			return
		}
		if connected {
			backoff = minReconnect
			resume = true
		}
		b.module.reconnects.Add(1)
		b.reconnects.Add(1)
		b.drainAudio()
		b.module.setLastError("voiceai: reconnecting to the voice backend")
		select {
		case <-time.After(backoff):
		case <-b.ctx.Done():
			return
		}
		if next := backoff * 2; next < maxDelay {
			backoff = next
		} else {
			backoff = maxDelay
		}
	}
}

// session runs one backend connection until it fails or the call ends. It
// reports whether the connection was established.
func (b *bridge) session(resume bool) bool {
	dialCtx, cancelDial := context.WithTimeout(b.ctx, b.cfg.Timeout)
	conn, _, err := websocket.Dial(dialCtx, b.cfg.Endpoint, &websocket.DialOptions{HTTPHeader: headerFromMap(b.cfg.Headers)}) //nolint:bodyclose // the websocket library owns the upgrade response body
	cancelDial()
	if err != nil {
		if b.ctx.Err() == nil {
			b.module.setLastError("voiceai dial: " + err.Error())
			slog.Warn("voice backend dial failed", "module", "voiceai", "stream", b.key, "error", err)
		}
		return false
	}
	defer b.closeConn(conn)
	conn.SetReadLimit(b.cfg.MaxMessageBytes)

	if err := b.writeJSON(conn, startMessage{
		Type:       "start",
		StreamKey:  b.key,
		CallID:     b.callID,
		Direction:  b.direction,
		Codec:      b.codec.String(),
		SampleRate: voiceSampleRate,
		Channels:   1,
		Format:     "pcm_s16le",
		Resume:     resume,
		AIGCNotice: b.noticeText(),
	}); err != nil {
		if b.ctx.Err() == nil {
			b.module.setLastError("voiceai start: " + err.Error())
		}
		return false
	}

	b.connected.Store(true)
	defer b.connected.Store(false)

	sessCtx, sessCancel := context.WithCancel(b.ctx)
	defer sessCancel()
	go func() {
		defer sessCancel()
		b.writeLoop(sessCtx, conn)
	}()
	b.readLoop(sessCtx, conn)
	return true
}

func (b *bridge) drainAudio() {
	for {
		select {
		case <-b.audio:
		default:
			return
		}
	}
}

func (b *bridge) writeLoop(ctx context.Context, conn *websocket.Conn) {
	for {
		select {
		case <-ctx.Done():
			return
		case pcm := <-b.audio:
			writeCtx, cancel := context.WithTimeout(ctx, b.cfg.Timeout)
			err := b.write(writeCtx, conn, websocket.MessageBinary, pcm)
			cancel()
			if err != nil {
				if ctx.Err() == nil {
					b.module.setLastError("voiceai write: " + err.Error())
				}
				return
			}
			b.module.framesSent.Add(1)
			b.framesSent.Add(1)
			b.module.bytesSent.Add(uint64(len(pcm)))
		case data := <-b.control:
			writeCtx, cancel := context.WithTimeout(ctx, b.cfg.Timeout)
			err := b.write(writeCtx, conn, websocket.MessageText, data)
			cancel()
			if err != nil {
				if ctx.Err() == nil {
					b.module.setLastError("voiceai write: " + err.Error())
				}
				return
			}
		}
	}
}

func (b *bridge) readLoop(ctx context.Context, conn *websocket.Conn) {
	for {
		messageType, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		switch messageType {
		case websocket.MessageBinary:
			payloads, encodeErr := b.encoder.Encode(data)
			if encodeErr != nil {
				b.module.dropped.Add(1)
				continue
			}
			for _, payload := range payloads {
				if b.module.gateway == nil || !b.module.gateway.PlayAudio(b.key, payload) {
					b.module.dropped.Add(1)
					continue
				}
				b.module.playback.Add(1)
			}
		case websocket.MessageText:
			var message controlMessage
			if json.Unmarshal(data, &message) != nil {
				continue
			}
			switch message.Type {
			case "clear":
				if b.module.gateway != nil {
					b.module.gateway.ClearPlayback(b.key)
				}
				b.module.clears.Add(1)
			case "dtmf":
				b.sendDTMF(message)
			case "transfer":
				b.transferCall(message)
			case "stop":
				b.cancel()
				return
			}
		}
	}
}

// transferCall asks the SIP peer to transfer the call to a new target.
func (b *bridge) transferCall(message controlMessage) {
	sender, ok := b.module.gateway.(transferer)
	if !ok || sender == nil || b.callID == "" || strings.TrimSpace(message.Target) == "" {
		b.module.dropped.Add(1)
		return
	}
	ctx, cancel := context.WithTimeout(b.ctx, 10*time.Second)
	err := sender.Transfer(ctx, b.callID, message.Target)
	cancel()
	if err != nil {
		b.module.setLastError("voiceai transfer: " + err.Error())
		b.module.dropped.Add(1)
		return
	}
	b.module.transfers.Add(1)
}

// sendDTMF forwards one backend key press to the SIP dialog.
func (b *bridge) sendDTMF(message controlMessage) {
	sender, ok := b.module.gateway.(dtmfSender)
	if !ok || sender == nil || b.callID == "" {
		b.module.dropped.Add(1)
		return
	}
	ctx, cancel := context.WithTimeout(b.ctx, 5*time.Second)
	err := sender.SendDTMF(ctx, b.callID, message.Digit, time.Duration(message.DurationMS)*time.Millisecond)
	cancel()
	if err != nil {
		b.module.setLastError("voiceai dtmf: " + err.Error())
		b.module.dropped.Add(1)
		return
	}
	b.module.dtmfSent.Add(1)
}

func (b *bridge) closeConn(conn *websocket.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if b.ctx.Err() != nil {
		if data, err := json.Marshal(controlMessage{Type: "stop"}); err == nil {
			_ = b.write(ctx, conn, websocket.MessageText, data)
		}
	}
	_ = conn.Close(websocket.StatusNormalClosure, "")
}

func (b *bridge) writeJSON(conn *websocket.Conn, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(b.ctx, b.cfg.Timeout)
	defer cancel()
	return b.write(ctx, conn, websocket.MessageText, data)
}

func (b *bridge) write(ctx context.Context, conn *websocket.Conn, messageType websocket.MessageType, data []byte) error {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	return conn.Write(ctx, messageType, data)
}

func headerFromMap(values map[string]string) http.Header {
	if len(values) == 0 {
		return nil
	}
	out := make(http.Header, len(values))
	for name, value := range values {
		out.Set(name, value)
	}
	return out
}

// callMetadata reads the gateway-provided direction and call identity from a
// publish event, falling back to the publisher ID convention.
func callMetadata(ctx *core.EventContext) (direction, callID string) {
	direction = "inbound"
	if ctx.Extra != nil {
		if value, ok := ctx.Extra["direction"].(string); ok && value != "" {
			direction = value
		}
		if value, ok := ctx.Extra["call_id"].(string); ok {
			callID = value
		}
	}
	if callID == "" && strings.HasPrefix(ctx.PublisherID, "sip-") {
		callID = strings.TrimPrefix(ctx.PublisherID, "sip-")
	}
	return direction, callID
}

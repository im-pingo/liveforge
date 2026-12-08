package voiceai

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

// audioBridge is implemented by the SIP gateway module. It is declared here
// so the voice module depends on the behavior it needs, not the gateway type.
type audioBridge interface {
	PlayAudio(streamKey string, payload []byte) bool
	ClearPlayback(streamKey string)
}

const voiceSampleRate = 8000

// bridge taps one publishing call and keeps one duplex WebSocket to the voice
// backend for its lifetime.
type bridge struct {
	module      *Module
	stream      *core.Stream
	key         string
	publisherID string
	cfg         config.VoiceAIConfig

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	onDone func()

	audio   chan []byte
	writeMu sync.Mutex
}

type startMessage struct {
	Type       string `json:"type"`
	StreamKey  string `json:"stream_key"`
	Direction  string `json:"direction"`
	Codec      string `json:"codec"`
	SampleRate int    `json:"sample_rate"`
	Channels   int    `json:"channels"`
	Format     string `json:"format"`
}

type controlMessage struct {
	Type string `json:"type"`
}

func newBridge(m *Module, stream *core.Stream, key, publisherID string, cfg config.VoiceAIConfig) *bridge {
	ctx, cancel := context.WithCancel(m.ctx)
	return &bridge{
		module:      m,
		stream:      stream,
		key:         key,
		publisherID: publisherID,
		cfg:         cfg,
		ctx:         ctx,
		cancel:      cancel,
		done:        make(chan struct{}),
		audio:       make(chan []byte, cfg.QueueSize),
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

	snapshot, ok := b.stream.WaitForStartup(b.ctx)
	if !ok {
		return
	}
	codec := snapshot.MediaInfo.AudioCodec
	if codec != avframe.CodecG711U && codec != avframe.CodecG711A {
		b.module.setLastError("voiceai: unsupported call codec " + codec.String())
		return
	}
	if rate := snapshot.MediaInfo.SampleRate; rate != 0 && rate != voiceSampleRate {
		b.module.setLastError("voiceai: unsupported call sample rate")
		return
	}

	dialCtx, cancelDial := context.WithTimeout(b.ctx, b.cfg.Timeout)
	conn, _, err := websocket.Dial(dialCtx, b.cfg.Endpoint, &websocket.DialOptions{HTTPHeader: headerFromMap(b.cfg.Headers)}) //nolint:bodyclose // the websocket library owns the upgrade response body
	cancelDial()
	if err != nil {
		b.module.setLastError("voiceai dial: " + err.Error())
		slog.Warn("voice backend dial failed", "module", "voiceai", "stream", b.key, "error", err)
		return
	}
	defer b.closeConn(conn)
	conn.SetReadLimit(b.cfg.MaxMessageBytes)

	if err := b.writeJSON(conn, startMessage{
		Type:       "start",
		StreamKey:  b.key,
		Direction:  "inbound",
		Codec:      codec.String(),
		SampleRate: voiceSampleRate,
		Channels:   1,
		Format:     "pcm_s16le",
	}); err != nil {
		b.module.setLastError("voiceai start: " + err.Error())
		return
	}

	reader := b.stream.RingBuffer().NewReaderAt(snapshot.LiveCursor)
	defer reader.Close()

	go b.writeLoop(conn)
	go b.readLoop(conn, codec)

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
		pcm, ok := decodeToPCM(codec, frame.Payload)
		if !ok {
			continue
		}
		select {
		case b.audio <- pcm:
		default:
			b.module.dropped.Add(1)
		}
	}
}

func (b *bridge) writeLoop(conn *websocket.Conn) {
	for {
		select {
		case <-b.ctx.Done():
			return
		case pcm, ok := <-b.audio:
			if !ok {
				return
			}
			ctx, cancel := context.WithTimeout(b.ctx, b.cfg.Timeout)
			err := b.write(ctx, conn, websocket.MessageBinary, pcm)
			cancel()
			if err != nil {
				b.module.setLastError("voiceai write: " + err.Error())
				b.cancel()
				return
			}
			b.module.framesSent.Add(1)
			b.module.bytesSent.Add(uint64(len(pcm)))
		}
	}
}

func (b *bridge) readLoop(conn *websocket.Conn, codec avframe.CodecType) {
	defer b.cancel()
	for {
		messageType, data, err := conn.Read(b.ctx)
		if err != nil {
			return
		}
		switch messageType {
		case websocket.MessageBinary:
			payload, ok := encodeFromPCM(codec, data)
			if !ok {
				continue
			}
			if b.module.gateway == nil || !b.module.gateway.PlayAudio(b.key, payload) {
				b.module.dropped.Add(1)
				continue
			}
			b.module.playback.Add(1)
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
			case "stop":
				b.cancel()
				return
			}
		}
	}
}

func (b *bridge) closeConn(conn *websocket.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if data, err := json.Marshal(controlMessage{Type: "stop"}); err == nil {
		_ = b.write(ctx, conn, websocket.MessageText, data)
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

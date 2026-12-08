package voiceai

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

type fakeBridge struct {
	played  chan []byte
	cleared chan string
}

func (f *fakeBridge) PlayAudio(_ string, payload []byte) bool {
	select {
	case f.played <- payload:
	default:
	}
	return true
}

func (f *fakeBridge) ClearPlayback(key string) {
	select {
	case f.cleared <- key:
	default:
	}
}

type testPublisher struct {
	id   string
	info *avframe.MediaInfo
}

func (p *testPublisher) ID() string                    { return p.id }
func (p *testPublisher) MediaInfo() *avframe.MediaInfo { return p.info }
func (p *testPublisher) Close() error                  { return nil }

func voiceTestConfig(endpoint string) config.VoiceAIConfig {
	return config.VoiceAIConfig{
		Enabled:         true,
		Endpoint:        endpoint,
		StreamPattern:   "*",
		QueueSize:       4,
		MaxMessageBytes: 64 << 10,
		Timeout:         2 * time.Second,
	}
}

func TestBridgeForwardsCallAudioAndBackendPlayback(t *testing.T) {
	hello := make(chan startMessage, 1)
	received := make(chan []byte, 1)
	playbackPCM := make([]byte, 320)
	for i := 0; i < 160; i++ {
		binary.LittleEndian.PutUint16(playbackPCM[i*2:], uint16(int16(i*100-8000))) //nolint:gosec // test tone is reinterpreted as raw PCM bytes
	}

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		ctx := r.Context()

		messageType, data, err := conn.Read(ctx)
		if err != nil || messageType != websocket.MessageText {
			return
		}
		var message startMessage
		if json.Unmarshal(data, &message) != nil {
			return
		}
		hello <- message

		messageType, data, err = conn.Read(ctx)
		if err != nil || messageType != websocket.MessageBinary {
			return
		}
		received <- data

		if err := conn.Write(ctx, websocket.MessageBinary, playbackPCM); err != nil {
			return
		}
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"clear"}`)); err != nil {
			return
		}
		<-ctx.Done()
	}))

	fake := &fakeBridge{played: make(chan []byte, 1), cleared: make(chan string, 1)}
	m := NewModule(fake)
	m.server = core.NewServer(config.Defaults())

	stream, err := m.server.StreamHub().GetOrCreate("sip/call-1")
	if err != nil {
		t.Fatal(err)
	}
	if err = stream.SetPublisher(&testPublisher{
		id:   "sip-call-1",
		info: &avframe.MediaInfo{AudioCodec: avframe.CodecG711U, SampleRate: 8000, Channels: 1},
	}); err != nil {
		t.Fatal(err)
	}

	cfg := voiceTestConfig("ws" + strings.TrimPrefix(backend.URL, "http"))
	b := newBridge(m, stream, "sip/call-1", "sip-call-1", cfg)
	go b.run()
	t.Cleanup(func() {
		b.stop()
		b.wait()
		backend.Close()
	})

	select {
	case message := <-hello:
		if message.Type != "start" || message.StreamKey != "sip/call-1" || message.Codec != "G711U" || message.SampleRate != 8000 {
			t.Fatalf("start message = %+v", message)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("voice backend did not receive the start message")
	}

	payload := make([]byte, 160)
	for i := range payload {
		payload[i] = byte(i)
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecG711U, avframe.FrameTypeInterframe, 0, 0, payload))

	select {
	case got := <-received:
		want, _ := decodeToPCM(avframe.CodecG711U, payload)
		if !bytes.Equal(got, want) {
			t.Fatalf("backend received %d PCM bytes that do not match the call audio", len(got))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("voice backend did not receive call audio")
	}

	select {
	case got := <-fake.played:
		want, _ := encodeFromPCM(avframe.CodecG711U, playbackPCM)
		if !bytes.Equal(got, want) {
			t.Fatalf("playback payload = %d bytes, want encoded backend PCM", len(got))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("backend playback audio was not queued into the call")
	}

	select {
	case key := <-fake.cleared:
		if key != "sip/call-1" {
			t.Fatalf("cleared stream = %q", key)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("clear control message was not handled")
	}
}

func TestBridgeRejectsUnsupportedCodec(t *testing.T) {
	m := NewModule(nil)
	m.server = core.NewServer(config.Defaults())
	stream, err := m.server.StreamHub().GetOrCreate("sip/aac")
	if err != nil {
		t.Fatal(err)
	}
	if err = stream.SetPublisher(&testPublisher{
		id:   "sip-aac",
		info: &avframe.MediaInfo{AudioCodec: avframe.CodecAAC, SampleRate: 44100, Channels: 1},
	}); err != nil {
		t.Fatal(err)
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x12, 0x10}))

	b := newBridge(m, stream, "sip/aac", "sip-aac", voiceTestConfig("ws://127.0.0.1:1/voice"))
	b.run()

	if status := m.status(); !strings.Contains(status.LastError, "unsupported call codec") {
		t.Fatalf("last error = %q, want an unsupported codec error", status.LastError)
	}
}

func TestModuleRegistersStatusHandlerAndRedactsEndpoint(t *testing.T) {
	cfg := config.Defaults()
	cfg.VoiceAI = voiceTestConfig("wss://user:pass@example.com/voice?token=secret")
	server := core.NewServer(cfg)
	m := NewModule(nil)
	if err := m.Init(server); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })

	if _, ok := server.APIHandlers()["GET "+apiPrefix+"/status"]; !ok {
		t.Fatal("voice AI status route was not registered")
	}
	status := m.status()
	if status.Endpoint != "wss://example.com/voice" {
		t.Fatalf("status endpoint = %q, want redacted URL", status.Endpoint)
	}
	if !status.Enabled || status.StreamPattern != "*" {
		t.Fatalf("status = %+v", status)
	}
}

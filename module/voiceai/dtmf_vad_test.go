package voiceai

import (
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

func TestPCMLoudness(t *testing.T) {
	silence := make([]byte, 320)
	if level := pcmDBFS(silence); level != vadFloorDB {
		t.Fatalf("silence level = %v, want floor", level)
	}
	loud := make([]byte, 320)
	for i := 0; i < 160; i++ {
		loud[i*2] = 0x00
		loud[i*2+1] = 0x40 // 16384 ~ -6 dBFS
	}
	if level := pcmDBFS(loud); level < -12 || level > -3 {
		t.Fatalf("loud level = %v, want about -6 dBFS", level)
	}
}

func TestVADReportsSpeechEdges(t *testing.T) {
	vad := newVADState(config.VoiceAIVADConfig{
		Enabled: true, ThresholdDB: -30, MinSpeechMS: 40, HangoverMS: 40,
	})
	loud := make([]byte, 320)
	for i := 0; i < 160; i++ {
		loud[i*2+1] = 0x40
	}
	silence := make([]byte, 320)

	if started, ended := vad.process(loud); started || ended {
		t.Fatal("VAD reported an edge before the minimum speech window")
	}
	if started, _ := vad.process(loud); !started {
		t.Fatal("VAD did not report speech start after the minimum window")
	}
	if started, ended := vad.process(silence); started || ended {
		t.Fatal("VAD ended speech before the hangover window")
	}
	if _, ended := vad.process(silence); !ended {
		t.Fatal("VAD did not report speech end after the hangover window")
	}
}

func TestBridgeBargeInClearsPlayback(t *testing.T) {
	started := make(chan startMessage, 1)
	controls := make(chan controlMessage, 4)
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
		started <- message
		for {
			messageType, data, err = conn.Read(ctx)
			if err != nil {
				return
			}
			if messageType != websocket.MessageText {
				continue
			}
			var control controlMessage
			if json.Unmarshal(data, &control) != nil {
				continue
			}
			controls <- control
		}
	}))

	fake := &fakeBridge{played: make(chan []byte, 1), cleared: make(chan string, 4)}
	m := NewModule(fake)
	m.server = core.NewServer(config.Defaults())
	stream, err := m.server.StreamHub().GetOrCreate("sip/vad")
	if err != nil {
		t.Fatal(err)
	}
	if err = stream.SetPublisher(&testPublisher{
		id:   "sip-vad",
		info: &avframe.MediaInfo{AudioCodec: avframe.CodecG711U, SampleRate: 8000, Channels: 1},
	}); err != nil {
		t.Fatal(err)
	}

	cfg := voiceTestConfig("ws" + strings.TrimPrefix(backend.URL, "http"))
	cfg.VAD = config.VoiceAIVADConfig{Enabled: true, ThresholdDB: -30, MinSpeechMS: 20, HangoverMS: 20, BargeIn: true}
	b := newBridge(m, stream, "sip/vad", "sip-vad", cfg)
	go b.run()
	t.Cleanup(func() {
		b.stop()
		b.wait()
		backend.Close()
	})

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("backend did not receive start")
	}

	// One loud G.711 frame decodes to a constant high-amplitude PCM frame.
	loud := make([]byte, 160)
	for i := range loud {
		loud[i] = 0x90
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecG711U, avframe.FrameTypeInterframe, 0, 0, loud))

	select {
	case key := <-fake.cleared:
		if key != "sip/vad" {
			t.Fatalf("cleared stream = %q", key)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("barge-in did not clear playback")
	}

	select {
	case control := <-controls:
		if control.Type != "speech_start" {
			t.Fatalf("first control = %+v, want speech_start", control)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("backend did not receive speech_start")
	}

	silence := make([]byte, 160)
	for i := range silence {
		silence[i] = 0xFF
	}
	for i := 0; i < 3; i++ {
		stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecG711U, avframe.FrameTypeInterframe, 0, 0, silence))
	}
	select {
	case control := <-controls:
		if control.Type != "speech_end" {
			t.Fatalf("second control = %+v, want speech_end", control)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("backend did not receive speech_end")
	}
}

func TestBridgeForwardsBackendDTMF(t *testing.T) {
	started := make(chan startMessage, 1)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		ctx := r.Context()
		if _, data, err := conn.Read(ctx); err == nil {
			var message startMessage
			if json.Unmarshal(data, &message) == nil {
				started <- message
			}
		}
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"dtmf","digit":"9","duration_ms":80}`))
		<-ctx.Done()
	}))

	dialer := &fakeDialer{callID: "call-dtmf"}
	m := newOutboundModule(t, dialer, outboundTestConfig("ws"+strings.TrimPrefix(backend.URL, "http")))
	defer backend.Close()

	if _, _, err := m.dialOutbound(t.Context(), "sip:1002@example.com", "sip/voiceai/dtmf"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("backend did not receive start")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		dialer.mu.Lock()
		calls := append([]string(nil), dialer.dtmfs...)
		dialer.mu.Unlock()
		if len(calls) > 0 {
			if calls[0] != "call-dtmf:9:80" {
				t.Fatalf("DTMF call = %q", calls[0])
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("backend DTMF was not forwarded to the gateway")
}

func TestModuleForwardsInboundDTMF(t *testing.T) {
	control := make(chan controlMessage, 1)
	connected := make(chan struct{}, 1)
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
		connected <- struct{}{}
		for {
			messageType, data, err = conn.Read(ctx)
			if err != nil {
				return
			}
			if messageType != websocket.MessageText {
				continue
			}
			var parsed controlMessage
			if json.Unmarshal(data, &parsed) != nil {
				continue
			}
			control <- parsed
			return
		}
	}))

	dialer := &fakeDialer{callID: "call-dtmf-in"}
	m := newOutboundModule(t, dialer, outboundTestConfig("ws"+strings.TrimPrefix(backend.URL, "http")))
	defer backend.Close()

	if _, _, err := m.dialOutbound(t.Context(), "sip:1002@example.com", "sip/voiceai/dtmf-in"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-connected:
	case <-time.After(2 * time.Second):
		t.Fatal("backend did not connect")
	}

	if err := m.onDTMF(&core.EventContext{
		StreamKey: "sip/voiceai/dtmf-in",
		Extra:     map[string]any{"call_id": "call-dtmf-in", "digit": "5", "duration_ms": 120},
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case message := <-control:
		if message.Type != "dtmf" || message.Digit != "5" || message.DurationMS != 120 {
			t.Fatalf("control = %+v", message)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("backend did not receive the DTMF control message")
	}
}

func TestBridgeForwardsBackendTransfer(t *testing.T) {
	started := make(chan startMessage, 1)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		ctx := r.Context()
		if _, data, err := conn.Read(ctx); err == nil {
			var message startMessage
			if json.Unmarshal(data, &message) == nil {
				started <- message
			}
		}
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"transfer","target":"sip:1002@example.com"}`))
		<-ctx.Done()
	}))

	dialer := &fakeDialer{callID: "call-transfer"}
	m := newOutboundModule(t, dialer, outboundTestConfig("ws"+strings.TrimPrefix(backend.URL, "http")))
	defer backend.Close()

	if _, _, err := m.dialOutbound(t.Context(), "sip:1001@example.com", "sip/voiceai/transfer"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("backend did not receive start")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		dialer.mu.Lock()
		transfers := append([]string(nil), dialer.transfers...)
		dialer.mu.Unlock()
		if len(transfers) > 0 {
			if transfers[0] != "call-transfer:sip:1002@example.com" {
				t.Fatalf("transfer = %q", transfers[0])
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("backend transfer was not forwarded to the gateway")
}

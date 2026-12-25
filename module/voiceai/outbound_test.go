package voiceai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

// fakeDialer implements both audioBridge and outboundDialer. DialInteractive
// creates the stream and installs the publisher the SIP gateway would install.
type fakeDialer struct {
	hub    *core.StreamHub
	callID string
	err    error

	mu        sync.Mutex
	targets   []string
	keys      []string
	hangups   []string
	dtmfs     []string
	transfers []string
}

func (f *fakeDialer) PlayAudio(string, []byte) bool { return true }
func (f *fakeDialer) ClearPlayback(string)          {}

func (f *fakeDialer) DialInteractive(_ context.Context, target, streamKey string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	f.mu.Lock()
	f.targets = append(f.targets, target)
	f.keys = append(f.keys, streamKey)
	f.mu.Unlock()
	stream, err := f.hub.GetOrCreate(streamKey)
	if err != nil {
		return "", err
	}
	if err := stream.SetPublisher(&testPublisher{
		id:   "sip-" + f.callID,
		info: &avframe.MediaInfo{AudioCodec: avframe.CodecG711A, SampleRate: 8000, Channels: 1},
	}); err != nil {
		return "", err
	}
	return f.callID, nil
}

func (f *fakeDialer) SendDTMF(_ context.Context, callID, digit string, duration time.Duration) error {
	f.mu.Lock()
	f.dtmfs = append(f.dtmfs, fmt.Sprintf("%s:%s:%d", callID, digit, duration.Milliseconds()))
	f.mu.Unlock()
	return nil
}

func (f *fakeDialer) Transfer(_ context.Context, callID, target string) error {
	f.mu.Lock()
	f.transfers = append(f.transfers, callID+":"+target)
	f.mu.Unlock()
	return nil
}

func (f *fakeDialer) Hangup(callID string) error {
	f.mu.Lock()
	f.hangups = append(f.hangups, callID)
	f.mu.Unlock()
	return nil
}

func (f *fakeDialer) snapshot() (targets, keys, hangups []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.targets...), append([]string(nil), f.keys...), append([]string(nil), f.hangups...)
}

func outboundTestConfig(endpoint string) config.VoiceAIConfig {
	cfg := voiceTestConfig(endpoint)
	cfg.Reconnect = true
	cfg.ReconnectMax = 100 * time.Millisecond
	cfg.Outbound = config.VoiceAIOutboundConfig{Enabled: true, StreamPrefix: "sip/voiceai", Allowlist: []string{"*"}}
	cfg.Transfer = config.VoiceAITransferConfig{Allowlist: []string{"*"}}
	return cfg
}

func newOutboundModule(t *testing.T, dialer *fakeDialer, cfg config.VoiceAIConfig) *Module {
	t.Helper()
	serverCfg := config.Defaults()
	serverCfg.VoiceAI = cfg
	server := core.NewServer(serverCfg)
	m := NewModule(dialer)
	if err := m.Init(server); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	dialer.hub = server.StreamHub()
	return m
}

func TestOutboundCallBridgesBackendAudio(t *testing.T) {
	started := make(chan startMessage, 1)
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
		<-ctx.Done()
	}))

	dialer := &fakeDialer{callID: "call-out-1"}
	m := newOutboundModule(t, dialer, outboundTestConfig("ws"+strings.TrimPrefix(backend.URL, "http")))

	body := `{"target":"sip:1002@example.com","stream_key":"sip/voiceai/out-1"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/voiceai/calls", strings.NewReader(body))
	rec := httptest.NewRecorder()
	m.handleDial(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("dial status = %d body=%s", rec.Code, rec.Body.String())
	}
	var created map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created["call_id"] != "call-out-1" || created["stream_key"] != "sip/voiceai/out-1" {
		t.Fatalf("created = %+v", created)
	}
	targets, keys, _ := dialer.snapshot()
	if len(targets) != 1 || targets[0] != "sip:1002@example.com" || keys[0] != "sip/voiceai/out-1" {
		t.Fatalf("dialer targets=%v keys=%v", targets, keys)
	}

	select {
	case message := <-started:
		if message.Direction != "outbound" || message.CallID != "call-out-1" ||
			message.StreamKey != "sip/voiceai/out-1" || message.Resume {
			t.Fatalf("start message = %+v", message)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("voice backend did not receive the outbound start message")
	}

	rec = httptest.NewRecorder()
	m.handleCalls(rec, httptest.NewRequest(http.MethodGet, "/api/v1/voiceai/calls", nil))
	var listed struct {
		Calls []CallSnapshot `json:"calls"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Calls) != 1 || listed.Calls[0].Direction != "outbound" || listed.Calls[0].CallID != "call-out-1" {
		t.Fatalf("calls = %+v", listed.Calls)
	}

	hangupReq := httptest.NewRequest(http.MethodDelete, "/api/v1/voiceai/calls/call-out-1", nil)
	hangupReq.SetPathValue("call_id", "call-out-1")
	rec = httptest.NewRecorder()
	m.handleHangup(rec, hangupReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("hangup status = %d body=%s", rec.Code, rec.Body.String())
	}
	_, _, hangups := dialer.snapshot()
	if len(hangups) != 1 || hangups[0] != "call-out-1" {
		t.Fatalf("hangups = %v", hangups)
	}
	if calls := m.calls(); len(calls) != 0 {
		t.Fatalf("bridges after hangup = %+v", calls)
	}
	backend.Close()
}

func TestOutboundCallRejectsDisabledFeature(t *testing.T) {
	dialer := &fakeDialer{callID: "call-out-2"}
	cfg := outboundTestConfig("ws://127.0.0.1:1/voice")
	cfg.Outbound.Enabled = false
	m := newOutboundModule(t, dialer, cfg)

	rec := httptest.NewRecorder()
	m.handleDial(rec, httptest.NewRequest(http.MethodPost, "/api/v1/voiceai/calls",
		strings.NewReader(`{"target":"sip:1002@example.com"}`)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("dial status = %d body=%s", rec.Code, rec.Body.String())
	}
	if targets, _, _ := dialer.snapshot(); len(targets) != 0 {
		t.Fatalf("disabled outbound still dialed %v", targets)
	}
}

func TestOutboundCallGeneratesStreamKey(t *testing.T) {
	dialer := &fakeDialer{callID: "call-out-3"}
	cfg := outboundTestConfig("ws://127.0.0.1:1/voice")
	m := newOutboundModule(t, dialer, cfg)

	rec := httptest.NewRecorder()
	m.handleDial(rec, httptest.NewRequest(http.MethodPost, "/api/v1/voiceai/calls",
		strings.NewReader(`{"target":"sip:1002@example.com"}`)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("dial status = %d body=%s", rec.Code, rec.Body.String())
	}
	_, keys, _ := dialer.snapshot()
	if len(keys) != 1 || !strings.HasPrefix(keys[0], "sip/voiceai/") {
		t.Fatalf("generated stream key = %v", keys)
	}
}

func TestOutboundDialErrorMapping(t *testing.T) {
	dialer := &fakeDialer{callID: "call-out-4", err: errors.New("maximum calls reached")}
	cfg := outboundTestConfig("ws://127.0.0.1:1/voice")
	m := newOutboundModule(t, dialer, cfg)

	rec := httptest.NewRecorder()
	m.handleDial(rec, httptest.NewRequest(http.MethodPost, "/api/v1/voiceai/calls",
		strings.NewReader(`{"target":"sip:1002@example.com"}`)))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("capacity status = %d body=%s", rec.Code, rec.Body.String())
	}

	dialer.err = errors.New("SIP gateway target URI is invalid")
	rec = httptest.NewRecorder()
	m.handleDial(rec, httptest.NewRequest(http.MethodPost, "/api/v1/voiceai/calls",
		strings.NewReader(`{"target":"bad target"}`)))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("invalid target status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestBridgeReconnectsWithResume(t *testing.T) {
	starts := make(chan startMessage, 4)
	var connections int
	var mu sync.Mutex
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		ctx := r.Context()
		messageType, data, err := conn.Read(ctx)
		if err != nil || messageType != websocket.MessageText {
			_ = conn.Close(websocket.StatusAbnormalClosure, "")
			return
		}
		var message startMessage
		if json.Unmarshal(data, &message) != nil {
			_ = conn.Close(websocket.StatusAbnormalClosure, "")
			return
		}
		starts <- message
		mu.Lock()
		connections++
		first := connections == 1
		mu.Unlock()
		if first {
			_ = conn.Close(websocket.StatusAbnormalClosure, "")
			return
		}
		<-ctx.Done()
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}))

	m := NewModule(nil)
	m.server = core.NewServer(config.Defaults())
	cfg := voiceTestConfig("ws" + strings.TrimPrefix(backend.URL, "http"))
	cfg.Reconnect = true
	cfg.ReconnectMax = 200 * time.Millisecond
	stream, err := m.server.StreamHub().GetOrCreate("sip/reconnect")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.SetPublisher(&testPublisher{
		id:   "sip-reconnect",
		info: &avframe.MediaInfo{AudioCodec: avframe.CodecG711U, SampleRate: 8000, Channels: 1},
	}); err != nil {
		t.Fatal(err)
	}

	b := newBridge(m, stream, "sip/reconnect", "sip-reconnect", cfg)
	go b.run()
	t.Cleanup(func() {
		b.stop()
		b.wait()
		backend.Close()
	})

	first := <-waitStart(t, starts)
	if first.Resume {
		t.Fatalf("first start = %+v, want resume=false", first)
	}
	second := <-waitStart(t, starts)
	if !second.Resume {
		t.Fatalf("second start = %+v, want resume=true", second)
	}
	if got := b.reconnects.Load(); got == 0 {
		t.Fatal("bridge reconnect counter did not advance")
	}
}

func waitStart(t *testing.T, starts <-chan startMessage) <-chan startMessage {
	t.Helper()
	out := make(chan startMessage, 1)
	go func() {
		select {
		case message := <-starts:
			out <- message
		case <-time.After(5 * time.Second):
			out <- startMessage{}
		}
	}()
	return out
}

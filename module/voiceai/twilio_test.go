package voiceai

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

func nextTwilioRaw(t *testing.T, events <-chan []byte) []byte {
	t.Helper()
	select {
	case data := <-events:
		return data
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for a Twilio media stream message")
		return nil
	}
}

func TestBridgeTwilioSessionExchange(t *testing.T) {
	const (
		accountSID = "ACtest_account_sid"
		authToken  = "0123456789abcdef"
		callID     = "call-tw-1"
		streamKey  = "sip/tw-1"
	)
	events := make(chan []byte, 32)
	conns := make(chan *websocket.Conn, 1)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		conns <- conn
		for {
			messageType, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			if messageType != websocket.MessageText {
				continue
			}
			events <- append([]byte(nil), data...)
		}
	}))
	defer backend.Close()

	fake := &fakeBridge{played: make(chan []byte, 8), cleared: make(chan string, 4)}
	m := NewModule(fake)
	m.server = core.NewServer(config.Defaults())
	stream, err := m.server.StreamHub().GetOrCreate(streamKey)
	if err != nil {
		t.Fatal(err)
	}
	if err = stream.SetPublisher(&testPublisher{
		id:   "sip-" + callID,
		info: &avframe.MediaInfo{AudioCodec: avframe.CodecG711U, SampleRate: 8000, Channels: 1},
	}); err != nil {
		t.Fatal(err)
	}
	cfg := voiceTestConfig("ws" + strings.TrimPrefix(backend.URL, "http"))
	cfg.Protocol = "twilio"
	cfg.Twilio = config.VoiceAITwilioConfig{AccountSID: accountSID, AuthToken: authToken}
	m.cfg.Store(&cfg)

	b := newBridge(m, stream, streamKey, "sip-"+callID, cfg)
	b.callID = callID
	m.mu.Lock()
	m.bridges[streamKey] = b
	m.mu.Unlock()
	go b.run()
	t.Cleanup(func() {
		b.stop()
		b.wait()
	})

	// connected then start, as Twilio sends when the stream opens.
	var connected twilioConnectedEvent
	if err = json.Unmarshal(nextTwilioRaw(t, events), &connected); err != nil {
		t.Fatalf("connected event: %v", err)
	}
	if connected.Event != "connected" || connected.Protocol != "Call" {
		t.Fatalf("connected event = %+v", connected)
	}
	var start twilioStartEvent
	if err = json.Unmarshal(nextTwilioRaw(t, events), &start); err != nil {
		t.Fatalf("start event: %v", err)
	}
	if start.Event != "start" || start.Start.AccountSid != accountSID || start.Start.CallSid != callID ||
		start.StreamSid != start.Start.StreamSid || !strings.HasPrefix(start.StreamSid, "MZ") {
		t.Fatalf("start event = %+v", start)
	}
	if len(start.Start.Tracks) != 1 || start.Start.Tracks[0] != "inbound" {
		t.Fatalf("start tracks = %v", start.Start.Tracks)
	}
	if start.Start.MediaFormat.Encoding != "audio/x-mulaw" || start.Start.MediaFormat.SampleRate != 8000 || start.Start.MediaFormat.Channels != 1 {
		t.Fatalf("media format = %+v", start.Start.MediaFormat)
	}
	if start.Start.CustomParameters["stream_key"] != streamKey || start.Start.CustomParameters["direction"] != "inbound" ||
		start.Start.CustomParameters["call_id"] != callID {
		t.Fatalf("custom parameters = %+v", start.Start.CustomParameters)
	}
	backendConn := <-conns

	// Caller audio becomes base64 μ-law media events.
	callerPayload := make([]byte, 160)
	for i := range callerPayload {
		callerPayload[i] = byte(i) //nolint:gosec // test audio pattern is reinterpreted as μ-law bytes
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecG711U, avframe.FrameTypeInterframe, 0, 0, callerPayload))
	var media twilioMediaMessage
	if err = json.Unmarshal(nextTwilioRaw(t, events), &media); err != nil {
		t.Fatalf("media event: %v", err)
	}
	decodedMedia, err := base64.StdEncoding.DecodeString(media.Media.Payload)
	if err != nil {
		t.Fatalf("media payload is not base64: %v", err)
	}
	pcm, _ := decodeToPCM(avframe.CodecG711U, callerPayload)
	wantMedia, _ := encodeFromPCM(avframe.CodecG711U, pcm)
	if media.Event != "media" || media.StreamSid != start.StreamSid || media.Media.Track != "inbound" ||
		media.Media.Timestamp != "0" || string(decodedMedia) != string(wantMedia) {
		t.Fatalf("media event = %+v payload=%d bytes", media, len(decodedMedia))
	}

	// Agent audio from the backend (μ-law base64) is played back into the call.
	// A sawtooth from -24000 to 21600, inside the int16 range.
	agentSamples := make([]int16, 160)
	for i := int16(0); i < 160; i++ {
		agentSamples[i] = 2400 * (i%20 - 10)
	}
	agentPCM := pcmSamplesToBytes(agentSamples)
	agentMulaw, _ := encodeSamples(avframe.CodecG711U, agentSamples)
	agentEvent, _ := json.Marshal(map[string]any{
		"event": "media", "streamSid": start.StreamSid,
		"media": map[string]any{"payload": base64.StdEncoding.EncodeToString(agentMulaw)},
	})
	if err := backendConn.Write(t.Context(), websocket.MessageText, agentEvent); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-fake.played:
		want, _ := encodeFromPCM(avframe.CodecG711U, agentPCM)
		if string(got) != string(want) {
			t.Fatalf("played %d bytes, want the decoded backend audio", len(got))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("backend agent audio was not queued into the call")
	}

	// A backend mark receives a playback receipt once queued audio drains.
	markEvent := []byte(`{"event":"mark","streamSid":"` + start.StreamSid + `","mark":{"name":"played-1"}}`)
	if err := backendConn.Write(t.Context(), websocket.MessageText, markEvent); err != nil {
		t.Fatal(err)
	}
	var mark twilioMarkMessage
	if err := json.Unmarshal(nextTwilioRaw(t, events), &mark); err != nil {
		t.Fatalf("mark event: %v", err)
	}
	if mark.Event != "mark" || mark.Mark.Name != "played-1" || mark.StreamSid != start.StreamSid {
		t.Fatalf("mark receipt = %+v", mark)
	}
	if m.status().Marks == 0 {
		t.Fatal("mark counter did not advance")
	}

	// clear flushes call playback.
	clearEvent := []byte(`{"event":"clear","streamSid":"` + start.StreamSid + `"}`)
	if err := backendConn.Write(t.Context(), websocket.MessageText, clearEvent); err != nil {
		t.Fatal(err)
	}
	select {
	case key := <-fake.cleared:
		if key != streamKey {
			t.Fatalf("cleared stream = %q", key)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("clear event did not clear playback")
	}

	// Caller DTMF is forwarded as a Twilio dtmf event.
	if err := m.onDTMF(&core.EventContext{
		StreamKey: streamKey,
		Extra:     map[string]any{"call_id": callID, "digit": "7", "duration_ms": 80},
	}); err != nil {
		t.Fatal(err)
	}
	var dtmf twilioDTMFMessage
	if err := json.Unmarshal(nextTwilioRaw(t, events), &dtmf); err != nil {
		t.Fatalf("dtmf event: %v", err)
	}
	if dtmf.Event != "dtmf" || dtmf.DTMF.Digit != "7" || dtmf.DTMF.Track != "inbound_track" || dtmf.StreamSid != start.StreamSid {
		t.Fatalf("dtmf event = %+v", dtmf)
	}

	// Ending the call sends a Twilio stop event.
	b.stop()
	var stop twilioStopMessage
	if err := json.Unmarshal(nextTwilioRaw(t, events), &stop); err != nil {
		t.Fatalf("stop event: %v", err)
	}
	if stop.Event != "stop" || stop.StreamSid != start.StreamSid || stop.Stop.CallSid != callID || stop.Stop.AccountSid != accountSID {
		t.Fatalf("stop event = %+v", stop)
	}
}

func TestTwilioHangupEndpoint(t *testing.T) {
	const (
		accountSID = "ACtest_account_sid"
		authToken  = "secret-token-123"
		callID     = "call-rest-1"
	)
	dialer := &fakeDialer{callID: callID}
	cfg := outboundTestConfig("ws://127.0.0.1:1/voice")
	cfg.Protocol = "twilio"
	cfg.Twilio = config.VoiceAITwilioConfig{AccountSID: accountSID, AuthToken: authToken}
	m := newOutboundModule(t, dialer, cfg)

	registered, ok := m.server.APIHandlers()["POST "+twilioCallsPath]
	if !ok {
		t.Fatal("Twilio hang-up route was not registered")
	}
	if !core.IsSelfAuthenticatedAPI(registered) {
		t.Fatal("Twilio hang-up route must be self-authenticated")
	}

	if _, _, err := m.dialOutbound(t.Context(), "sip:1002@example.com", "sip/voiceai/rest-1"); err != nil {
		t.Fatal(err)
	}
	if calls := m.calls(); len(calls) != 1 {
		t.Fatalf("bridges after dial = %+v", calls)
	}

	call := func(callSID, user, pass, status string) *httptest.ResponseRecorder {
		t.Helper()
		form := url.Values{"Status": {status}}
		req := httptest.NewRequest(http.MethodPost, "/2010-04-01/Accounts/"+accountSID+"/Calls/"+callSID,
			strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetPathValue("account_sid", accountSID)
		req.SetPathValue("call_sid", callSID)
		if user != "" || pass != "" {
			req.SetBasicAuth(user, pass)
		}
		rec := httptest.NewRecorder()
		m.handleTwilioHangup(rec, req)
		return rec
	}

	rec := call(callID+".json", accountSID, "wrong-token", "completed")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad credentials status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("WWW-Authenticate") == "" {
		t.Fatal("401 response is missing WWW-Authenticate")
	}
	rec = call(callID+".json", accountSID, authToken, "ringing")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unsupported status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = call("CAunknown.json", accountSID, authToken, "completed")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown call status = %d body=%s", rec.Code, rec.Body.String())
	}
	var twilioErr map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &twilioErr); err != nil || twilioErr["code"] != float64(20404) {
		t.Fatalf("unknown call body = %s, want code 20404", rec.Body.String())
	}

	rec = call(callID+".json", accountSID, authToken, "completed")
	if rec.Code != http.StatusOK {
		t.Fatalf("hangup status = %d body=%s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["status"] != "completed" || body["sid"] != callID {
		t.Fatalf("hangup body = %s", rec.Body.String())
	}
	_, _, hangups := dialer.snapshot()
	if len(hangups) != 1 || hangups[0] != callID {
		t.Fatalf("hangups = %v", hangups)
	}
	if calls := m.calls(); len(calls) != 0 {
		t.Fatalf("bridges after hangup = %+v", calls)
	}

	// The endpoint is invisible unless twilio protocol and an auth token are configured.
	disabled := *m.cfg.Load()
	disabled.Protocol = "liveforge"
	m.cfg.Store(&disabled)
	rec = call(callID, accountSID, authToken, "completed")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("disabled endpoint status = %d body=%s", rec.Code, rec.Body.String())
	}
	// Account SID mismatch is reported as an unknown resource.
	enabled := *m.cfg.Load()
	enabled.Protocol = "twilio"
	m.cfg.Store(&enabled)
	req := httptest.NewRequest(http.MethodPost, "/2010-04-01/Accounts/ACother/Calls/"+callID, nil)
	req.SetPathValue("account_sid", "ACother")
	req.SetPathValue("call_sid", callID)
	req.SetBasicAuth("ACother", authToken)
	rec = httptest.NewRecorder()
	m.handleTwilioHangup(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("wrong account status = %d body=%s", rec.Code, rec.Body.String())
	}
}

// TestTwilioAgentRecording verifies that duplex recording captures backend
// agent audio as the right channel of the WAV file.
func TestTwilioAgentRecording(t *testing.T) {
	events := make(chan []byte, 8)
	conns := make(chan *websocket.Conn, 1)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		conns <- conn
		for {
			messageType, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			if messageType == websocket.MessageText {
				events <- append([]byte(nil), data...)
			}
		}
	}))
	defer backend.Close()

	fake := &fakeBridge{played: make(chan []byte, 8), cleared: make(chan string, 2)}
	m := NewModule(fake)
	m.server = core.NewServer(config.Defaults())
	dir := t.TempDir()
	cfg := voiceTestConfig("ws" + strings.TrimPrefix(backend.URL, "http"))
	cfg.Protocol = "twilio"
	cfg.Recording = config.VoiceAIRecordingConfig{
		Enabled: true, Dir: dir, Storage: "local", Retention: time.Hour, MaxDuration: time.Minute, Duplex: true,
	}
	m.cfg.Store(&cfg)
	stream, err := m.server.StreamHub().GetOrCreate("sip/tw-rec")
	if err != nil {
		t.Fatal(err)
	}
	if err = stream.SetPublisher(&testPublisher{
		id:   "sip-tw-rec",
		info: &avframe.MediaInfo{AudioCodec: avframe.CodecG711U, SampleRate: 8000, Channels: 1},
	}); err != nil {
		t.Fatal(err)
	}
	b := newBridge(m, stream, "sip/tw-rec", "sip-tw-rec", cfg)
	go b.run()
	t.Cleanup(func() {
		b.stop()
		b.wait()
	})

	backendConn := <-conns
	_ = nextTwilioRaw(t, events) // connected
	var start twilioStartEvent
	if err = json.Unmarshal(nextTwilioRaw(t, events), &start); err != nil {
		t.Fatal(err)
	}

	caller := make([]byte, 160)
	for i := range caller {
		caller[i] = 0xFF // μ-law silence
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecG711U, avframe.FrameTypeInterframe, 0, 0, caller))

	// A sawtooth from -15000 to 13500, inside the int16 range.
	agentSamples := make([]int16, 160)
	for i := int16(0); i < 160; i++ {
		agentSamples[i] = 1500 * (i%20 - 10)
	}
	agentMulaw, _ := encodeSamples(avframe.CodecG711U, agentSamples)
	agentEvent, _ := json.Marshal(map[string]any{
		"event": "media", "streamSid": start.StreamSid,
		"media": map[string]any{"payload": base64.StdEncoding.EncodeToString(agentMulaw)},
	})
	if err = backendConn.Write(t.Context(), websocket.MessageText, agentEvent); err != nil {
		t.Fatal(err)
	}
	select {
	case <-fake.played:
	case <-time.After(2 * time.Second):
		t.Fatal("agent media was not played")
	}

	b.stop()
	b.wait()
	files, err := filepath.Glob(filepath.Join(dir, "voiceai-*.wav"))
	if err != nil || len(files) != 1 {
		t.Fatalf("recordings = %v err=%v", files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < wavHeaderSize {
		t.Fatalf("recording is %d bytes", len(data))
	}
	if channels := binary.LittleEndian.Uint16(data[22:24]); channels != 2 {
		t.Fatalf("duplex recording channels = %d, want 2", channels)
	}
	payload := data[wavHeaderSize:]
	nonZeroRight := false
	for offset := 0; offset+4 <= len(payload); offset += 4 {
		if binary.LittleEndian.Uint16(payload[offset+2:offset+4]) != 0 {
			nonZeroRight = true
			break
		}
	}
	if !nonZeroRight {
		t.Fatal("agent audio was not recorded on the right channel")
	}
}

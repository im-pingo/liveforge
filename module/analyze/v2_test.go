package analyze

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

func TestAnalyzeStreamEndpoint(t *testing.T) {
	tests := []struct {
		name string
		cfg  config.AnalyzeConfig
		want string
	}{
		{"http converted", config.AnalyzeConfig{Endpoint: "http://host/analyze"}, "ws://host/analyze"},
		{"https converted", config.AnalyzeConfig{Endpoint: "https://host/analyze"}, "wss://host/analyze"},
		{"dedicated endpoint", config.AnalyzeConfig{Endpoint: "http://host/analyze", StreamEndpoint: "wss://stream/analyze"}, "wss://stream/analyze"},
		{"ws passthrough", config.AnalyzeConfig{StreamEndpoint: "ws://host/analyze"}, "ws://host/analyze"},
	}
	for _, tc := range tests {
		if got := analyzeStreamEndpoint(tc.cfg); got != tc.want {
			t.Errorf("%s: analyzeStreamEndpoint() = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestSessionBackfillsGOPCache(t *testing.T) {
	cfg := analyzeTestConfig()
	cfg.Analyze = config.AnalyzeConfig{
		Enabled:       true,
		Mode:          "jobs",
		Endpoint:      "http://127.0.0.1:1/analyze",
		StreamPattern: "*",
		Interval:      100 * time.Millisecond,
		Timeout:       time.Second,
		QueueSize:     4,
		Workers:       1,
		MaxJobBytes:   1 << 20,
		MaxFrames:     100,
		Video:         true,
	}
	s := core.NewServer(cfg)
	stream, err := s.StreamHub().GetOrCreate("live/test")
	if err != nil {
		t.Fatal(err)
	}
	pub := &testPublisher{id: "pub-1", info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264}}
	if err := stream.SetPublisher(pub); err != nil {
		t.Fatal(err)
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x67, 0x42}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 0, 0, []byte{1}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe, 50, 50, []byte{2}))

	m := NewModule()
	m.server = s
	m.cfg.Store(&cfg.Analyze)
	m.jobs = make(chan *job, 4)
	t.Cleanup(m.cancel)

	sess, err := newSession(m, stream, "live/test", "pub-1", 0, cfg.Analyze, sessionOptions{backend: config.DefaultAnalyzeBackend, trigger: "manual", manual: true})
	if err != nil {
		t.Fatal(err)
	}
	go sess.run()
	select {
	case <-sess.ready:
	case <-time.After(2 * time.Second):
		t.Fatal("session did not become ready")
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 200, 200, []byte{3}))

	select {
	case j := <-m.jobs:
		if j.Window.StartMS != 0 {
			t.Fatalf("backfilled window start = %d, want 0", j.Window.StartMS)
		}
		if j.Video == nil || len(j.Video.Frames) != 2 {
			t.Fatalf("backfilled frames = %+v, want keyframe and interframe", j.Video)
		}
		if j.Video.Frames[0].DTSMS != 0 || j.Video.Frames[1].DTSMS != 50 {
			t.Fatalf("backfilled frame DTS = %+v, want 0 and 50", j.Video.Frames)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no backfilled job was produced")
	}
}

func TestStreamingSessionSendsWindowsAndReceivesEvents(t *testing.T) {
	gotStart := make(chan streamStart, 1)
	gotWindow := make(chan job, 8)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		ctx := r.Context()
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var start streamStart
		if err := json.Unmarshal(data, &start); err != nil {
			return
		}
		gotStart <- start
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var j job
			if decodeErr := json.Unmarshal(data, &j); decodeErr != nil {
				continue
			}
			if j.Type == "stop" {
				return
			}
			gotWindow <- j
			response, err := json.Marshal(streamEventMessage{
				Type:   "events",
				JobID:  j.JobID,
				Window: &j.Window,
				Events: []analysisEvent{{Type: "object", Text: "person"}},
			})
			if err != nil {
				continue
			}
			if err := conn.Write(ctx, websocket.MessageText, response); err != nil {
				return
			}
		}
	}))
	defer backend.Close()

	cfg := analyzeTestConfig()
	cfg.Analyze = config.AnalyzeConfig{
		Enabled:        true,
		Mode:           "stream",
		StreamEndpoint: "ws" + strings.TrimPrefix(backend.URL, "http"),
		StreamPattern:  "*",
		Interval:       100 * time.Millisecond,
		Timeout:        time.Second,
		QueueSize:      8,
		Workers:        1,
		MaxJobBytes:    1 << 20,
		MaxFrames:      100,
		Video:          true,
		Audio:          true,
	}
	s := core.NewServer(cfg)
	stream, err := s.StreamHub().GetOrCreate("live/test")
	if err != nil {
		t.Fatal(err)
	}
	pub := &testPublisher{id: "pub-1", info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264}}
	if err := stream.SetPublisher(pub); err != nil {
		t.Fatal(err)
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x67, 0x42}))

	eventsCh := make(chan []core.AnalysisEvent, 4)
	s.GetEventBus().Register(core.HookRegistration{
		Event:    core.EventAnalysisResult,
		Mode:     core.HookAsync,
		Consumer: "test-stream",
		Handler: func(ctx *core.EventContext) error {
			events, _ := ctx.Extra["events"].([]core.AnalysisEvent)
			eventsCh <- events
			return nil
		},
	})

	m := NewModule()
	m.server = s
	m.cfg.Store(&cfg.Analyze)
	m.jobs = make(chan *job, 4)
	t.Cleanup(m.cancel)

	sess, err := newSession(m, stream, "live/test", "pub-1", 0, cfg.Analyze, sessionOptions{backend: config.DefaultAnalyzeBackend, trigger: "manual", manual: true})
	if err != nil {
		t.Fatal(err)
	}
	go sess.run()
	defer func() {
		sess.stop()
		sess.wait()
	}()
	select {
	case <-sess.ready:
	case <-time.After(2 * time.Second):
		t.Fatal("session did not become ready")
	}

	var start streamStart
	select {
	case start = <-gotStart:
	case <-time.After(5 * time.Second):
		t.Fatal("backend did not receive a start message")
	}
	if start.Type != "start" || start.SchemaVersion != streamSchemaVersion || start.SessionID != sess.id {
		t.Fatalf("unexpected start message: %+v", start)
	}
	if start.VideoCodec != avframe.CodecH264.String() || start.VideoSequenceHeaderB64 == "" {
		t.Fatalf("start message lacks video metadata: %+v", start)
	}

	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 0, 0, []byte{1}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe, 50, 50, []byte{2}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 200, 200, []byte{3}))

	var window job
	select {
	case window = <-gotWindow:
	case <-time.After(5 * time.Second):
		t.Fatal("backend did not receive a window")
	}
	if window.Type != "window" || window.SchemaVersion != streamSchemaVersion || window.Video == nil || len(window.Video.Frames) == 0 {
		t.Fatalf("unexpected window message: %+v", window)
	}
	if window.Window.StartMS != 0 {
		t.Fatalf("window start = %d, want 0", window.Window.StartMS)
	}

	select {
	case events := <-eventsCh:
		if len(events) != 1 || events[0].Type != "object" || events[0].Text != "person" {
			t.Fatalf("unexpected events: %+v", events)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no analysis event was emitted")
	}
}

func TestManualSessionAPI(t *testing.T) {
	cfg := analyzeTestConfig()
	cfg.Analyze = config.AnalyzeConfig{
		Enabled:       true,
		Mode:          "jobs",
		Endpoint:      "http://127.0.0.1:1/analyze",
		StreamPattern: "live/*",
		Interval:      time.Second,
		Timeout:       time.Second,
		QueueSize:     4,
		Workers:       1,
		MaxJobBytes:   1 << 20,
		MaxFrames:     100,
		Video:         true,
	}
	s := core.NewServer(cfg)
	stream, err := s.StreamHub().GetOrCreate("live/test")
	if err != nil {
		t.Fatal(err)
	}
	pub := &testPublisher{id: "pub-1", info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264}}
	if err := stream.SetPublisher(pub); err != nil {
		t.Fatal(err)
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x67, 0x42}))

	m := NewModule()
	m.server = s
	m.cfg.Store(&cfg.Analyze)
	m.jobs = make(chan *job, 4)
	t.Cleanup(func() { _ = m.Close() })

	post := func(body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/analyze/sessions", strings.NewReader(body))
		recorder := httptest.NewRecorder()
		m.handleStartSession(recorder, request)
		return recorder
	}

	recorder := post(`{"stream_key":"live/test","interval_ms":250}`)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("start status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var created struct {
		Session SessionInfo `json:"session"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Session.ID == "" || !created.Session.Manual || created.Session.Mode != "jobs" {
		t.Fatalf("unexpected session: %+v", created.Session)
	}
	if created.Session.Backend != config.DefaultAnalyzeBackend || created.Session.Trigger != "manual" ||
		created.Session.Sampling != config.AnalyzeSamplingAll || created.Session.Format != config.AnalyzeFormatRaw ||
		created.Session.AudioFormat != config.AnalyzeAudioFormatRaw || created.Session.VAD {
		t.Fatalf("unexpected session policy view: %+v", created.Session)
	}
	if created.Session.ExpiresAt != nil {
		t.Fatalf("manual session without duration should not expire: %+v", created.Session)
	}

	// A second session on the same stream is allowed and may override sampling.
	second := post(`{"stream_key":"live/test","sampling":"keyframes"}`)
	if second.Code != http.StatusCreated {
		t.Fatalf("second start status = %d, body = %s", second.Code, second.Body.String())
	}
	var secondCreated struct {
		Session SessionInfo `json:"session"`
	}
	if err := json.Unmarshal(second.Body.Bytes(), &secondCreated); err != nil {
		t.Fatal(err)
	}
	if secondCreated.Session.ID == "" || secondCreated.Session.ID == created.Session.ID {
		t.Fatalf("second session id = %q, first = %q", secondCreated.Session.ID, created.Session.ID)
	}
	if secondCreated.Session.Sampling != config.AnalyzeSamplingKeyframes {
		t.Fatalf("second session sampling = %q, want keyframes", secondCreated.Session.Sampling)
	}

	// The default per-stream limit is four sessions.
	for i := 0; i < 2; i++ {
		if recorder := post(`{"stream_key":"live/test"}`); recorder.Code != http.StatusCreated {
			t.Fatalf("session %d start status = %d, body = %s", i+3, recorder.Code, recorder.Body.String())
		}
	}
	if recorder := post(`{"stream_key":"live/test"}`); recorder.Code != http.StatusConflict {
		t.Fatalf("over-limit start status = %d, want 409", recorder.Code)
	}

	if recorder := post(`{"stream_key":"live/missing"}`); recorder.Code != http.StatusNotFound {
		t.Fatalf("missing stream status = %d, want 404", recorder.Code)
	}
	if recorder := post(`{"stream_key":"live/test","interval_ms":50}`); recorder.Code != http.StatusBadRequest {
		t.Fatalf("bad interval status = %d, want 400", recorder.Code)
	}
	if recorder := post(`{"stream_key":"live/test","backend":"missing"}`); recorder.Code != http.StatusBadRequest {
		t.Fatalf("unknown backend status = %d, want 400", recorder.Code)
	}
	if recorder := post(`{"stream_key":"live/test","sampling":"every"}`); recorder.Code != http.StatusBadRequest {
		t.Fatalf("bad sampling status = %d, want 400", recorder.Code)
	}
	if recorder := post(`{"stream_key":"live/test","format":"jpeg"}`); recorder.Code != http.StatusBadRequest {
		t.Fatalf("jpeg without sampling status = %d, want 400", recorder.Code)
	}
	if recorder := post(`{"stream_key":"live/test","duration_ms":10}`); recorder.Code != http.StatusBadRequest {
		t.Fatalf("bad duration status = %d, want 400", recorder.Code)
	}

	list := httptest.NewRecorder()
	m.handleListSessions(list, httptest.NewRequest(http.MethodGet, "/api/v1/analyze/sessions", nil))
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), created.Session.ID) ||
		!strings.Contains(list.Body.String(), secondCreated.Session.ID) {
		t.Fatalf("list status = %d, body = %s", list.Code, list.Body.String())
	}

	stopRequest := httptest.NewRequest(http.MethodDelete, "/api/v1/analyze/sessions/"+created.Session.ID, nil)
	stopRequest.SetPathValue("session_id", created.Session.ID)
	stop := httptest.NewRecorder()
	m.handleStopSession(stop, stopRequest)
	if stop.Code != http.StatusOK {
		t.Fatalf("stop status = %d, body = %s", stop.Code, stop.Body.String())
	}
	stopRequest = httptest.NewRequest(http.MethodDelete, "/api/v1/analyze/sessions/"+secondCreated.Session.ID, nil)
	stopRequest.SetPathValue("session_id", secondCreated.Session.ID)
	stop = httptest.NewRecorder()
	m.handleStopSession(stop, stopRequest)
	if stop.Code != http.StatusOK {
		t.Fatalf("second stop status = %d, body = %s", stop.Code, stop.Body.String())
	}
	m.mu.Lock()
	for _, sess := range m.sessions {
		sess.stop()
	}
	m.mu.Unlock()

	deadline := time.Now().Add(2 * time.Second)
	for {
		m.mu.Lock()
		remaining := len(m.sessions)
		m.mu.Unlock()
		if remaining == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("manual session was not removed after stop")
		}
		time.Sleep(10 * time.Millisecond)
	}

	missingStop := httptest.NewRequest(http.MethodDelete, "/api/v1/analyze/sessions/ana_missing", nil)
	missingStop.SetPathValue("session_id", "ana_missing")
	missing := httptest.NewRecorder()
	m.handleStopSession(missing, missingStop)
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing stop status = %d, want 404", missing.Code)
	}
}

func TestManualSessionDisabled(t *testing.T) {
	m := NewModule()
	m.server = core.NewServer(&config.Config{})
	m.cfg.Store(&config.AnalyzeConfig{})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/analyze/sessions", strings.NewReader(`{"stream_key":"live/test"}`))
	recorder := httptest.NewRecorder()
	m.handleStartSession(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("disabled status = %d, want 503", recorder.Code)
	}
}

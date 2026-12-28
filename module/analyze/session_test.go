package analyze

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

type testPublisher struct {
	id   string
	info *avframe.MediaInfo
}

func (p *testPublisher) ID() string                    { return p.id }
func (p *testPublisher) MediaInfo() *avframe.MediaInfo { return p.info }
func (p *testPublisher) Close() error                  { return nil }

func analyzeTestConfig() *config.Config {
	return &config.Config{
		Stream: config.StreamConfig{
			GOPCache:           true,
			GOPCacheNum:        1,
			RingBufferSize:     256,
			IdleTimeout:        5 * time.Second,
			NoPublisherTimeout: 3 * time.Second,
		},
	}
}

func TestSessionBuildsWindow(t *testing.T) {
	cfg := analyzeTestConfig()
	cfg.Analyze = config.AnalyzeConfig{
		Enabled:       true,
		Endpoint:      "http://127.0.0.1:1/analyze",
		StreamPattern: "*",
		Interval:      100 * time.Millisecond,
		Timeout:       time.Second,
		QueueSize:     4,
		Workers:       1,
		MaxJobBytes:   1 << 20,
		MaxFrames:     100,
		Video:         true,
		Audio:         true,
	}
	s := core.NewServer(cfg)
	stream, err := s.StreamHub().GetOrCreate("live/test")
	if err != nil {
		t.Fatal(err)
	}
	pub := &testPublisher{
		id:   "pub-1",
		info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264, AudioCodec: avframe.CodecAAC, SampleRate: 44100, Channels: 2},
	}
	if err := stream.SetPublisher(pub); err != nil {
		t.Fatal(err)
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x67, 0x42}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x12, 0x10}))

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

	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 0, 0, []byte{1}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeInterframe, 0, 0, []byte{2}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe, 50, 50, []byte{3}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeInterframe, 40, 40, []byte{4}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 200, 200, []byte{5}))

	var got *job
	select {
	case got = <-m.jobs:
	case <-time.After(2 * time.Second):
		t.Fatal("no analysis job was produced")
	}
	if got.StreamKey != "live/test" || got.PublisherID != "pub-1" {
		t.Fatalf("unexpected job identity: %+v", got)
	}
	if got.Window.StartMS != 0 || got.Window.EndMS != 50 {
		t.Fatalf("unexpected job window: %+v", got.Window)
	}
	if got.Video == nil || len(got.Video.Frames) != 2 {
		t.Fatalf("unexpected video frames: %+v", got.Video)
	}
	if got.Video.Frames[0].Type != "keyframe" {
		t.Fatalf("job does not start at a keyframe: %+v", got.Video.Frames)
	}
	if got.Audio == nil || len(got.Audio.Frames) != 2 {
		t.Fatalf("unexpected audio frames: %+v", got.Audio)
	}

	sess.stop()
	sess.wait()
}

func TestSessionAudioOnlyStartsOnFirstAudioFrame(t *testing.T) {
	cfg := analyzeTestConfig()
	cfg.Analyze = config.AnalyzeConfig{
		Enabled:       true,
		Endpoint:      "http://127.0.0.1:1/analyze",
		StreamPattern: "*",
		Interval:      50 * time.Millisecond,
		Timeout:       time.Second,
		QueueSize:     4,
		Workers:       1,
		MaxJobBytes:   1 << 20,
		MaxFrames:     100,
		Video:         true,
		Audio:         true,
	}
	s := core.NewServer(cfg)
	stream, err := s.StreamHub().GetOrCreate("live/audio")
	if err != nil {
		t.Fatal(err)
	}
	pub := &testPublisher{
		id:   "pub-audio",
		info: &avframe.MediaInfo{AudioCodec: avframe.CodecAAC, SampleRate: 16000, Channels: 1},
	}
	if err := stream.SetPublisher(pub); err != nil {
		t.Fatal(err)
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x12, 0x08}))

	m := NewModule()
	m.server = s
	m.cfg.Store(&cfg.Analyze)
	m.jobs = make(chan *job, 4)
	t.Cleanup(m.cancel)

	sess, err := newSession(m, stream, "live/audio", "pub-audio", 0, cfg.Analyze, sessionOptions{backend: config.DefaultAnalyzeBackend, trigger: "manual", manual: true})
	if err != nil {
		t.Fatal(err)
	}
	go sess.run()
	select {
	case <-sess.ready:
	case <-time.After(2 * time.Second):
		t.Fatal("session did not become ready")
	}

	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeInterframe, 0, 0, []byte{1}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeInterframe, 40, 40, []byte{2}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeInterframe, 100, 100, []byte{3}))

	var got *job
	select {
	case got = <-m.jobs:
	case <-time.After(2 * time.Second):
		t.Fatal("no audio-only analysis job was produced")
	}
	if got.Video != nil {
		t.Fatalf("audio-only job unexpectedly has video: %+v", got.Video)
	}
	if got.Audio == nil || len(got.Audio.Frames) != 2 {
		t.Fatalf("unexpected audio-only frames: %+v", got.Audio)
	}
	if got.Audio.SampleRate != 16000 || got.Audio.Channels != 1 {
		t.Fatalf("audio-only track metadata was not propagated: %+v", got.Audio)
	}
	if got.Window.StartMS != 0 || got.Window.EndMS != 40 {
		t.Fatalf("unexpected audio-only window: %+v", got.Window)
	}

	sess.stop()
	sess.wait()
}

func TestModuleRegistersStatusHandler(t *testing.T) {
	cfg := analyzeTestConfig()
	cfg.Analyze = config.AnalyzeConfig{
		Enabled:       true,
		Endpoint:      "http://127.0.0.1:1/analyze",
		StreamPattern: "*",
		Interval:      time.Second,
		Timeout:       time.Second,
		QueueSize:     1,
		Workers:       1,
		MaxJobBytes:   1024,
		MaxFrames:     1,
		Video:         true,
		Audio:         true,
	}
	s := core.NewServer(cfg)
	m := NewModule()
	if err := m.Init(s); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })

	if _, ok := s.APIHandlers()["GET /api/v1/analyze/status"]; !ok {
		t.Fatal("analysis status handler was not registered on the API server")
	}
}

func TestProcessEmitsAnalysisResultEvent(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"events":[{"type":"transcript","text":"hello"}]}`))
	}))
	defer backend.Close()

	s := core.NewServer(analyzeTestConfig())
	captured := make(chan *core.EventContext, 1)
	s.GetEventBus().Register(core.HookRegistration{
		Event: core.EventAnalysisResult,
		Mode:  core.HookAsync,
		Handler: func(ctx *core.EventContext) error {
			captured <- ctx
			return nil
		},
	})

	m := NewModule()
	m.server = s
	analyzeCfg := config.AnalyzeConfig{Enabled: true, Endpoint: backend.URL, Timeout: time.Second}
	m.cfg.Store(&analyzeCfg)
	t.Cleanup(m.cancel)

	m.process(&job{
		SchemaVersion: jobSchemaVersion,
		JobID:         "job-1",
		StreamKey:     "live/test",
		PublisherID:   "pub-1",
		Window:        jobWindow{StartMS: 0, EndMS: 100},
		Video: &jobTrack{
			Codec:  "H264",
			Frames: []jobFrame{{Type: "keyframe", DTSMS: 0, PTSMS: 0, PayloadB64: "AQ=="}},
		},
	})

	select {
	case ctx := <-captured:
		if ctx.StreamKey != "live/test" || ctx.Protocol != "analyze" || ctx.PublisherID != "pub-1" {
			t.Fatalf("unexpected event context: %+v", ctx)
		}
		if ctx.Extra["job_id"] != "job-1" {
			t.Fatalf("event missing job_id: %+v", ctx.Extra)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no analysis result event was emitted")
	}
}

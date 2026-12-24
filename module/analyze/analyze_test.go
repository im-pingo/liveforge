package analyze

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

func TestMatchPattern(t *testing.T) {
	tests := []struct {
		pattern string
		key     string
		want    bool
	}{
		{"*", "live/test", true},
		{"", "anything", true},
		{"live/*", "live/test", true},
		{"live/*", "other/test", false},
		{"live/test", "live/test", true},
		{"live/test", "live/other", false},
	}
	for _, tt := range tests {
		if got := matchPattern(tt.pattern, tt.key); got != tt.want {
			t.Errorf("matchPattern(%q, %q) = %v, want %v", tt.pattern, tt.key, got, tt.want)
		}
	}
}

func TestBuilderWindow(t *testing.T) {
	cfg := config.AnalyzeConfig{Interval: 100 * time.Millisecond, MaxJobBytes: 1 << 20, MaxFrames: 10}
	info := trackInfo{
		VideoSequenceHeader: []byte{0x67, 0x42},
		AudioSequenceHeader: []byte{0x12, 0x10},
		SampleRate:          44100,
		Channels:            2,
	}
	key := avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 0, 0, []byte{1, 2})
	b := newBuilder(key, info, samplingPolicy{kind: config.AnalyzeSamplingAll, format: config.AnalyzeFormatRaw, audioFormat: config.AnalyzeAudioFormatRaw})
	b.add(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeInterframe, 20, 20, []byte{3}))
	b.add(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe, 50, 50, []byte{4}))

	if b.rawBytes != 4 || b.frameCount != 3 {
		t.Fatalf("unexpected accumulation: bytes=%d frames=%d", b.rawBytes, b.frameCount)
	}
	if b.full(&cfg) {
		t.Fatal("window should not be full")
	}

	j := b.build("job-1", "live/test", "pub-1", 7, 9)
	if j.SchemaVersion != jobSchemaVersion || j.JobID != "job-1" || j.PublisherID != "pub-1" {
		t.Fatalf("unexpected job metadata: %+v", j)
	}
	if j.Window.StartMS != 0 || j.Window.EndMS != 50 {
		t.Fatalf("unexpected window: %+v", j.Window)
	}
	if j.Video == nil || j.Video.Codec != "H264" || len(j.Video.Frames) != 2 {
		t.Fatalf("unexpected video track: %+v", j.Video)
	}
	if j.Video.SequenceHeaderB64 != base64.StdEncoding.EncodeToString(info.VideoSequenceHeader) {
		t.Fatal("video sequence header was not propagated")
	}
	if j.Video.Frames[0].Type != "keyframe" || j.Video.Frames[1].Type != "interframe" {
		t.Fatalf("unexpected frame types: %+v", j.Video.Frames)
	}
	if j.Audio == nil || j.Audio.Codec != "AAC" || j.Audio.SampleRate != 44100 || j.Audio.Channels != 2 {
		t.Fatalf("unexpected audio track: %+v", j.Audio)
	}
}

func TestBoundEvents(t *testing.T) {
	in := []analysisEvent{{Type: "  "}}
	for i := 0; i < maxEventsPerJob+10; i++ {
		in = append(in, analysisEvent{
			Type:   "test",
			Text:   strings.Repeat("t", maxEventText+10),
			Labels: []string{strings.Repeat("l", maxEventLabel+10)},
			Data:   map[string]any{"blob": strings.Repeat("d", maxEventData)},
		})
	}
	out := boundEvents(in)
	// The leading blank-type event is dropped after the truncation step.
	if len(out) != maxEventsPerJob-1 {
		t.Fatalf("boundEvents returned %d events, want %d", len(out), maxEventsPerJob-1)
	}
	for _, event := range out {
		if event.Type != "test" {
			t.Fatalf("boundEvents kept a blank event type: %+v", event)
		}
	}
	if utf8.RuneCountInString(out[0].Text) != maxEventText {
		t.Fatalf("text was not bounded: %d runes", utf8.RuneCountInString(out[0].Text))
	}
	if utf8.RuneCountInString(out[0].Labels[0]) != maxEventLabel {
		t.Fatalf("label was not bounded: %d runes", utf8.RuneCountInString(out[0].Labels[0]))
	}
	if out[0].Data != nil {
		t.Fatal("oversized event data should be dropped")
	}
}

func TestPostJobSendsHeadersAndParsesEvents(t *testing.T) {
	var got job
	var header string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header = r.Header.Get("X-Test")
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("content type = %q, want application/json", ct)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode job: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"events":[{"type":"transcript","text":"hello","start_ms":0,"end_ms":100,"labels":["zh"]}]}`))
	}))
	defer backend.Close()

	cfg := config.AnalyzeConfig{
		Endpoint: backend.URL,
		Timeout:  time.Second,
		Headers:  map[string]string{"X-Test": "ok"},
	}
	j := &job{
		SchemaVersion: jobSchemaVersion,
		JobID:         "job-1",
		StreamKey:     "live/test",
		Window:        jobWindow{StartMS: 0, EndMS: 100},
		Video: &jobTrack{
			Codec:  "H264",
			Frames: []jobFrame{{Type: "keyframe", DTSMS: 0, PTSMS: 0, PayloadB64: "AQ=="}},
		},
	}
	events, _, _, err := postJob(context.Background(), &http.Client{}, cfg, j)
	if err != nil {
		t.Fatalf("postJob: %v", err)
	}
	if header != "ok" {
		t.Fatalf("X-Test header = %q, want ok", header)
	}
	if got.JobID != "job-1" || got.Video == nil || len(got.Video.Frames) != 1 {
		t.Fatalf("backend received unexpected job: %+v", got)
	}
	if len(events) != 1 || events[0].Text != "hello" || len(events[0].Labels) != 1 {
		t.Fatalf("unexpected events: %+v", events)
	}
}

func TestPostJobRejectsNon2xx(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer backend.Close()

	_, _, _, err := postJob(context.Background(), &http.Client{}, config.AnalyzeConfig{Endpoint: backend.URL}, &job{})
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("error = %v, want HTTP 500", err)
	}
}

func TestPostJobRejectsOversizedResponse(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("a"), maxResponseBytes+1))
	}))
	defer backend.Close()

	_, _, _, err := postJob(context.Background(), &http.Client{}, config.AnalyzeConfig{Endpoint: backend.URL}, &job{})
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("error = %v, want bounded response rejection", err)
	}
}

func TestRedactEndpoint(t *testing.T) {
	got := redactEndpoint("https://user:pass@example.com/analyze?token=secret#fragment")
	if got != "https://example.com/analyze" {
		t.Fatalf("redactEndpoint() = %q", got)
	}
	if redactEndpoint("") != "" || redactEndpoint("://bad") != "" {
		t.Fatal("redactEndpoint should return an empty string for empty or invalid input")
	}
}

func TestStatusRedactsEndpoint(t *testing.T) {
	cfg := config.AnalyzeConfig{ //nolint:gosec // the embedded credentials are the input under test
		Enabled:       true,
		Endpoint:      "https://user:pass@example.com/analyze?token=secret",
		StreamPattern: "*",
	}
	m := NewModule()
	m.cfg.Store(&cfg)
	st := m.status()
	if strings.Contains(st.Endpoint, "user") || strings.Contains(st.Endpoint, "pass") || strings.Contains(st.Endpoint, "token") {
		t.Fatalf("status endpoint leaked credentials: %q", st.Endpoint)
	}
	if st.Endpoint != "https://example.com/analyze" {
		t.Fatalf("status endpoint = %q", st.Endpoint)
	}
}

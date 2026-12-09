package capture

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/im-pingo/liveforge/pkg/muxer/fmp4"
)

type testPublisher struct {
	id   string
	info *avframe.MediaInfo
}

func (p *testPublisher) ID() string                    { return p.id }
func (p *testPublisher) MediaInfo() *avframe.MediaInfo { return p.info }
func (p *testPublisher) Close() error                  { return nil }

func testAVCConfig() []byte {
	sps := []byte{0x67, 0x42, 0x00, 0x1E, 0x95, 0xA8, 0x14, 0x01}
	pps := []byte{0x68, 0xCE, 0x3C, 0x80}
	record := []byte{0x01, sps[1], sps[2], sps[3], 0xFF, 0xE1,
		byte(len(sps) >> 8), byte(len(sps))} //nolint:gosec // fixture NAL lengths are below 256
	record = append(record, sps...)
	record = append(record, 0x01, byte(len(pps)>>8), byte(len(pps))) //nolint:gosec // fixture NAL lengths are below 256
	return append(record, pps...)
}

func testIDRPayload() []byte {
	return []byte{0x00, 0x00, 0x00, 0x02, 0x65, 0x88}
}

func testInterPayload() []byte {
	return []byte{0x00, 0x00, 0x00, 0x02, 0x41, 0x9A}
}

func newCaptureTest(t *testing.T, mutate func(*config.CaptureConfig)) (*Module, *core.Server, *core.Stream) {
	t.Helper()
	cfg := &config.Config{
		Stream: config.StreamConfig{
			GOPCache:           true,
			GOPCacheNum:        1,
			RingBufferSize:     256,
			IdleTimeout:        5 * time.Second,
			NoPublisherTimeout: 3 * time.Second,
		},
		Capture: config.CaptureConfig{
			Enabled:             true,
			StreamPattern:       "*",
			FFmpegPath:          "ffmpeg",
			OutputDir:           t.TempDir(),
			SnapshotTimeout:     2 * time.Second,
			ClipTimeout:         5 * time.Second,
			DefaultClipDuration: time.Second,
			MaxClipDuration:     10 * time.Second,
			MaxConcurrent:       1,
			QueueSize:           4,
			MaxArtifacts:        8,
			Retention:           time.Hour,
			MaxArtifactBytes:    1 << 20,
		},
	}
	if mutate != nil {
		mutate(&cfg.Capture)
	}
	server := core.NewServer(cfg)
	module := NewModule()
	if err := module.Init(server); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = module.Close() })

	stream, err := server.StreamHub().GetOrCreate("live/test")
	if err != nil {
		t.Fatal(err)
	}
	publisher := &testPublisher{
		id: "pub-1",
		info: &avframe.MediaInfo{
			VideoCodec: avframe.CodecH264,
			AudioCodec: avframe.CodecAAC,
			Width:      640,
			Height:     480,
			SampleRate: 44100,
			Channels:   2,
		},
	}
	if err := stream.SetPublisher(publisher); err != nil {
		t.Fatal(err)
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264,
		avframe.FrameTypeSequenceHeader, 0, 0, testAVCConfig()))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC,
		avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x12, 0x10}))
	return module, server, stream
}

func TestHandleSnapshotProducesJPEG(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the snapshot test uses a POSIX shell stub")
	}
	module, _, stream := newCaptureTest(t, nil)
	module.command = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "/bin/sh", "-c", `cat >/dev/null; printf '\377\330\377\340fake\377\331'`)
	}

	request := httptest.NewRequest(http.MethodPost, "/api/v1/captures/snapshot/live/test", nil)
	request.SetPathValue("stream_key", "live/test")
	recorder := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		module.handleSnapshot(recorder, request)
		close(done)
	}()
	writeKeyframesUntilDone(t, stream, done)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var artifact Artifact
	if err := json.Unmarshal(recorder.Body.Bytes(), &artifact); err != nil {
		t.Fatal(err)
	}
	if artifact.State != StateReady || artifact.Kind != KindSnapshot || artifact.ContentType != "image/jpeg" {
		t.Fatalf("artifact = %+v", artifact)
	}

	contentRequest := httptest.NewRequest(http.MethodGet, "/api/v1/captures/"+artifact.ID+"/content", nil)
	contentRequest.SetPathValue("capture_id", artifact.ID)
	contentRecorder := httptest.NewRecorder()
	module.handleContent(contentRecorder, contentRequest)
	if contentRecorder.Code != http.StatusOK {
		t.Fatalf("content status = %d, body = %s", contentRecorder.Code, contentRecorder.Body.String())
	}
	if !isJPEG(contentRecorder.Body.Bytes()) {
		t.Fatalf("content is not a JPEG: %x", contentRecorder.Body.Bytes()[:8])
	}
	if got := module.status().Snapshots; got != 1 {
		t.Fatalf("snapshot counter = %d", got)
	}
}

func TestHandleSnapshotRejectsStreamWithoutVideo(t *testing.T) {
	module, server, _ := newCaptureTest(t, nil)
	stream, err := server.StreamHub().GetOrCreate("live/audio")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.SetPublisher(&testPublisher{
		id:   "pub-audio",
		info: &avframe.MediaInfo{AudioCodec: avframe.CodecAAC, SampleRate: 44100, Channels: 2},
	}); err != nil {
		t.Fatal(err)
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC,
		avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x12, 0x10}))

	request := httptest.NewRequest(http.MethodPost, "/api/v1/captures/snapshot/live/audio", nil)
	request.SetPathValue("stream_key", "live/audio")
	recorder := httptest.NewRecorder()
	module.handleSnapshot(recorder, request)

	if recorder.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var artifact Artifact
	if err := json.Unmarshal(recorder.Body.Bytes(), &artifact); err != nil {
		t.Fatal(err)
	}
	if artifact.State != StateFailed {
		t.Fatalf("artifact state = %s", artifact.State)
	}
}

func TestHandleSnapshotRejectsUnmatchedStream(t *testing.T) {
	module, _, _ := newCaptureTest(t, func(cfg *config.CaptureConfig) {
		cfg.StreamPattern = "camera/*"
	})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/captures/snapshot/live/test", nil)
	request.SetPathValue("stream_key", "live/test")
	recorder := httptest.NewRecorder()
	module.handleSnapshot(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}

func TestCaptureDisabledRejectsRequests(t *testing.T) {
	cfg := &config.Config{Capture: config.CaptureConfig{Enabled: false}}
	server := core.NewServer(cfg)
	module := NewModule()
	if err := module.Init(server); err != nil {
		t.Fatal(err)
	}
	defer module.Close()

	request := httptest.NewRequest(http.MethodPost, "/api/v1/captures/snapshot/live/test", nil)
	request.SetPathValue("stream_key", "live/test")
	recorder := httptest.NewRecorder()
	module.handleSnapshot(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}

func TestHandleCreateClipProducesPlayableMP4(t *testing.T) {
	module, _, stream := newCaptureTest(t, nil)
	stop := make(chan struct{})
	defer close(stop)
	go writeLiveFrames(stream, stop)

	request := httptest.NewRequest(http.MethodPost, "/api/v1/captures/clips/live/test",
		strings.NewReader(`{"duration_seconds":1}`))
	request.SetPathValue("stream_key", "live/test")
	recorder := httptest.NewRecorder()
	module.handleCreateClip(recorder, request)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var accepted Artifact
	if err := json.Unmarshal(recorder.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}

	ready := waitForArtifact(t, module, accepted.ID, 5*time.Second)
	if ready.State != StateReady {
		t.Fatalf("artifact = %+v", ready)
	}
	if ready.ContentType != "video/mp4" || ready.SizeBytes == 0 {
		t.Fatalf("artifact = %+v", ready)
	}
	if ready.DurationMS < 900 || ready.DurationMS > 2500 {
		t.Fatalf("clip duration = %d ms", ready.DurationMS)
	}

	file, _, ok := module.store.open(context.Background(), accepted.ID)
	if !ok {
		t.Fatal("clip content is unavailable")
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data[4:8]); got != "ftyp" {
		t.Fatalf("clip does not start with ftyp: %q", got)
	}
	moof := bytes.Index(data, []byte("moof"))
	if moof < 4 {
		t.Fatal("clip has no moof box")
	}
	demuxer, err := fmp4.NewDemuxer(data[:moof-4])
	if err != nil {
		t.Fatalf("parse clip init segment: %v", err)
	}
	frames, err := demuxer.Parse(data[moof-4:])
	if err != nil {
		t.Fatalf("parse clip media segments: %v", err)
	}
	if len(frames) == 0 {
		t.Fatal("clip has no frames")
	}
	videoFrames := 0
	for _, frame := range frames {
		if frame.MediaType.IsVideo() {
			videoFrames++
		}
	}
	if videoFrames == 0 {
		t.Fatal("clip has no video frames")
	}
}

func TestHandleCreateClipRejectsInvalidDuration(t *testing.T) {
	module, _, _ := newCaptureTest(t, nil)
	for _, body := range []string{
		`{"duration_seconds":0.5}`,
		`{"duration_seconds":999}`,
		`{"duration_seconds":-1}`,
		`not json`,
	} {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/captures/clips/live/test", strings.NewReader(body))
		request.SetPathValue("stream_key", "live/test")
		recorder := httptest.NewRecorder()
		module.handleCreateClip(recorder, request)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("body %q: status = %d, want 400", body, recorder.Code)
		}
	}
}

func TestHandleListAndGetBounds(t *testing.T) {
	module, _, _ := newCaptureTest(t, nil)

	request := httptest.NewRequest(http.MethodGet, "/api/v1/captures?limit=0", nil)
	recorder := httptest.NewRecorder()
	module.handleList(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("invalid limit status = %d", recorder.Code)
	}

	request = httptest.NewRequest(http.MethodGet, "/api/v1/captures", nil)
	recorder = httptest.NewRecorder()
	module.handleList(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("list status = %d", recorder.Code)
	}

	request = httptest.NewRequest(http.MethodGet, "/api/v1/captures/../../etc/passwd", nil)
	request.SetPathValue("capture_id", "../../etc/passwd")
	recorder = httptest.NewRecorder()
	module.handleGet(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("invalid id status = %d", recorder.Code)
	}

	request = httptest.NewRequest(http.MethodGet, "/api/v1/captures/cap_0011223344556677", nil)
	request.SetPathValue("capture_id", "cap_0011223344556677")
	recorder = httptest.NewRecorder()
	module.handleGet(recorder, request)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("unknown id status = %d", recorder.Code)
	}
}

func writeKeyframesUntilDone(t *testing.T, stream *core.Stream, done <-chan struct{}) {
	t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.After(3 * time.Second)
	dts := int64(0)
	for {
		select {
		case <-done:
			return
		case <-timeout:
			t.Fatal("snapshot handler did not finish")
		case <-ticker.C:
			dts += 40
			stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264,
				avframe.FrameTypeKeyframe, dts, dts, testIDRPayload()))
		}
	}
}

func writeLiveFrames(stream *core.Stream, stop <-chan struct{}) {
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	dts := int64(0)
	index := 0
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			dts += 40
			index++
			frameType := avframe.FrameTypeInterframe
			payload := testInterPayload()
			if index%10 == 1 {
				frameType = avframe.FrameTypeKeyframe
				payload = testIDRPayload()
			}
			stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264,
				frameType, dts, dts, payload))
			if index%2 == 0 {
				stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC,
					avframe.FrameTypeInterframe, dts, dts, []byte{0x21, 0x10, 0x04}))
			}
		}
	}
}

func waitForArtifact(t *testing.T, module *Module, id string, timeout time.Duration) Artifact {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		artifact, ok := module.store.get(id)
		if ok && artifact.State != StateRunning {
			return artifact
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("artifact %s did not finish within %s", id, timeout)
	return Artifact{}
}

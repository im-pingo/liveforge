package record

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	gb28181 "github.com/im-pingo/liveforge/module/gb28181"
	"github.com/im-pingo/liveforge/pkg/avframe"
	flvmux "github.com/im-pingo/liveforge/pkg/muxer/flv"
	"github.com/im-pingo/liveforge/pkg/muxer/fmp4"
	tsmux "github.com/im-pingo/liveforge/pkg/muxer/ts"
)

func newTestConfig(dir string) *config.Config {
	return &config.Config{
		Record: config.RecordConfig{
			Enabled:       true,
			StreamPattern: "*",
			Format:        "flv",
			Path:          filepath.Join(dir, "{stream_key}", "{date}_{time}.flv"),
		},
		Stream: config.StreamConfig{
			GOPCache:           true,
			GOPCacheNum:        1,
			RingBufferSize:     256,
			IdleTimeout:        5 * time.Second,
			NoPublisherTimeout: 3 * time.Second,
		},
	}
}

type testPublisher struct {
	id   string
	info *avframe.MediaInfo
}

func (p *testPublisher) ID() string                    { return p.id }
func (p *testPublisher) MediaInfo() *avframe.MediaInfo { return p.info }
func (p *testPublisher) Close() error                  { return nil }

func TestRecordSessionStopZeroValueIsNoOp(t *testing.T) {
	var session RecordSession
	session.Stop()
}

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
		got := matchPattern(tt.pattern, tt.key)
		if got != tt.want {
			t.Errorf("matchPattern(%q, %q) = %v, want %v", tt.pattern, tt.key, got, tt.want)
		}
	}
}

func TestFileWriterCreatesFile(t *testing.T) {
	dir := t.TempDir()
	cfg := config.RecordConfig{
		Path: filepath.Join(dir, "{stream_key}", "{date}_{time}.flv"),
	}

	w, err := NewFileWriter("live/test", cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	if w.FilePath() == "" {
		t.Error("expected non-empty file path")
	}

	// Write a video frame
	frame := avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe,
		0, 0, []byte{0x00, 0x01, 0x02, 0x03},
	)
	if err := w.WriteFrame(frame); err != nil {
		t.Fatalf("write frame: %v", err)
	}

	w.Close()

	// Verify file exists and has content
	info, err := os.Stat(w.FilePath())
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Size() == 0 {
		t.Error("expected non-empty file")
	}
}

func TestRecordSessionEndToEnd(t *testing.T) {
	dir := t.TempDir()
	cfg := newTestConfig(dir)
	s := core.NewServer(cfg)

	hub := s.StreamHub()
	stream, err := hub.GetOrCreate("live/rec")
	if err != nil {
		t.Fatal(err)
	}
	pub := &testPublisher{
		id:   "pub-rec",
		info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264},
	}
	if err := stream.SetPublisher(pub); err != nil {
		t.Fatal(err)
	}

	session, err := NewRecordSession("live/rec", stream, cfg.Record)
	if err != nil {
		t.Fatal(err)
	}

	// Run session in background
	done := make(chan struct{})
	go func() {
		session.Run()
		close(done)
	}()

	// Write some frames
	stream.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe,
		0, 0, []byte{0x00, 0x01, 0x02, 0x03},
	))
	stream.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe,
		33, 33, []byte{0x04, 0x05},
	))
	stream.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe,
		66, 66, []byte{0x06, 0x07},
	))

	time.Sleep(100 * time.Millisecond)
	session.Stop()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("session did not stop in time")
	}

	// Verify file was created
	filePath := session.writer.FilePath()
	info, err := os.Stat(filePath)
	if err != nil {
		t.Fatalf("file not created: %v", err)
	}
	if info.Size() == 0 {
		t.Error("expected non-empty recording file")
	}
	t.Logf("recorded %d bytes to %s", info.Size(), filePath)
}

func TestRecordSessionStaleHistoryStartsAtCurrentGeneration(t *testing.T) {
	dir := t.TempDir()
	cfg := newTestConfig(dir)
	stream := core.NewStream("live/stale-record", cfg.Stream, config.LimitsConfig{}, core.NewEventBus())
	defer stream.Close()

	old := &testPublisher{id: "publisher-a", info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264}}
	if err := stream.SetPublisher(old); err != nil {
		t.Fatal(err)
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x67, 0xaa}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 0, 0, []byte{0x65, 0xaa}))

	stream.RemovePublisher()
	current := &testPublisher{id: "publisher-b", info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264}}
	if err := stream.SetPublisher(current); err != nil {
		t.Fatal(err)
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x67, 0xbb}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 0, 0, []byte{0x65, 0xbb}))

	session, err := NewRecordSession("live/stale-record", stream, cfg.Record)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		session.Run()
		close(done)
	}()
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe, 33, 33, []byte{0x41, 0xbc}))
	time.Sleep(100 * time.Millisecond)
	session.Stop()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("record session did not stop")
	}

	data, err := os.ReadFile(session.writer.FilePath())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte{0x65, 0xaa}) || bytes.Contains(data, []byte{0x67, 0xaa}) {
		t.Fatal("recording contains publisher-A media from retained ring history")
	}
	if !bytes.Contains(data, []byte{0x65, 0xbb}) || !bytes.Contains(data, []byte{0x41, 0xbc}) {
		t.Fatalf("recording does not contain publisher-B replay and live media: %x", data)
	}
}

func TestStandaloneRecordSessionAcceptsUndeclaredTracks(t *testing.T) {
	dir := t.TempDir()
	stream := core.NewStream("live/standalone-undeclared", config.StreamConfig{
		RingBufferSize: 32,
	}, config.LimitsConfig{}, core.NewEventBus())
	defer stream.Close()
	session, err := NewRecordSession("live/standalone-undeclared", stream, config.RecordConfig{
		Format: "flv",
		Path:   filepath.Join(dir, "{stream_key}", "record.flv"),
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		session.Run()
		close(done)
	}()
	stream.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader,
		0, 0, []byte{0x01, 0x42, 0x00, 0x1e, 0xff},
	))
	stream.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe,
		0, 0, []byte{0, 0, 0, 2, 0x65, 0x01},
	))
	session.Stop()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("standalone record session did not stop")
	}
	if got := session.writer.BytesWritten(); got == 0 {
		t.Fatal("standalone record session rejected all undeclared media")
	}
}

func TestRecordSessionDoesNotDrainReplacementGeneration(t *testing.T) {
	dir := t.TempDir()
	cfg := newTestConfig(dir)
	stream := core.NewStream("live/stale-drain", cfg.Stream, config.LimitsConfig{}, core.NewEventBus())
	defer stream.Close()

	old := &testPublisher{id: "publisher-a", info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264}}
	if err := stream.SetPublisher(old); err != nil {
		t.Fatal(err)
	}
	session, err := NewRecordSession("live/stale-drain", stream, cfg.Record)
	if err != nil {
		t.Fatal(err)
	}
	defer session.writer.Close()
	session.reader = stream.RingBuffer().NewReaderAt(session.snapshot.LiveCursor)

	stream.RemovePublisher()
	current := &testPublisher{id: "publisher-b", info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264}}
	if err := stream.SetPublisher(current); err != nil {
		t.Fatal(err)
	}
	stream.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe,
		0, 0, []byte{0x65, 0xbc},
	))

	if err := session.drainPendingFrames(); err != nil {
		t.Fatal(err)
	}
	if got := session.writer.BytesWritten(); got != 0 {
		t.Fatalf("replacement generation bytes drained = %d, want 0", got)
	}
}

func TestRecordSessionStartsAfterPublisherRemovalDrainsDirectGenerationOnly(t *testing.T) {
	dir := t.TempDir()
	cfg := newTestConfig(dir)
	cfg.Record.Format = "flv"
	stream := core.NewStream("live/delayed-direct-drain", cfg.Stream, config.LimitsConfig{}, core.NewEventBus())
	defer stream.Close()

	old := &testPublisher{id: "publisher-a", info: &avframe.MediaInfo{AudioCodec: avframe.CodecMP3}}
	if err := stream.SetPublisher(old); err != nil {
		t.Fatal(err)
	}
	session, err := NewRecordSession("live/delayed-direct-drain", stream, cfg.Record)
	if err != nil {
		t.Fatal(err)
	}
	oldPayload := []byte{0xff, 0xfb, 0x11, 0x22, 0x33, 0x44}
	if !stream.WriteFrameForPublisher(old, avframe.NewAVFrame(
		avframe.MediaTypeAudio, avframe.CodecMP3, avframe.FrameTypeInterframe,
		0, 0, oldPayload,
	)) {
		t.Fatal("old-generation frame was rejected")
	}
	stream.RemovePublisher()

	replacement := &testPublisher{id: "publisher-b", info: &avframe.MediaInfo{AudioCodec: avframe.CodecMP3}}
	if setErr := stream.SetPublisher(replacement); setErr != nil {
		t.Fatal(setErr)
	}
	replacementPayload := []byte{0xff, 0xfb, 0xaa, 0xbb, 0xcc, 0xdd}
	if !stream.WriteFrameForPublisher(replacement, avframe.NewAVFrame(
		avframe.MediaTypeAudio, avframe.CodecMP3, avframe.FrameTypeInterframe,
		0, 0, replacementPayload,
	)) {
		t.Fatal("replacement-generation frame was rejected")
	}

	session.Run()
	if status := session.Status(); status.State != RecordingCompleted {
		t.Fatalf("delayed direct recording status = %+v, want completed", status)
	}
	data, err := os.ReadFile(session.writer.FilePath())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, oldPayload) {
		t.Fatal("delayed direct recording omitted the ended generation's pending frame")
	}
	if bytes.Contains(data, replacementPayload) {
		t.Fatal("delayed direct recording included a replacement-generation frame")
	}
}

func TestParseSize(t *testing.T) {
	tests := []struct {
		input string
		want  int64
	}{
		{"512MB", 512 * 1024 * 1024},
		{"1GB", 1024 * 1024 * 1024},
		{"100KB", 100 * 1024},
		{"1024B", 1024},
		{"0MB", 0},
		{"", 0},
		{"invalid", 0},
		{"  256mb  ", 256 * 1024 * 1024}, // case insensitive + whitespace
	}
	for _, tt := range tests {
		got := parseSize(tt.input)
		if got != tt.want {
			t.Errorf("parseSize(%q) = %d, want %d", tt.input, got, tt.want)
		}
	}
}

func TestFileWriterMaxSizeSegmentation(t *testing.T) {
	dir := t.TempDir()
	cfg := config.RecordConfig{
		Path: filepath.Join(dir, "{stream_key}", "{date}_{time}.flv"),
		Segment: config.SegmentConfig{
			MaxSize: "1KB", // very small to trigger rotation
		},
	}

	w, err := NewFileWriter("live/test", cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	firstFile := strings.TrimSuffix(w.FilePath(), ".partial")

	// Write frames until we exceed 1KB
	for i := 0; i < 20; i++ {
		frame := avframe.NewAVFrame(
			avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe,
			int64(i*33), int64(i*33), make([]byte, 200),
		)
		if err := w.WriteFrame(frame); err != nil {
			t.Fatalf("write frame %d: %v", i, err)
		}
	}

	// File should have rotated — current path should differ from first
	currentPartial := w.FilePath()
	if strings.TrimSuffix(currentPartial, ".partial") == firstFile {
		t.Error("expected file rotation due to max_size, but file path didn't change")
	}

	// Both files should exist
	if _, err := os.Stat(firstFile); err != nil {
		t.Errorf("first file should exist: %v", err)
	}
	if _, err := os.Stat(currentPartial); err != nil {
		t.Errorf("current rotated partial file should exist: %v", err)
	}
}

func TestNewFrameWriterFLV(t *testing.T) {
	w := newFrameWriter("flv")
	if _, ok := w.(*flvFrameWriter); !ok {
		t.Errorf("expected flvFrameWriter, got %T", w)
	}

	// New recordings default to fMP4 so audio/video playback uses one browser-friendly format.
	w = newFrameWriter("")
	if _, ok := w.(*fmp4FrameWriter); !ok {
		t.Errorf("default should be fmp4FrameWriter, got %T", w)
	}
}

func TestNewFrameWriterFMP4(t *testing.T) {
	w := newFrameWriter("fmp4")
	if _, ok := w.(*fmp4FrameWriter); !ok {
		t.Errorf("expected fmp4FrameWriter, got %T", w)
	}

	w = newFrameWriter("mp4")
	if _, ok := w.(*mp4FrameWriter); !ok {
		t.Errorf("mp4 should map to mp4FrameWriter, got %T", w)
	}
}

func TestFileWriterFormat(t *testing.T) {
	dir := t.TempDir()

	// FLV
	cfg := config.RecordConfig{
		Format: "flv",
		Path:   filepath.Join(dir, "flv_{time}.flv"),
	}
	w, err := NewFileWriter("live/test", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if w.Format() != "flv" {
		t.Errorf("Format = %q, want flv", w.Format())
	}
	w.Close()

	// fMP4
	cfg.Format = "fmp4"
	cfg.Path = filepath.Join(dir, "fmp4_{time}.mp4")
	w, err = NewFileWriter("live/test", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if w.Format() != "fmp4" {
		t.Errorf("Format = %q, want fmp4", w.Format())
	}
	w.Close()
}

func TestFileWriterExpandsConfiguredExtensionPlaceholder(t *testing.T) {
	tests := []struct {
		format string
		ext    string
	}{
		{format: "", ext: ".mp4"},
		{format: "flv", ext: ".flv"},
		{format: "mp4", ext: ".mp4"},
		{format: "fmp4", ext: ".mp4"},
		{format: "ts", ext: ".ts"},
		{format: "hls", ext: ".ts"},
	}
	for _, test := range tests {
		t.Run(test.format, func(t *testing.T) {
			writer, err := NewFileWriter("live/ext", config.RecordConfig{
				Format: test.format,
				Path:   filepath.Join(t.TempDir(), "{stream_key}.{ext}"),
			})
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Close()
			if got := writer.RecordingID(); !strings.HasSuffix(got, test.ext) || strings.Contains(got, "{ext}") {
				t.Fatalf("recording id = %q, want suffix %q", got, test.ext)
			}
		})
	}
}

func TestFileWriterNormalizesKnownPathExtensionToFormat(t *testing.T) {
	writer, err := NewFileWriter("live/mismatch", config.RecordConfig{
		Format: "fmp4",
		Path:   filepath.Join(t.TempDir(), "{stream_key}.flv"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if got := filepath.Ext(writer.RecordingID()); got != ".mp4" {
		t.Fatalf("recording extension = %q, want .mp4", got)
	}
}

func TestFileCompleteCallbackFailureLogsRedactedEndpoint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	callback, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	server.Close()
	callback.User = url.UserPassword("callback-user", "callback-password")
	callback.Path = "/callback-path-credential/signature-value"
	callback.RawQuery = "token=secret-query-value&signature=query-signature"

	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	writer, err := NewFileWriter("live/callback", config.RecordConfig{
		Format:         "flv",
		Path:           filepath.Join(t.TempDir(), "{stream_key}.flv"),
		OnFileComplete: config.FileCompleteConfig{URL: callback.String()},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe,
		0, 0, []byte{0x65, 0x01},
	)); err != nil {
		t.Fatal(err)
	}
	writer.Close()

	output := logs.String()
	if !strings.Contains(output, server.URL) {
		t.Fatalf("sanitized callback origin missing from log: %s", output)
	}
	for _, secret := range []string{"callback-user", "callback-password", "callback-path-credential", "signature-value", "secret-query-value", "query-signature", "token="} {
		if strings.Contains(output, secret) {
			t.Fatalf("callback log exposed %q: %s", secret, output)
		}
	}
}

func TestFMP4FileWriterCreatesFile(t *testing.T) {
	dir := t.TempDir()
	cfg := config.RecordConfig{
		Format: "fmp4",
		Path:   filepath.Join(dir, "{stream_key}", "{date}_{time}.mp4"),
	}

	w, err := NewFileWriter("live/test", cfg)
	if err != nil {
		t.Fatal(err)
	}

	// Write sequence header first (required for fMP4 init segment)
	seqHeader := avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader,
		0, 0, []byte{0x01, 0x64, 0x00, 0x28, 0xFF, 0xE1, 0x00, 0x04, 0x67, 0x64, 0x00, 0x28, 0x01, 0x00, 0x04, 0x68, 0xEE, 0x3C, 0x80},
	)
	if err := w.WriteFrame(seqHeader); err != nil {
		t.Fatalf("write seq header: %v", err)
	}

	// Write keyframe
	keyframe := avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe,
		0, 0, []byte{0x65, 0x88, 0x00, 0x01},
	)
	if err := w.WriteFrame(keyframe); err != nil {
		t.Fatalf("write keyframe: %v", err)
	}

	// Write interframes
	for i := 1; i <= 3; i++ {
		interframe := avframe.NewAVFrame(
			avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe,
			int64(i*33), int64(i*33), []byte{0x41, 0x9A, 0x00, 0x01},
		)
		if err := w.WriteFrame(interframe); err != nil {
			t.Fatalf("write interframe %d: %v", i, err)
		}
	}

	// Write another keyframe to trigger segment flush
	keyframe2 := avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe,
		132, 132, []byte{0x65, 0x88, 0x00, 0x02},
	)
	if err := w.WriteFrame(keyframe2); err != nil {
		t.Fatalf("write keyframe2: %v", err)
	}

	w.Close()

	// Verify file exists and has content (init segment + at least one media segment)
	info, err := os.Stat(w.FilePath())
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Size() == 0 {
		t.Error("expected non-empty fMP4 file")
	}
	t.Logf("fMP4 recorded %d bytes to %s", info.Size(), w.FilePath())
}

func TestFileWriterRejectsSequenceHeaderOnlyRecording(t *testing.T) {
	local, err := NewLocalStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	w, err := newFileWriterWithStorage("live/empty", config.RecordConfig{Format: "fmp4"}, local, "live/empty.mp4", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader,
		0, 0, []byte{0x01, 0x64, 0x00, 0x28},
	)); err != nil {
		t.Fatal(err)
	}
	if err := w.CloseWithError(nil); err == nil || !strings.Contains(err.Error(), "no media frames") {
		t.Fatalf("close error = %v, want no-media error", err)
	}
	items, err := local.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].State != RecordingFailed || items[0].Size != 0 {
		t.Fatalf("sequence-only recording = %+v, want one failed zero-byte artifact", items)
	}
}

func TestFileWriterDoesNotRotateOnSequenceHeader(t *testing.T) {
	local, err := NewLocalStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	w, err := newFileWriterWithStorage("live/header", config.RecordConfig{
		Format:  "ts",
		Segment: config.SegmentConfig{Duration: time.Millisecond},
	}, local, "live/header.ts", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.startTime = time.Now().Add(-time.Second)
	if err := w.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader,
		0, 0, []byte{0x01, 0x64, 0x00, 0x28},
	)); err != nil {
		t.Fatalf("sequence header should not rotate an empty segment: %v", err)
	}
	if w.segmentIndex != 0 {
		t.Fatalf("sequence header rotated segment: index=%d", w.segmentIndex)
	}
	if err := w.CloseWithError(ErrRecordingNoMedia); !errors.Is(err, ErrRecordingNoMedia) {
		t.Fatalf("close error = %v, want no-media error", err)
	}
}

func TestFileWriterAutomaticRotationStopAtThresholdDoesNotCreateEmptySuccessor(t *testing.T) {
	local, err := NewLocalStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()

	w, err := newFileWriterWithStorage("live/automatic-stop", config.RecordConfig{
		Format:  "flv",
		Segment: config.SegmentConfig{MaxSize: "1B"},
	}, local, "live/automatic-stop_{time}.flv", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.SetExpectedTracks(avframe.CodecH264, 0)
	if writeErr := w.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe,
		0, 0, []byte{0, 0, 0, 2, 0x65, 0x01},
	)); writeErr != nil {
		t.Fatal(writeErr)
	}
	if closeErr := w.CloseWithError(nil); closeErr != nil {
		t.Fatalf("close immediately after automatic rotation threshold: %v", closeErr)
	}

	items, err := local.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].State != RecordingCompleted {
		t.Fatalf("recordings = %+v, want one completed recording and no empty successor", items)
	}
}

func TestFileWriterAutomaticRotationStartsVideoSegmentsOnKeyframes(t *testing.T) {
	local, err := NewLocalStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()

	w, err := newFileWriterWithStorage("live/automatic-video", config.RecordConfig{
		Format:  "flv",
		Segment: config.SegmentConfig{MaxSize: "1B"},
	}, local, "live/automatic-video_{time}.flv", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.SetExpectedTracks(avframe.CodecH264, 0)
	frames := []*avframe.AVFrame{
		avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0,
			[]byte{0x01, 0x64, 0x00, 0x28, 0xff, 0xe1, 0x00, 0x04, 0x67, 0x64, 0x00, 0x28, 0x01, 0x00, 0x04, 0x68, 0xee, 0x3c, 0x80}),
		avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 0, 0,
			[]byte{0, 0, 0, 2, 0x65, 0x01}),
		avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe, 40, 40,
			[]byte{0, 0, 0, 2, 0x41, 0x02}),
		avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 80, 80,
			[]byte{0, 0, 0, 2, 0x65, 0x03}),
		avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe, 120, 120,
			[]byte{0, 0, 0, 2, 0x41, 0x04}),
	}
	for _, frame := range frames {
		if writeErr := w.WriteFrame(frame); writeErr != nil {
			t.Fatal(writeErr)
		}
	}
	closeErr := w.CloseWithError(nil)

	items, err := local.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	completed := 0
	for _, item := range items {
		if item.State != RecordingCompleted {
			continue
		}
		completed++
		data, err := os.ReadFile(filepath.Join(local.Root(), filepath.FromSlash(item.ID)))
		if err != nil {
			t.Fatal(err)
		}
		demuxer := flvmux.NewDemuxer(bytes.NewReader(data))
		for {
			frame, err := demuxer.ReadTag()
			if errors.Is(err, io.EOF) {
				t.Fatalf("recording %q contains no video media", item.ID)
			}
			if err != nil {
				t.Fatalf("parse recording %q: %v", item.ID, err)
			}
			if !frame.MediaType.IsVideo() || frame.FrameType == avframe.FrameTypeSequenceHeader {
				continue
			}
			if !frame.FrameType.IsKeyframe() {
				t.Fatalf("recording %q starts video with %v, want keyframe", item.ID, frame.FrameType)
			}
			break
		}
	}
	if completed != 2 {
		t.Fatalf("completed recordings = %d, want 2: %+v", completed, items)
	}
	if closeErr != nil {
		t.Fatalf("close automatic video rotation: %v", closeErr)
	}
}

func TestFileWriterAutomaticRotationPreservesAudioOnlySegments(t *testing.T) {
	local, err := NewLocalStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()

	w, err := newFileWriterWithStorage("live/automatic-audio", config.RecordConfig{
		Format:  "flv",
		Segment: config.SegmentConfig{MaxSize: "1B"},
	}, local, "live/automatic-audio_{time}.flv", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.SetExpectedTracks(0, avframe.CodecMP3)
	for index, payload := range [][]byte{
		{0xff, 0xfb, 0x11, 0x22, 0x33, 0x44},
		{0xff, 0xfb, 0xaa, 0xbb, 0xcc, 0xdd},
	} {
		if writeErr := w.WriteFrame(avframe.NewAVFrame(
			avframe.MediaTypeAudio, avframe.CodecMP3, avframe.FrameTypeInterframe,
			int64(index*26), int64(index*26), payload,
		)); writeErr != nil {
			t.Fatal(writeErr)
		}
	}
	if closeErr := w.CloseWithError(nil); closeErr != nil {
		t.Fatalf("close automatic audio-only rotation: %v", closeErr)
	}

	items, err := local.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("audio-only recordings = %+v, want two completed segments", items)
	}
	for _, item := range items {
		if item.State != RecordingCompleted {
			t.Fatalf("audio-only recording %q state = %s, want completed", item.ID, item.State)
		}
		data, err := os.ReadFile(filepath.Join(local.Root(), filepath.FromSlash(item.ID)))
		if err != nil {
			t.Fatal(err)
		}
		demuxer := flvmux.NewDemuxer(bytes.NewReader(data))
		audioFrames := 0
		for {
			frame, err := demuxer.ReadTag()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("parse audio-only recording %q: %v", item.ID, err)
			}
			if frame.MediaType.IsVideo() {
				t.Fatalf("audio-only recording %q contains video", item.ID)
			}
			if frame.MediaType.IsAudio() && frame.FrameType != avframe.FrameTypeSequenceHeader {
				audioFrames++
			}
		}
		if audioFrames != 1 {
			t.Fatalf("audio-only recording %q media frames = %d, want 1", item.ID, audioFrames)
		}
	}
}

func TestFileWriterAutomaticRotationUsesDistinctPathsWithoutTimePlaceholder(t *testing.T) {
	local, err := NewLocalStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()

	w, err := newFileWriterWithStorage("live/automatic-fixed", config.RecordConfig{
		Format:  "flv",
		Segment: config.SegmentConfig{MaxSize: "1B"},
	}, local, "live/automatic-fixed.flv", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.CloseWithError(errors.New("test cleanup")) }()
	w.SetExpectedTracks(0, avframe.CodecMP3)
	for index := 0; index < 3; index++ {
		payload := []byte{0xff, 0xfb, byte(index + 1), 0x22, 0x33, 0x44}
		if writeErr := w.WriteFrame(avframe.NewAVFrame(
			avframe.MediaTypeAudio, avframe.CodecMP3, avframe.FrameTypeInterframe,
			int64(index*26), int64(index*26), payload,
		)); writeErr != nil {
			t.Fatalf("write automatic segment %d: %v", index, writeErr)
		}
	}
	if closeErr := w.CloseWithError(nil); closeErr != nil {
		t.Fatalf("close fixed-path automatic rotation: %v", closeErr)
	}

	items, err := local.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ids := make(map[string]struct{}, len(items))
	for _, item := range items {
		if item.State != RecordingCompleted {
			t.Fatalf("fixed-path recording %q state = %s, want completed", item.ID, item.State)
		}
		ids[item.ID] = struct{}{}
	}
	if len(items) != 3 || len(ids) != 3 {
		t.Fatalf("fixed-path recordings = %+v, want three distinct completed IDs", items)
	}
}

func TestFMP4WriterWaitsForAllKnownSequenceHeaders(t *testing.T) {
	dir := t.TempDir()
	cfg := config.RecordConfig{
		Format: "fmp4",
		Path:   filepath.Join(dir, "{stream_key}", "{date}_{time}.mp4"),
	}
	w, err := NewFileWriter("live/av", cfg)
	if err != nil {
		t.Fatal(err)
	}

	videoSeq := avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader,
		0, 0, []byte{0x01, 0x64, 0x00, 0x28, 0xff, 0xe1, 0x00, 0x04, 0x67, 0x64, 0x00, 0x28, 0x01, 0x00, 0x04, 0x68, 0xee, 0x3c, 0x80},
	)
	audioSeq := avframe.NewAVFrame(
		avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeSequenceHeader,
		0, 0, []byte{0x12, 0x10},
	)
	if err := w.WriteFrame(videoSeq); err != nil {
		t.Fatal(err)
	}
	if writer, ok := w.format.(*fmp4FrameWriter); !ok || writer.initDone {
		t.Fatalf("fMP4 initialized before audio sequence header: %#v", w.format)
	}
	if err := w.WriteFrame(audioSeq); err != nil {
		t.Fatal(err)
	}
	if writer := w.format.(*fmp4FrameWriter); writer.initDone {
		t.Fatal("fMP4 initialized on sequence header; media must trigger init")
	}
	if err := w.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe,
		0, 0, []byte{0x65, 0x88, 0x00, 0x01},
	)); err != nil {
		t.Fatal(err)
	}
	if writer := w.format.(*fmp4FrameWriter); !writer.initDone {
		t.Fatal("fMP4 did not initialize when media arrived")
	}
	w.Close()
	data, err := os.ReadFile(w.FilePath())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte("mp4a")) {
		t.Fatal("fMP4 init segment does not contain the AAC track")
	}
}

func TestFMP4FileWriterRotationPreservesDeclaredTracks(t *testing.T) {
	local, err := NewLocalStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()

	w, err := newFileWriterWithStorage("live/rotation", config.RecordConfig{Format: "fmp4"}, local, "live/rotation_{time}.mp4", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.SetExpectedTracks(avframe.CodecH264, avframe.CodecAAC)
	frames := []*avframe.AVFrame{
		avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0,
			[]byte{0x01, 0x64, 0x00, 0x28, 0xff, 0xe1, 0x00, 0x04, 0x67, 0x64, 0x00, 0x28, 0x01, 0x00, 0x04, 0x68, 0xee, 0x3c, 0x80}),
		avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x12, 0x10}),
		avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 0, 0, []byte{0, 0, 0, 2, 0x65, 0x01}),
		avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeInterframe, 0, 0, []byte{0xde, 0xad}),
		avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe, 40, 40, []byte{0, 0, 0, 2, 0x41, 0x02}),
	}
	for _, frame := range frames {
		if writeErr := w.WriteFrame(frame); writeErr != nil {
			t.Fatal(writeErr)
		}
	}
	if rotateErr := w.rotate(); rotateErr != nil {
		t.Fatal(rotateErr)
	}

	for _, frame := range []*avframe.AVFrame{
		avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeInterframe, 1000, 1000, []byte{0xbe, 0xef}),
		avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 1000, 1000, []byte{0, 0, 0, 2, 0x65, 0x03}),
		avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe, 1040, 1040, []byte{0, 0, 0, 2, 0x41, 0x04}),
		avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeInterframe, 1023, 1023, []byte{0xca, 0xfe}),
	} {
		if writeErr := w.WriteFrame(frame); writeErr != nil {
			t.Fatal(writeErr)
		}
	}
	if closeErr := w.CloseWithError(nil); closeErr != nil {
		t.Fatal(closeErr)
	}

	items, err := local.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("completed recordings = %d, want 2: %+v", len(items), items)
	}
	for _, item := range items {
		data, err := os.ReadFile(filepath.Join(local.Root(), filepath.FromSlash(item.ID)))
		if err != nil {
			t.Fatal(err)
		}
		demuxer, err := fmp4.NewDemuxer(data)
		if err != nil {
			t.Fatalf("parse init segment %q: %v", item.ID, err)
		}
		parsed, err := demuxer.Parse(data)
		if err != nil {
			t.Fatalf("parse media segment %q: %v", item.ID, err)
		}
		var hasVideo, hasAudio bool
		var firstVideoDTS, firstAudioDTS int64
		for _, frame := range parsed {
			if frame.MediaType.IsVideo() && !hasVideo {
				firstVideoDTS = frame.DTS
				hasVideo = true
			}
			if frame.MediaType.IsAudio() && !hasAudio {
				firstAudioDTS = frame.DTS
				hasAudio = true
			}
		}
		if !hasVideo || !hasAudio {
			t.Fatalf("recording %q tracks: video=%v audio=%v, want both", item.ID, hasVideo, hasAudio)
		}
		if firstVideoDTS != 0 || firstAudioDTS != 0 {
			t.Fatalf("recording %q first DTS: video=%d audio=%d, want both rebased to zero", item.ID, firstVideoDTS, firstAudioDTS)
		}
	}
}

func TestFileWriterRotationPreservesContainerInitialization(t *testing.T) {
	for _, format := range []string{"flv", "mp4", "ts"} {
		t.Run(format, func(t *testing.T) {
			segments := writeRotatedAVRecording(t, format)
			if len(segments) != 2 {
				t.Fatalf("completed recordings = %d, want 2", len(segments))
			}
			for index, data := range segments {
				switch format {
				case "flv":
					assertFLVInitialization(t, index, data)
				case "mp4":
					if !bytes.Contains(data, []byte("avc1")) || !bytes.Contains(data, []byte("mp4a")) {
						t.Fatalf("segment %d MP4 sample entries missing: avc1=%v mp4a=%v", index,
							bytes.Contains(data, []byte("avc1")), bytes.Contains(data, []byte("mp4a")))
					}
				case "ts":
					assertTSInitialization(t, index, data)
				}
			}
		})
	}
}

func writeRotatedAVRecording(t *testing.T, format string) [][]byte {
	t.Helper()
	local, err := NewLocalStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = local.Close() })
	w, err := newFileWriterWithStorage("live/rotation", config.RecordConfig{Format: format}, local,
		"live/rotation_{time}.{ext}", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.SetExpectedTracks(avframe.CodecH264, avframe.CodecAAC)
	for _, frame := range append(rotationSequenceHeaders(), rotationMediaFrames(0)...) {
		if writeErr := w.WriteFrame(frame); writeErr != nil {
			t.Fatal(writeErr)
		}
	}
	if rotateErr := w.rotate(); rotateErr != nil {
		t.Fatal(rotateErr)
	}
	for _, frame := range rotationMediaFrames(1000) {
		if writeErr := w.WriteFrame(frame); writeErr != nil {
			t.Fatal(writeErr)
		}
	}
	if closeErr := w.CloseWithError(nil); closeErr != nil {
		t.Fatal(closeErr)
	}
	items, err := local.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	segments := make([][]byte, 0, len(items))
	for i := len(items) - 1; i >= 0; i-- {
		data, err := os.ReadFile(filepath.Join(local.Root(), filepath.FromSlash(items[i].ID)))
		if err != nil {
			t.Fatal(err)
		}
		segments = append(segments, data)
	}
	return segments
}

func rotationSequenceHeaders() []*avframe.AVFrame {
	return []*avframe.AVFrame{
		avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0,
			[]byte{0x01, 0x64, 0x00, 0x28, 0xff, 0xe1, 0x00, 0x04, 0x67, 0x64, 0x00, 0x28, 0x01, 0x00, 0x04, 0x68, 0xee, 0x3c, 0x80}),
		avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x12, 0x10}),
	}
}

func rotationMediaFrames(base int64) []*avframe.AVFrame {
	return []*avframe.AVFrame{
		avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeInterframe, base, base, []byte{0xde, 0xad, 0xbe, 0xef}),
		avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, base, base, []byte{0, 0, 0, 2, 0x65, 0x01}),
		avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeInterframe, base+23, base+23, []byte{0xca, 0xfe, 0xba, 0xbe}),
		avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe, base+40, base+40, []byte{0, 0, 0, 2, 0x41, 0x02}),
		avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeInterframe, base+46, base+46, []byte{0xfa, 0xce, 0xb0, 0x0c}),
		avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe, base+80, base+80, []byte{0, 0, 0, 2, 0x41, 0x03}),
	}
}

func assertFLVInitialization(t *testing.T, index int, data []byte) {
	t.Helper()
	if len(data) < 5 {
		t.Fatalf("segment %d FLV header too short: %d bytes", index, len(data))
	}
	if data[4]&0x05 != 0x05 {
		t.Fatalf("segment %d FLV track flags = %#x, want audio+video", index, data[4])
	}
	demuxer := flvmux.NewDemuxer(bytes.NewReader(data))
	var videoSeq, audioSeq bool
	var videoMedia, audioMedia bool
	var firstVideoDTS, firstAudioDTS int64
	for {
		frame, err := demuxer.ReadTag()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("segment %d FLV parse: %v", index, err)
		}
		if frame.FrameType != avframe.FrameTypeSequenceHeader {
			if frame.MediaType.IsVideo() && !videoMedia {
				firstVideoDTS = frame.DTS
				videoMedia = true
			}
			if frame.MediaType.IsAudio() && !audioMedia {
				firstAudioDTS = frame.DTS
				audioMedia = true
			}
			continue
		}
		videoSeq = videoSeq || frame.MediaType.IsVideo()
		audioSeq = audioSeq || frame.MediaType.IsAudio()
	}
	if !videoSeq || !audioSeq {
		t.Fatalf("segment %d FLV sequence headers: video=%v audio=%v, want both", index, videoSeq, audioSeq)
	}
	if !videoMedia || !audioMedia || firstVideoDTS != 0 || firstAudioDTS != 0 {
		t.Fatalf("segment %d FLV first DTS: video=%d (found=%v) audio=%d (found=%v), want both zero",
			index, firstVideoDTS, videoMedia, firstAudioDTS, audioMedia)
	}
}

func assertTSInitialization(t *testing.T, index int, data []byte) {
	t.Helper()
	var videoSeq, videoMedia, audioMedia bool
	var firstVideoDTS, firstAudioDTS int64
	demuxer := tsmux.NewDemuxer(func(frame *avframe.AVFrame) {
		if frame.MediaType.IsVideo() {
			videoSeq = videoSeq || frame.FrameType == avframe.FrameTypeSequenceHeader
			if frame.FrameType != avframe.FrameTypeSequenceHeader && !videoMedia {
				firstVideoDTS = frame.DTS
				videoMedia = true
			}
		}
		if frame.MediaType.IsAudio() && frame.FrameType != avframe.FrameTypeSequenceHeader && !audioMedia {
			firstAudioDTS = frame.DTS
			audioMedia = true
		}
	})
	demuxer.Feed(data)
	if !videoSeq || !videoMedia || !audioMedia {
		t.Fatalf("segment %d TS frames: video_seq=%v video=%v audio=%v, want all", index, videoSeq, videoMedia, audioMedia)
	}
	if firstVideoDTS != 0 || firstAudioDTS != 0 {
		t.Fatalf("segment %d TS first DTS: video=%d audio=%d, want both zero", index, firstVideoDTS, firstAudioDTS)
	}
}

func TestFMP4RecordSessionEndToEnd(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{
		Record: config.RecordConfig{
			Enabled:       true,
			StreamPattern: "*",
			Format:        "fmp4",
			Path:          filepath.Join(dir, "{stream_key}", "{date}_{time}.mp4"),
		},
		Stream: config.StreamConfig{
			GOPCache:           true,
			GOPCacheNum:        1,
			RingBufferSize:     256,
			IdleTimeout:        5 * time.Second,
			NoPublisherTimeout: 3 * time.Second,
		},
	}

	s := core.NewServer(cfg)
	hub := s.StreamHub()
	stream, err := hub.GetOrCreate("live/fmp4rec")
	if err != nil {
		t.Fatal(err)
	}
	pub := &testPublisher{
		id:   "pub-fmp4",
		info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264},
	}
	if err := stream.SetPublisher(pub); err != nil {
		t.Fatal(err)
	}

	session, err := NewRecordSession("live/fmp4rec", stream, cfg.Record)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		session.Run()
		close(done)
	}()

	// Write sequence header + keyframes + interframes
	stream.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader,
		0, 0, []byte{0x01, 0x64, 0x00, 0x28, 0xFF, 0xE1, 0x00, 0x04, 0x67, 0x64, 0x00, 0x28, 0x01, 0x00, 0x04, 0x68, 0xEE, 0x3C, 0x80},
	))
	stream.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe,
		0, 0, []byte{0x65, 0x88, 0x00, 0x01},
	))
	stream.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe,
		33, 33, []byte{0x41, 0x9A, 0x00, 0x01},
	))
	stream.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe,
		66, 66, []byte{0x65, 0x88, 0x00, 0x02},
	))

	time.Sleep(100 * time.Millisecond)
	session.Stop()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("session did not stop in time")
	}

	filePath := session.writer.FilePath()
	info, err := os.Stat(filePath)
	if err != nil {
		t.Fatalf("file not created: %v", err)
	}
	if info.Size() == 0 {
		t.Error("expected non-empty fMP4 recording file")
	}
	t.Logf("fMP4 recorded %d bytes to %s", info.Size(), filePath)
}

func TestFMP4RecordSessionIncludesLateAudioTrack(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{
		Record: config.RecordConfig{
			Enabled:       true,
			StreamPattern: "*",
			Format:        "fmp4",
			Path:          filepath.Join(dir, "{stream_key}", "{date}_{time}.mp4"),
		},
		Stream: config.StreamConfig{GOPCache: true, GOPCacheNum: 1, RingBufferSize: 256},
	}
	server := core.NewServer(cfg)
	stream, err := server.StreamHub().GetOrCreate("live/late-audio")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.SetPublisher(&testPublisher{
		id:   "pub-late-audio",
		info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264, AudioCodec: avframe.CodecAAC},
	}); err != nil {
		t.Fatal(err)
	}
	session, err := NewRecordSession("live/late-audio", stream, cfg.Record)
	if err != nil {
		t.Fatal(err)
	}
	videoSeq := avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader,
		0, 0, []byte{0x01, 0x64, 0x00, 0x28, 0xff, 0xe1, 0x00, 0x04, 0x67, 0x64, 0x00, 0x28, 0x01, 0x00, 0x04, 0x68, 0xee, 0x3c, 0x80},
	)
	stream.WriteFrame(videoSeq)
	done := make(chan struct{})
	go func() {
		session.Run()
		close(done)
	}()

	stream.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe,
		0, 0, []byte{0x65, 0x88, 0x00, 0x01},
	))
	stream.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe,
		33, 33, []byte{0x41, 0x9a, 0x00, 0x01},
	))
	deadline := time.Now().Add(2 * time.Second)
	for session.writer.BytesWritten() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if session.writer.BytesWritten() == 0 {
		t.Fatal("video-only fMP4 init segment was not written")
	}
	stream.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeSequenceHeader,
		0, 0, []byte{0x12, 0x10},
	))
	stream.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeInterframe,
		0, 0, []byte{0xff, 0xf1, 0x50, 0x80},
	))
	session.Stop()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("late-audio recording session did not stop")
	}

	data, err := os.ReadFile(session.writer.FilePath())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte("mp4a")) {
		t.Fatal("fMP4 recording omitted the late AAC track")
	}
}

func TestModuleName(t *testing.T) {
	m := NewModule()
	if m.Name() != "record" {
		t.Errorf("expected name 'record', got %q", m.Name())
	}
}

func TestModuleOnPublishAndStop(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{
		Record: config.RecordConfig{
			Enabled:       true,
			StreamPattern: "live/*",
			Format:        "flv",
			Path:          filepath.Join(dir, "{stream_key}", "{date}_{time}.flv"),
		},
		Stream: config.StreamConfig{
			GOPCache:       true,
			GOPCacheNum:    1,
			RingBufferSize: 256,
		},
	}
	s := core.NewServer(cfg)

	// Create a stream and set publisher
	stream, _ := s.StreamHub().GetOrCreate("live/rec-hook")
	pub := &testPublisher{id: "pub-hook", info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264}}
	_ = stream.SetPublisher(pub)

	// Write a frame so the recorder has data to read
	stream.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe,
		0, 0, []byte{0x65, 0x01},
	))

	m := NewModule()
	if err := m.Init(s); err != nil {
		t.Fatal(err)
	}

	// Trigger onPublish
	ctx := &core.EventContext{StreamKey: "live/rec-hook"}
	hooks := m.Hooks()
	// First hook is EventPublish
	if err := hooks[0].Handler(ctx); err != nil {
		t.Fatalf("onPublish: %v", err)
	}

	// Verify session exists
	m.mu.Lock()
	_, exists := m.sessions["live/rec-hook"]
	m.mu.Unlock()
	if !exists {
		t.Error("expected recording session to be created")
	}

	// Duplicate publish should be no-op
	if err := hooks[0].Handler(ctx); err != nil {
		t.Fatalf("duplicate onPublish: %v", err)
	}

	// Non-matching stream should be skipped
	ctx2 := &core.EventContext{StreamKey: "other/stream"}
	if err := hooks[0].Handler(ctx2); err != nil {
		t.Fatalf("non-matching onPublish: %v", err)
	}

	time.Sleep(50 * time.Millisecond)

	// Trigger onPublishStop
	if err := hooks[1].Handler(ctx); err != nil {
		t.Fatalf("onPublishStop: %v", err)
	}

	m.mu.Lock()
	_, exists = m.sessions["live/rec-hook"]
	m.mu.Unlock()
	if exists {
		t.Error("expected recording session to be removed after stop")
	}

	// Stop for non-existent session should be no-op
	if err := hooks[1].Handler(ctx); err != nil {
		t.Fatalf("second onPublishStop: %v", err)
	}

	m.Close()
}

func TestModuleRecordsGB28181PrefixedPublisher(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{
		Record: config.RecordConfig{
			Enabled:       true,
			StreamPattern: "gb28181/*",
			Format:        "flv",
			Path:          filepath.Join(dir, "{stream_key}", "{date}_{time}.flv"),
		},
		Stream: config.StreamConfig{GOPCache: true, GOPCacheNum: 1, RingBufferSize: 64},
	}
	s := core.NewServer(cfg)
	stream, err := s.StreamHub().GetOrCreate("gb28181/34020000001320000001")
	if err != nil {
		t.Fatal(err)
	}
	pub := gb28181.NewPublisher("gb28181-test-publisher", nil)
	if setErr := stream.SetPublisher(pub); setErr != nil {
		t.Fatal(setErr)
	}
	m := NewModule()
	if initErr := m.Init(s); initErr != nil {
		t.Fatal(initErr)
	}
	ctx := &core.EventContext{StreamKey: "gb28181/34020000001320000001", PublisherID: pub.ID()}
	if publishErr := m.onPublish(ctx); publishErr != nil {
		t.Fatalf("onPublish: %v", publishErr)
	}
	m.mu.Lock()
	_, exists := m.sessions[ctx.StreamKey]
	m.mu.Unlock()
	if !exists {
		t.Fatal("GB28181-prefixed stream did not create a recording session")
	}
	time.Sleep(50 * time.Millisecond)
	if !stream.WriteFrameForPublisher(pub, avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader,
		0, 0, []byte{0x01, 0x64, 0x00, 0x1f},
	)) {
		t.Fatal("failed to write GB28181 sequence header")
	}
	if !stream.WriteFrameForPublisher(pub, avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe,
		0, 0, []byte{0x65, 0x01},
	)) {
		t.Fatal("failed to write GB28181 publisher frame")
	}
	if stopErr := m.onPublishStop(ctx); stopErr != nil {
		t.Fatalf("onPublishStop: %v", stopErr)
	}
	items, err := m.ListRecordings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].State != RecordingCompleted {
		t.Fatalf("GB28181 recording list = %+v", items)
	}
	_ = m.Close()
}

func TestFileWriterDurationSegmentation(t *testing.T) {
	dir := t.TempDir()
	cfg := config.RecordConfig{
		Path: filepath.Join(dir, "{stream_key}", "{date}_{time}.flv"),
		Segment: config.SegmentConfig{
			Duration: 50 * time.Millisecond, // very short for testing
		},
	}

	w, err := NewFileWriter("live/seg", cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	firstFile := w.FilePath()

	// Write a frame
	frame := avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 0, 0, []byte{0x65, 0x01})
	if err := w.WriteFrame(frame); err != nil {
		t.Fatalf("write first video keyframe: %v", err)
	}

	// Wait for duration to exceed
	time.Sleep(60 * time.Millisecond)

	// The first boundary after expiry starts the successor.
	frame2 := avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 33, 33, []byte{0x65, 0x02})
	if err := w.WriteFrame(frame2); err != nil {
		t.Fatalf("write first post-expiry video keyframe: %v", err)
	}

	if w.FilePath() == firstFile {
		t.Error("expected duration rotation before the first post-expiry video keyframe")
	}
}

func TestFileWriterAutomaticRotationDurationUsesFirstPostExpiryAudioFrame(t *testing.T) {
	dir := t.TempDir()
	w, err := NewFileWriter("live/audio-duration", config.RecordConfig{
		Format: "flv",
		Path:   filepath.Join(dir, "{stream_key}", "{date}_{time}.flv"),
		Segment: config.SegmentConfig{
			Duration: 50 * time.Millisecond,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	w.SetExpectedTracks(0, avframe.CodecMP3)

	firstFile := w.FilePath()
	if err := w.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeAudio, avframe.CodecMP3, avframe.FrameTypeInterframe,
		0, 0, []byte{0xff, 0xfb, 0x11, 0x22, 0x33, 0x44},
	)); err != nil {
		t.Fatalf("write first audio frame: %v", err)
	}
	time.Sleep(60 * time.Millisecond)
	if err := w.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeAudio, avframe.CodecMP3, avframe.FrameTypeInterframe,
		26, 26, []byte{0xff, 0xfb, 0xaa, 0xbb, 0xcc, 0xdd},
	)); err != nil {
		t.Fatalf("write first post-expiry audio frame: %v", err)
	}

	if w.FilePath() == firstFile {
		t.Error("expected duration rotation before the first post-expiry audio frame")
	}
}

func TestFileWriterDefaultPath(t *testing.T) {
	// Test expandPath with empty Path (uses default)
	cfg := config.RecordConfig{
		Path:   "",
		Format: "flv",
	}
	w := &FileWriter{
		cfg:       cfg,
		streamKey: "live/test",
		format:    newFrameWriter("flv"),
	}
	p := w.expandPath()
	if p == "" {
		t.Error("expandPath should produce non-empty path even with empty config")
	}
}

func TestFileWriterDefaultPathFMP4(t *testing.T) {
	cfg := config.RecordConfig{
		Path:   "",
		Format: "fmp4",
	}
	w := &FileWriter{
		cfg:       cfg,
		streamKey: "live/test",
		format:    newFrameWriter("fmp4"),
	}
	p := w.expandPath()
	if p == "" {
		t.Error("expandPath should produce non-empty path")
	}
}

func TestNotifyFileComplete(t *testing.T) {
	// Test with empty URL (should be no-op)
	w := &FileWriter{
		cfg:       config.RecordConfig{},
		streamKey: "live/test",
		filePath:  "/tmp/test.flv",
		format:    newFrameWriter("flv"),
	}
	// Should not panic
	w.notifyFileComplete()
}

func TestNewFrameWriterTS(t *testing.T) {
	w := newFrameWriter("ts")
	if _, ok := w.(*tsFrameWriter); !ok {
		t.Errorf("expected tsFrameWriter, got %T", w)
	}
	w = newFrameWriter("hls")
	if _, ok := w.(*tsFrameWriter); !ok {
		t.Errorf("hls should map to tsFrameWriter, got %T", w)
	}
}

func TestLocalStorageListOmitsTSPlaylistArtifacts(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "live", "ts")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"record.ts":                  []byte("primary"),
		"record.ts.segment_00000.ts": []byte("segment"),
		"record.ts.m3u8":             []byte("#EXTM3U"),
		"legacy-owner.ts":            []byte("primary"),
		"segment_00000.ts":           []byte("legacy segment"),
		"index.m3u8":                 []byte("#EXTM3U"),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	storage, err := NewLocalStorage(root)
	if err != nil {
		t.Fatal(err)
	}
	items, err := storage.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("playlist artifacts leaked into recording list: %+v", items)
	}
	ids := map[string]bool{items[0].ID: true, items[1].ID: true}
	if !ids["live/ts/record.ts"] || !ids["live/ts/legacy-owner.ts"] {
		t.Fatalf("recording list = %+v, want only primary TS files", items)
	}
}

func TestTSRecordingCreatesSegmentsAndPlaylist(t *testing.T) {
	dir := t.TempDir()
	cfg := config.RecordConfig{
		Format: "ts",
		Path:   filepath.Join(dir, "{stream_key}", "{date}_{time}.ts"),
		Segment: config.SegmentConfig{
			Duration: 100 * time.Millisecond,
		},
	}

	w, err := NewFileWriter("live/tstest", cfg)
	if err != nil {
		t.Fatal(err)
	}

	// Write H.264 sequence header
	seqHeader := avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader,
		0, 0, []byte{0x01, 0x64, 0x00, 0x28, 0xFF, 0xE1, 0x00, 0x04, 0x67, 0x64, 0x00, 0x28, 0x01, 0x00, 0x04, 0x68, 0xEE, 0x3C, 0x80},
	)
	if err := w.WriteFrame(seqHeader); err != nil {
		t.Fatalf("write seq header: %v", err)
	}

	// Write first GOP: keyframe + interframes
	keyframe1 := avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe,
		0, 0, []byte{0x00, 0x00, 0x00, 0x02, 0x65, 0x88},
	)
	if err := w.WriteFrame(keyframe1); err != nil {
		t.Fatalf("write keyframe1: %v", err)
	}

	for i := 1; i <= 5; i++ {
		inter := avframe.NewAVFrame(
			avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe,
			int64(i*33), int64(i*33), []byte{0x00, 0x00, 0x00, 0x02, 0x41, 0x9A},
		)
		if err := w.WriteFrame(inter); err != nil {
			t.Fatalf("write interframe %d: %v", i, err)
		}
	}

	// Write second GOP to trigger segment split
	keyframe2 := avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe,
		200, 200, []byte{0x00, 0x00, 0x00, 0x02, 0x65, 0x89},
	)
	if err := w.WriteFrame(keyframe2); err != nil {
		t.Fatalf("write keyframe2: %v", err)
	}

	for i := 1; i <= 3; i++ {
		inter := avframe.NewAVFrame(
			avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe,
			int64(200+i*33), int64(200+i*33), []byte{0x00, 0x00, 0x00, 0x02, 0x41, 0x9B},
		)
		if err := w.WriteFrame(inter); err != nil {
			t.Fatalf("write interframe2 %d: %v", i, err)
		}
	}

	w.Close()
	mainInfo, err := os.Stat(w.FilePath())
	if err != nil {
		t.Fatalf("stat primary TS recording: %v", err)
	}
	if mainInfo.Size() == 0 {
		t.Fatal("primary TS recording is a zero-byte placeholder")
	}

	// Verify: the TS writer should have created segment files and a playlist
	parentDir := filepath.Dir(w.FilePath())
	entries, err := os.ReadDir(parentDir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}

	var tsFiles, m3u8Files []string
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".ts" {
			tsFiles = append(tsFiles, e.Name())
		}
		if filepath.Ext(e.Name()) == ".m3u8" {
			m3u8Files = append(m3u8Files, e.Name())
		}
	}

	if len(tsFiles) == 0 {
		t.Error("expected at least one .ts segment file")
	}
	if len(m3u8Files) == 0 {
		t.Error("expected index.m3u8 playlist file")
	}

	// Read playlist and verify VOD markers
	if len(m3u8Files) > 0 {
		playlist, err := os.ReadFile(filepath.Join(parentDir, m3u8Files[0]))
		if err != nil {
			t.Fatalf("read playlist: %v", err)
		}
		content := string(playlist)
		if !strings.Contains(content, "#EXTM3U") {
			t.Error("playlist missing #EXTM3U header")
		}
		if !strings.Contains(content, "#EXT-X-PLAYLIST-TYPE:VOD") {
			t.Error("playlist missing VOD type")
		}
		if !strings.Contains(content, "#EXT-X-ENDLIST") {
			t.Error("playlist missing #EXT-X-ENDLIST")
		}
		t.Logf("TS segments: %v, playlist:\n%s", tsFiles, content)
	}
}

func TestTSRecordingsInSharedDirectoryUseOwnedSidecarsAndDeleteIndependently(t *testing.T) {
	root := t.TempDir()
	recordings := []struct {
		id      string
		payload byte
	}{
		{id: "first.ts", payload: 0x88},
		{id: "second.ts", payload: 0x89},
	}

	for _, recording := range recordings {
		cfg := config.RecordConfig{
			Format: "ts",
			Path:   filepath.Join(root, recording.id),
		}
		writer, err := NewFileWriter("live/shared", cfg)
		if err != nil {
			t.Fatalf("create %s writer: %v", recording.id, err)
		}
		sequenceHeader := avframe.NewAVFrame(
			avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader,
			0, 0, []byte{0x01, 0x64, 0x00, 0x28, 0xFF, 0xE1, 0x00, 0x04, 0x67, 0x64, 0x00, 0x28, 0x01, 0x00, 0x04, 0x68, 0xEE, 0x3C, 0x80},
		)
		keyframe := avframe.NewAVFrame(
			avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe,
			0, 0, []byte{0x00, 0x00, 0x00, 0x02, 0x65, recording.payload},
		)
		if err := writer.WriteFrame(sequenceHeader); err != nil {
			t.Fatalf("write %s sequence header: %v", recording.id, err)
		}
		if err := writer.WriteFrame(keyframe); err != nil {
			t.Fatalf("write %s keyframe: %v", recording.id, err)
		}
		if err := writer.CloseWithError(nil); err != nil {
			t.Fatalf("close %s writer: %v", recording.id, err)
		}
	}

	for _, recording := range recordings {
		segmentName := recording.id + ".segment_00000.ts"
		playlistName := recording.id + ".m3u8"
		for _, name := range []string{recording.id, recording.id + metadataSuffix, segmentName, playlistName} {
			if info, err := os.Stat(filepath.Join(root, name)); err != nil || !info.Mode().IsRegular() {
				t.Fatalf("generated artifact %q info=%v err=%v", name, info, err)
			}
		}
		playlist, err := os.ReadFile(filepath.Join(root, playlistName))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(playlist), segmentName) {
			t.Fatalf("playlist %q does not own segment %q:\n%s", playlistName, segmentName, playlist)
		}
	}
	for _, legacyName := range []string{"segment_00000.ts", "index.m3u8"} {
		if _, err := os.Lstat(filepath.Join(root, legacyName)); !os.IsNotExist(err) {
			t.Fatalf("new TS recordings created shared legacy artifact %q: %v", legacyName, err)
		}
	}

	storage, err := NewLocalStorage(root)
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	if err := storage.Delete(context.Background(), recordings[0].id); err != nil {
		t.Fatalf("delete generated recording %q: %v", recordings[0].id, err)
	}
	for _, suffix := range []string{"", metadataSuffix, ".segment_00000.ts", ".m3u8"} {
		if _, err := os.Lstat(filepath.Join(root, recordings[0].id+suffix)); !os.IsNotExist(err) {
			t.Errorf("deleted recording artifact %q remains: %v", recordings[0].id+suffix, err)
		}
		if info, err := os.Stat(filepath.Join(root, recordings[1].id+suffix)); err != nil || !info.Mode().IsRegular() {
			t.Errorf("other recording artifact %q info=%v err=%v", recordings[1].id+suffix, info, err)
		}
	}
}

func TestTSRecordingSidecarsStayInPinnedDirectoryAfterPathReplacement(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	cfg := config.RecordConfig{
		Format: "ts",
		Path:   filepath.Join(root, "{stream_key}", "record.ts"),
	}
	w, err := NewFileWriter("live/camera", cfg)
	if err != nil {
		t.Fatal(err)
	}

	originalDir := filepath.Join(root, "live", "camera")
	pinnedDir := filepath.Join(root, "live", "camera-pinned")
	if err := os.Rename(originalDir, pinnedDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, originalDir); err != nil {
		t.Fatal(err)
	}

	sequenceHeader := avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader,
		0, 0, []byte{0x01, 0x64, 0x00, 0x28, 0xFF, 0xE1, 0x00, 0x04, 0x67, 0x64, 0x00, 0x28, 0x01, 0x00, 0x04, 0x68, 0xEE, 0x3C, 0x80},
	)
	keyframe := avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe,
		0, 0, []byte{0x00, 0x00, 0x00, 0x02, 0x65, 0x88},
	)
	if err := w.WriteFrame(sequenceHeader); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteFrame(keyframe); err != nil {
		t.Fatal(err)
	}
	if err := w.CloseWithError(nil); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"record.ts.segment_00000.ts", "record.ts.m3u8"} {
		if _, err := os.Stat(filepath.Join(pinnedDir, name)); err != nil {
			t.Fatalf("pinned TS sidecar %q unavailable: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(outside, name)); !os.IsNotExist(err) {
			t.Fatalf("TS sidecar %q escaped through replacement symlink: %v", name, err)
		}
	}
}

func TestFileWriterFormatTS(t *testing.T) {
	dir := t.TempDir()
	cfg := config.RecordConfig{
		Format: "ts",
		Path:   filepath.Join(dir, "{stream_key}", "{date}_{time}.ts"),
	}
	w, err := NewFileWriter("live/test", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if w.Format() != "ts" {
		t.Errorf("Format = %q, want ts", w.Format())
	}
	w.Close()
}

func TestModuleHooks(t *testing.T) {
	dir := t.TempDir()
	cfg := newTestConfig(dir)
	s := core.NewServer(cfg)

	m := NewModule()
	if err := m.Init(s); err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	hooks := m.Hooks()
	if len(hooks) != 2 {
		t.Fatalf("expected 2 hooks, got %d", len(hooks))
	}
	for _, h := range hooks {
		if h.Mode != core.HookAsync {
			t.Errorf("expected async hook, got %v", h.Mode)
		}
		if h.Priority != 50 {
			t.Errorf("expected priority 50, got %d", h.Priority)
		}
	}
}

func TestRecordSessionStoresAIGCMetadata(t *testing.T) {
	dir := t.TempDir()
	cfg := newTestConfig(dir)
	s := core.NewServer(cfg)
	stream, err := s.StreamHub().GetOrCreate("live/rec-aigc")
	if err != nil {
		t.Fatal(err)
	}
	if err = stream.SetPublisher(&testPublisher{
		id:   "pub-rec-aigc",
		info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264},
	}); err != nil {
		t.Fatal(err)
	}
	stream.SetAIGC(&core.AIGCMetadata{Label: "AI generated", Generator: "test-model", Provider: "liveforge"}, core.AIGCDeclaredByAPI, 0)

	session, err := NewRecordSession("live/rec-aigc", stream, cfg.Record)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		session.Run()
		close(done)
	}()
	stream.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe,
		0, 0, []byte{0x00, 0x01, 0x02, 0x03},
	))
	time.Sleep(100 * time.Millisecond)
	session.Stop()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("session did not stop in time")
	}

	raw, err := os.ReadFile(session.writer.FilePath() + metadataSuffix)
	if err != nil {
		t.Fatalf("read recording metadata: %v", err)
	}
	var info RecordingInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		t.Fatalf("decode recording metadata: %v", err)
	}
	if info.AIGC == nil || info.AIGC.Declared == nil || info.AIGC.Declared.Label != "AI generated" {
		t.Fatalf("recording metadata aigc = %+v, want declared label", info.AIGC)
	}
}

func TestRecordSessionExportsGB45438Metadata(t *testing.T) {
	dir := t.TempDir()
	cfg := newTestConfig(dir)
	s := core.NewServer(cfg)
	stream, err := s.StreamHub().GetOrCreate("live/rec-aigc-gb")
	if err != nil {
		t.Fatal(err)
	}
	if err = stream.SetPublisher(&testPublisher{
		id:   "pub-rec-aigc-gb",
		info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264},
	}); err != nil {
		t.Fatal(err)
	}
	stream.SetAIGCWithFormat(&core.AIGCMetadata{
		Label:      "AI generated",
		Template:   "eu-ai-act-art50",
		Disclosure: "This content has been artificially generated or manipulated.",
		GB45438: core.AIGCGB45438Override{
			ContentProducer:   "Acme Studio",
			ProduceID:         "p-9",
			ContentPropagator: "Acme Live",
			PropagateID:       "live-7",
		},
	}, core.AIGCDeclaredByAPI, 0, core.AIGCFormatGB45438)

	session, err := NewRecordSession("live/rec-aigc-gb", stream, cfg.Record)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		session.Run()
		close(done)
	}()
	stream.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe,
		0, 0, []byte{0x00, 0x01, 0x02, 0x03},
	))
	time.Sleep(100 * time.Millisecond)
	session.Stop()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("session did not stop in time")
	}

	raw, err := os.ReadFile(session.writer.FilePath() + metadataSuffix)
	if err != nil {
		t.Fatalf("read recording metadata: %v", err)
	}
	var info RecordingInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		t.Fatalf("decode recording metadata: %v", err)
	}
	want := core.AIGCGB45438Document{AIGC: core.AIGCGB45438Metadata{
		Label:             "AI generated",
		ContentProducer:   "Acme Studio",
		ProduceID:         "p-9",
		ContentPropagator: "Acme Live",
		PropagateID:       "live-7",
	}}
	if info.GB45438 == nil || *info.GB45438 != want {
		t.Fatalf("recording metadata GB45438 = %+v, want %+v", info.GB45438, want)
	}
	if info.AIGC == nil || info.AIGC.Format != core.AIGCFormatGB45438 {
		t.Fatalf("recording metadata aigc = %+v", info.AIGC)
	}

	var sidecar map[string]json.RawMessage
	if err := json.Unmarshal(raw, &sidecar); err != nil {
		t.Fatalf("decode sidecar: %v", err)
	}
	if string(sidecar["aigc"]) == "" || string(sidecar["AIGC"]) == "" {
		t.Fatalf("sidecar missing aigc/AIGC: %s", raw)
	}
	var gb map[string]map[string]string
	if err := json.Unmarshal(sidecar["AIGC"], &gb); err != nil {
		t.Fatalf("decode sidecar AIGC: %v", err)
	}
	fields := gb["AIGC"]
	if len(fields) != 7 || fields["Label"] != "AI generated" || fields["ContentProducer"] != "Acme Studio" {
		t.Fatalf("sidecar AIGC object = %v", gb)
	}
}

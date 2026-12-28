package analyze

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

func boolPtr(v bool) *bool { return &v }

func samplingSessionConfig() config.AnalyzeConfig {
	return config.AnalyzeConfig{
		Enabled:              true,
		Mode:                 "jobs",
		Endpoint:             "http://127.0.0.1:1/analyze",
		StreamPattern:        "*",
		Interval:             time.Second,
		Timeout:              time.Second,
		QueueSize:            16,
		Workers:              1,
		MaxJobBytes:          1 << 20,
		MaxFrames:            100,
		Video:                true,
		Audio:                true,
		Sampling:             config.AnalyzeSamplingAll,
		Format:               config.AnalyzeFormatRaw,
		AudioFormat:          config.AnalyzeAudioFormatRaw,
		VADThresholdDB:       config.DefaultAnalyzeVADThresholdDB,
		FFmpegPath:           config.DefaultAnalyzeFFmpegPath,
		MaxSessionsPerStream: config.DefaultAnalyzeMaxSessionsPerStream,
	}
}

// startSamplingSession creates a publishing stream, a module, and a running
// session, and returns once the session is ready to read live frames.
func startSamplingSession(t *testing.T, cfg config.AnalyzeConfig, key string, info *avframe.MediaInfo, opts sessionOptions, before ...*avframe.AVFrame) (*Module, *core.Stream, *session) {
	t.Helper()
	base := analyzeTestConfig()
	base.Analyze = cfg
	s := core.NewServer(base)
	stream, err := s.StreamHub().GetOrCreate(key)
	if err != nil {
		t.Fatal(err)
	}
	if err = stream.SetPublisher(&testPublisher{id: "pub-1", info: info}); err != nil {
		t.Fatal(err)
	}
	for _, frame := range before {
		stream.WriteFrame(frame)
	}
	m := NewModule()
	m.server = s
	m.cfg.Store(&cfg)
	m.jobs = make(chan *job, 32)
	t.Cleanup(m.cancel)

	sess, err := newSession(m, stream, key, "pub-1", 0, cfg, opts)
	if err != nil {
		t.Fatal(err)
	}
	go sess.run()
	select {
	case <-sess.ready:
	case <-time.After(2 * time.Second):
		t.Fatal("session did not become ready")
	}
	t.Cleanup(func() {
		sess.stop()
		sess.wait()
	})
	return m, stream, sess
}

func waitForJob(t *testing.T, jobs <-chan *job) *job {
	t.Helper()
	select {
	case j := <-jobs:
		if j == nil {
			t.Fatal("received nil job")
		}
		return j
	case <-time.After(2 * time.Second):
		t.Fatal("no analysis job was produced")
		return nil
	}
}

func decodeFramePayload(t *testing.T, frame jobFrame) []byte {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(frame.PayloadB64)
	if err != nil {
		t.Fatalf("decode frame payload: %v", err)
	}
	return data
}

func TestNewSamplingPolicy(t *testing.T) {
	tests := []struct {
		name       string
		mutate     func(*config.AnalyzeConfig)
		wantKind   string
		wantLabel  string
		wantMinGap int64
		wantFormat string
		wantAudio  string
		wantFFmpeg string
		wantErr    string
	}{
		{name: "defaults", mutate: func(*config.AnalyzeConfig) {}, wantKind: config.AnalyzeSamplingAll, wantLabel: "all", wantFormat: config.AnalyzeFormatRaw, wantAudio: config.AnalyzeAudioFormatRaw, wantFFmpeg: config.DefaultAnalyzeFFmpegPath},
		{name: "keyframes jpeg", mutate: func(c *config.AnalyzeConfig) { c.Sampling = "keyframes"; c.Format = "jpeg"; c.Audio = false }, wantKind: config.AnalyzeSamplingKeyframes, wantLabel: "keyframes", wantFormat: config.AnalyzeFormatJPEG, wantAudio: config.AnalyzeAudioFormatRaw, wantFFmpeg: config.DefaultAnalyzeFFmpegPath},
		{name: "fps 2.5", mutate: func(c *config.AnalyzeConfig) { c.Sampling = "fps:2.5" }, wantKind: config.AnalyzeSamplingFPS, wantLabel: "fps:2.5", wantMinGap: 400, wantFormat: config.AnalyzeFormatRaw, wantAudio: config.AnalyzeAudioFormatRaw, wantFFmpeg: config.DefaultAnalyzeFFmpegPath},
		{name: "fps 3 rounds up", mutate: func(c *config.AnalyzeConfig) { c.Sampling = "fps:3" }, wantKind: config.AnalyzeSamplingFPS, wantLabel: "fps:3", wantMinGap: 334, wantFormat: config.AnalyzeFormatRaw, wantAudio: config.AnalyzeAudioFormatRaw, wantFFmpeg: config.DefaultAnalyzeFFmpegPath},
		{name: "pcm16k", mutate: func(c *config.AnalyzeConfig) { c.AudioFormat = "pcm16k" }, wantKind: config.AnalyzeSamplingAll, wantLabel: "all", wantFormat: config.AnalyzeFormatRaw, wantAudio: config.AnalyzeAudioFormatPCM16K, wantFFmpeg: config.DefaultAnalyzeFFmpegPath},
		{name: "vad audio only", mutate: func(c *config.AnalyzeConfig) { c.Video = false; c.Audio = true; c.AudioFormat = "pcm16k"; c.VAD = true }, wantKind: config.AnalyzeSamplingAll, wantLabel: "all", wantFormat: config.AnalyzeFormatRaw, wantAudio: config.AnalyzeAudioFormatPCM16K, wantFFmpeg: config.DefaultAnalyzeFFmpegPath},
		{name: "bad sampling", mutate: func(c *config.AnalyzeConfig) { c.Sampling = "fps:0" }, wantErr: "analyze.sampling"},
		{name: "jpeg needs sampling", mutate: func(c *config.AnalyzeConfig) { c.Format = "jpeg" }, wantErr: "analyze.format jpeg requires"},
		{name: "vad needs pcm16k", mutate: func(c *config.AnalyzeConfig) { c.VAD = true }, wantErr: "analyze.vad requires"},
		{name: "no tracks", mutate: func(c *config.AnalyzeConfig) { c.Video = false; c.Audio = false }, wantErr: "analyze.video or analyze.audio must be enabled"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := samplingSessionConfig()
			cfg.FFmpegPath = ""
			tc.mutate(&cfg)
			policy, err := newSamplingPolicy(cfg)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("newSamplingPolicy() error = %v, want containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("newSamplingPolicy() error = %v", err)
			}
			if policy.kind != tc.wantKind || policy.samplingLabel() != tc.wantLabel || policy.minGapMS != tc.wantMinGap {
				t.Fatalf("policy = %+v, want kind=%s label=%s minGap=%d", policy, tc.wantKind, tc.wantLabel, tc.wantMinGap)
			}
			if policy.format != tc.wantFormat || policy.audioFormat != tc.wantAudio || policy.ffmpegPath != tc.wantFFmpeg {
				t.Fatalf("policy = %+v, want format=%s audio=%s ffmpeg=%s", policy, tc.wantFormat, tc.wantAudio, tc.wantFFmpeg)
			}
		})
	}
}

func TestGOPBufferAnnexB(t *testing.T) {
	gop := newGOPBuffer(avframe.CodecH264, []byte{0x67, 0x42}, 4, 1024)
	if !gop.valid {
		t.Fatal("H264 GOP buffer should be valid with a sequence header")
	}
	if !gop.append(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 0, 0, []byte{0x65, 0x01})) {
		t.Fatal("keyframe append failed")
	}
	if !gop.append(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe, 40, 40, []byte{0x41, 0x02})) {
		t.Fatal("interframe append failed")
	}
	want := []byte{
		0x00, 0x00, 0x00, 0x01, 0x67, 0x42,
		0x00, 0x00, 0x00, 0x01, 0x65, 0x01,
		0x00, 0x00, 0x00, 0x01, 0x41, 0x02,
	}
	if got := gop.stream(); !bytes.Equal(got, want) {
		t.Fatalf("gop.stream() = % x, want % x", got, want)
	}

	// Exceeding maxFrames invalidates the buffer until the next keyframe.
	if !gop.append(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe, 80, 80, []byte{0x41, 0x03})) {
		t.Fatal("third frame append failed")
	}
	if !gop.append(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe, 120, 120, []byte{0x41, 0x04})) {
		t.Fatal("fourth frame append failed")
	}
	if gop.append(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe, 160, 160, []byte{0x41, 0x05})) {
		t.Fatal("append beyond maxFrames should fail")
	}
	if gop.valid || gop.stream() != nil {
		t.Fatal("invalidated GOP buffer should not render a stream")
	}

	if newGOPBuffer(avframe.CodecH264, nil, 10, 1024).valid {
		t.Fatal("GOP buffer without sequence header should be invalid")
	}
	if newGOPBuffer(avframe.CodecVP8, []byte{1}, 10, 1024).valid {
		t.Fatal("GOP buffer for unsupported codec should be invalid")
	}

	mismatch := newGOPBuffer(avframe.CodecH264, []byte{0x67, 0x42}, 10, 1024)
	if mismatch.append(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH265, avframe.FrameTypeKeyframe, 0, 0, []byte{1})) {
		t.Fatal("codec mismatch append should fail")
	}
	if mismatch.valid {
		t.Fatal("codec mismatch should invalidate the GOP buffer")
	}

	small := newGOPBuffer(avframe.CodecH264, []byte{0x67, 0x42}, 10, 5)
	if small.append(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 0, 0, []byte{0x65, 0x01})) {
		t.Fatal("append beyond maxBytes should fail")
	}
}

func TestJPEGDecodeArgs(t *testing.T) {
	if format, ok := ffmpegInputFormat(avframe.CodecH264); !ok || format != "h264" {
		t.Fatalf("ffmpegInputFormat(H264) = %q, %v", format, ok)
	}
	if format, ok := ffmpegInputFormat(avframe.CodecH265); !ok || format != "hevc" {
		t.Fatalf("ffmpegInputFormat(H265) = %q, %v", format, ok)
	}
	if _, ok := ffmpegInputFormat(avframe.CodecAAC); ok {
		t.Fatal("ffmpegInputFormat(AAC) should not be supported")
	}
	args := strings.Join(jpegDecodeArgs("h264", 3), " ")
	for _, want := range []string{"-f h264", "-i pipe:0", `select=eq(n\,3)`, "-frames:v 1", "-c:v mjpeg", "-f image2pipe", "pipe:1"} {
		if !strings.Contains(args, want) {
			t.Fatalf("jpegDecodeArgs missing %q: %s", want, args)
		}
	}
}

func TestRunJPEGDecodeStub(t *testing.T) {
	var mu sync.Mutex
	var names []string
	var calls [][]string
	command := func(ctx context.Context, name string, args ...string) *exec.Cmd {
		mu.Lock()
		names = append(names, name)
		calls = append(calls, append([]string(nil), args...))
		mu.Unlock()
		return exec.CommandContext(ctx, "/bin/sh", "-c", `cat >/dev/null; printf '\377\330\377\331'`)
	}
	img, err := runJPEGDecode(context.Background(), command, "stub-ffmpeg", "h264", []byte{0, 0, 0, 1, 0x65}, 2)
	if err != nil {
		t.Fatalf("runJPEGDecode: %v", err)
	}
	if !bytes.Equal(img, []byte{0xFF, 0xD8, 0xFF, 0xD9}) {
		t.Fatalf("stub image = % x", img)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(names) != 1 || names[0] != "stub-ffmpeg" {
		t.Fatalf("command names = %v", names)
	}
	if len(calls) != 1 || !strings.Contains(strings.Join(calls[0], " "), `select=eq(n\,2)`) {
		t.Fatalf("command args = %v", calls)
	}
}

func TestRunJPEGDecodeErrors(t *testing.T) {
	if _, err := runJPEGDecode(context.Background(), nil, "ffmpeg", "h264", nil, 0); err == nil || !strings.Contains(err.Error(), "empty video GOP") {
		t.Fatalf("empty input error = %v", err)
	}
	failing := func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "/bin/sh", "-c", "echo decoder failed >&2; exit 1")
	}
	if _, err := runJPEGDecode(context.Background(), failing, "ffmpeg", "h264", []byte{1}, 0); err == nil || !strings.Contains(err.Error(), "ffmpeg jpeg decode") || !strings.Contains(err.Error(), "decoder failed") {
		t.Fatalf("failing stub error = %v", err)
	}
	notJPEG := func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "/bin/sh", "-c", `cat >/dev/null; printf 'not-an-image'`)
	}
	if _, err := runJPEGDecode(context.Background(), notJPEG, "ffmpeg", "h264", []byte{1}, 0); err == nil || !strings.Contains(err.Error(), "did not produce a JPEG") {
		t.Fatalf("non-JPEG stub error = %v", err)
	}
}

func TestSessionKeyframeSamplingRaw(t *testing.T) {
	cfg := samplingSessionConfig()
	cfg.Sampling = "keyframes"
	cfg.Interval = 100 * time.Millisecond
	info := &avframe.MediaInfo{VideoCodec: avframe.CodecH264, AudioCodec: avframe.CodecAAC, SampleRate: 44100, Channels: 2}
	m, stream, sess := startSamplingSession(t, cfg, "live/test", info, sessionOptions{backend: config.DefaultAnalyzeBackend, trigger: "manual", manual: true},
		avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x67, 0x42}),
		avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x12, 0x10}),
	)

	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 0, 0, []byte{1}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeInterframe, 10, 10, []byte{2}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe, 50, 50, []byte{3}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeInterframe, 60, 60, []byte{4}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 200, 200, []byte{5}))

	j := waitForJob(t, m.jobs)
	if j.Window.StartMS != 0 || j.Window.EndMS != 60 {
		t.Fatalf("unexpected window: %+v", j.Window)
	}
	if j.Video == nil || len(j.Video.Frames) != 1 {
		t.Fatalf("keyframe sampling should keep one video frame: %+v", j.Video)
	}
	if j.Video.Frames[0].Type != "keyframe" || j.Video.Frames[0].DTSMS != 0 {
		t.Fatalf("unexpected video frame: %+v", j.Video.Frames[0])
	}
	if j.Audio == nil || len(j.Audio.Frames) != 2 {
		t.Fatalf("audio frames between keyframes should stay in the window: %+v", j.Audio)
	}
	if j.SessionID != sess.id || j.Backend != config.DefaultAnalyzeBackend || j.Sampling != "keyframes" || j.Format != config.AnalyzeFormatRaw || j.AudioFormat != config.AnalyzeAudioFormatRaw {
		t.Fatalf("unexpected job policy metadata: %+v", j)
	}
	if info := sess.snapshotInfo(); info.Sampling != "keyframes" || info.Backend != config.DefaultAnalyzeBackend || info.Trigger != "manual" {
		t.Fatalf("unexpected session info: %+v", info)
	}
}

func TestSessionFPSSamplingRaw(t *testing.T) {
	cfg := samplingSessionConfig()
	cfg.Sampling = "fps:10"
	cfg.Audio = false
	cfg.Interval = time.Second
	info := &avframe.MediaInfo{VideoCodec: avframe.CodecH264}
	m, stream, _ := startSamplingSession(t, cfg, "live/test", info, sessionOptions{backend: config.DefaultAnalyzeBackend, trigger: "manual", manual: true},
		avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x67, 0x42}),
	)

	for _, dts := range []int64{0, 50, 100, 150, 200, 1200} {
		stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, dts, dts, []byte{byte(dts)})) // #nosec G115 -- payload marker; truncation is harmless
	}

	j := waitForJob(t, m.jobs)
	if j.Window.StartMS != 0 || j.Window.EndMS != 200 {
		t.Fatalf("unexpected window: %+v", j.Window)
	}
	if j.Video == nil || len(j.Video.Frames) != 3 {
		t.Fatalf("fps sampling should keep 3 frames: %+v", j.Video)
	}
	wantDTS := []int64{0, 100, 200}
	for i, want := range wantDTS {
		if j.Video.Frames[i].DTSMS != want {
			t.Fatalf("frame %d DTS = %d, want %d", i, j.Video.Frames[i].DTSMS, want)
		}
	}
	if j.Sampling != "fps:10" {
		t.Fatalf("job sampling = %q, want fps:10", j.Sampling)
	}
}

func TestSessionJPEGSamplingWindows(t *testing.T) {
	cfg := samplingSessionConfig()
	cfg.Sampling = "fps:1"
	cfg.Format = "jpeg"
	cfg.Audio = false
	cfg.Interval = 1500 * time.Millisecond
	cfg.FFmpegPath = "stub-ffmpeg"
	info := &avframe.MediaInfo{VideoCodec: avframe.CodecH264}
	m, stream, _ := startSamplingSession(t, cfg, "live/test", info, sessionOptions{backend: config.DefaultAnalyzeBackend, trigger: "manual", manual: true},
		avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x67, 0x42}),
	)

	var mu sync.Mutex
	var names []string
	var decoded []string
	m.command = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		mu.Lock()
		names = append(names, name)
		for _, arg := range args {
			if strings.HasPrefix(arg, "select=") {
				decoded = append(decoded, arg)
			}
		}
		mu.Unlock()
		return exec.CommandContext(ctx, "/bin/sh", "-c", `cat >/dev/null; printf '\377\330\377\331'`)
	}

	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 0, 0, []byte{0x65, 1}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe, 1000, 1000, []byte{0x41, 2}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe, 1500, 1500, []byte{0x41, 3}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 2000, 2000, []byte{0x65, 4}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe, 2500, 2500, []byte{0x41, 5}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 3000, 3000, []byte{0x65, 6}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 4500, 4500, []byte{0x65, 7}))

	first := waitForJob(t, m.jobs)
	second := waitForJob(t, m.jobs)

	check := func(name string, j *job, wantStart, wantEnd int64, wantDTS []int64) {
		t.Helper()
		if j.Window.StartMS != wantStart || j.Window.EndMS != wantEnd {
			t.Fatalf("%s window = %+v, want [%d, %d]", name, j.Window, wantStart, wantEnd)
		}
		if j.Video == nil || j.Video.Codec != jpegCodecName || j.Video.Format != config.AnalyzeFormatJPEG {
			t.Fatalf("%s video track = %+v", name, j.Video)
		}
		if j.Video.SequenceHeaderB64 != "" {
			t.Fatalf("%s jpeg track should not carry a sequence header", name)
		}
		if j.Audio != nil {
			t.Fatalf("%s unexpected audio track: %+v", name, j.Audio)
		}
		if len(j.Video.Frames) != len(wantDTS) {
			t.Fatalf("%s frames = %d, want %d", name, len(j.Video.Frames), len(wantDTS))
		}
		for i, want := range wantDTS {
			frame := j.Video.Frames[i]
			if frame.DTSMS != want || frame.Type != "image" {
				t.Fatalf("%s frame %d = %+v, want image at %d", name, i, frame, want)
			}
			if payload := decodeFramePayload(t, frame); !bytes.Equal(payload, []byte{0xFF, 0xD8, 0xFF, 0xD9}) {
				t.Fatalf("%s frame %d payload = % x", name, i, payload)
			}
		}
		if j.Format != config.AnalyzeFormatJPEG || j.Sampling != "fps:1" {
			t.Fatalf("%s job format/sampling = %q/%q", name, j.Format, j.Sampling)
		}
	}
	check("first", first, 0, 1000, []int64{0, 1000})
	check("second", second, 2000, 3000, []int64{2000, 3000})

	mu.Lock()
	defer mu.Unlock()
	wantDecoded := []string{`select=eq(n\,0)`, `select=eq(n\,1)`, `select=eq(n\,0)`, `select=eq(n\,0)`, `select=eq(n\,0)`}
	if strings.Join(decoded, ",") != strings.Join(wantDecoded, ",") {
		t.Fatalf("decoded frame indexes = %v, want %v", decoded, wantDecoded)
	}
	for i, name := range names {
		if name != "stub-ffmpeg" {
			t.Fatalf("decode call %d used %q, want stub-ffmpeg", i, name)
		}
	}
}

func TestSessionPCM16KAudioOnly(t *testing.T) {
	cfg := samplingSessionConfig()
	cfg.Video = false
	cfg.Audio = true
	cfg.AudioFormat = "pcm16k"
	cfg.Interval = 100 * time.Millisecond
	info := &avframe.MediaInfo{AudioCodec: avframe.CodecG711U, SampleRate: 8000, Channels: 1}
	m, stream, sess := startSamplingSession(t, cfg, "live/audio", info, sessionOptions{backend: config.DefaultAnalyzeBackend, trigger: "manual", manual: true})

	silence := bytes.Repeat([]byte{0xFF}, 160)
	for _, dts := range []int64{0, 20, 40, 60, 80, 100} {
		stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecG711U, avframe.FrameTypeInterframe, dts, dts, silence))
	}

	j := waitForJob(t, m.jobs)
	if j.Video != nil {
		t.Fatalf("audio-only pcm16k job unexpectedly has video: %+v", j.Video)
	}
	if j.Window.StartMS != 0 || j.Window.EndMS != 80 {
		t.Fatalf("unexpected window: %+v", j.Window)
	}
	if j.AudioFormat != config.AnalyzeAudioFormatPCM16K || j.Format != config.AnalyzeFormatRaw {
		t.Fatalf("unexpected job formats: %+v", j)
	}
	if j.Audio == nil || j.Audio.Codec != pcm16kCodecName || j.Audio.Format != config.AnalyzeAudioFormatPCM16K {
		t.Fatalf("unexpected audio track: %+v", j.Audio)
	}
	if j.Audio.SampleRate != pcm16kSampleRate || j.Audio.Channels != pcm16kChannels || j.Audio.SequenceHeaderB64 != "" {
		t.Fatalf("unexpected pcm16k metadata: %+v", j.Audio)
	}
	if len(j.Audio.Frames) != 5 {
		t.Fatalf("audio frames = %d, want 5", len(j.Audio.Frames))
	}
	wantLengths := []int{636, 640, 640, 640, 640}
	for i, frame := range j.Audio.Frames {
		payload := decodeFramePayload(t, frame)
		if len(payload) != wantLengths[i] {
			t.Fatalf("frame %d pcm length = %d, want %d", i, len(payload), wantLengths[i])
		}
		if !bytes.Equal(payload, make([]byte, len(payload))) {
			t.Fatalf("frame %d silence did not decode to zero PCM", i)
		}
	}
	// mediaBytes is counted after the job is queued, so the receiver can see
	// the job before the emitter has updated the counter.
	deadline := time.Now().Add(2 * time.Second)
	for {
		got := sess.mediaBytes.Load()
		if got == 3196 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("session media bytes = %d, want 3196", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestVADGate(t *testing.T) {
	if got := pcmDBFS16(make([]byte, 640)); got != vadFloorDB {
		t.Fatalf("silence dBFS = %v, want %v", got, vadFloorDB)
	}
	loudChunk := pcmConstantChunk(1000)
	if db := pcmDBFS16(loudChunk); db < -31 || db > -30 {
		t.Fatalf("loud chunk dBFS = %v, want around -30.3", db)
	}
	if db := pcmDBFS16(pcmConstantChunk(32767)); db < -0.01 || db > 0 {
		t.Fatalf("full scale dBFS = %v, want near 0", db)
	}

	gate := newVADGate(-45)
	silent := make([]byte, vadChunkBytes)
	for i := 0; i < 25; i++ {
		if gate.feed(silent) {
			t.Fatalf("silence confirmed speech at chunk %d", i)
		}
	}
	for i := 0; i < vadMinSpeechChunks-1; i++ {
		if gate.feed(loudChunk) {
			t.Fatalf("speech confirmed too early at chunk %d", i)
		}
	}
	if !gate.feed(loudChunk) {
		t.Fatal("speech was not confirmed after 200ms of loud chunks")
	}
	for i := 0; i < vadHangoverChunks; i++ {
		if !gate.feed(silent) {
			t.Fatalf("hangover ended early at chunk %d", i)
		}
	}
	if gate.feed(silent) {
		t.Fatal("speech stayed active after the hangover expired")
	}

	split := newVADGate(-45)
	for i := 0; i < 2*vadMinSpeechChunks-1; i++ {
		if split.feed(loudChunk[:vadChunkBytes/2]) {
			t.Fatalf("split feed confirmed speech early at half-chunk %d", i)
		}
	}
	if !split.feed(loudChunk[:vadChunkBytes/2]) {
		t.Fatal("split feed did not confirm speech across chunk boundaries")
	}
}

//nolint:gosec // G115: splits a two's-complement PCM sample into bytes.
func pcmConstantChunk(sample int16) []byte {
	chunk := make([]byte, vadChunkBytes)
	for i := 0; i+1 < len(chunk); i += 2 {
		chunk[i] = byte(uint16(sample))
		chunk[i+1] = byte(uint16(sample) >> 8)
	}
	return chunk
}

func TestSessionVADSkipsSilentWindows(t *testing.T) {
	cfg := samplingSessionConfig()
	cfg.Video = false
	cfg.Audio = true
	cfg.AudioFormat = "pcm16k"
	cfg.VAD = true
	cfg.VADThresholdDB = -45
	cfg.Interval = 300 * time.Millisecond
	info := &avframe.MediaInfo{AudioCodec: avframe.CodecG711U, SampleRate: 8000, Channels: 1}
	m, stream, sess := startSamplingSession(t, cfg, "live/audio", info, sessionOptions{backend: config.DefaultAnalyzeBackend, trigger: "manual", manual: true})

	silence := bytes.Repeat([]byte{0xFF}, 160)
	loud := bytes.Repeat([]byte{0x80}, 160)
	for dts := int64(0); dts < 300; dts += 20 {
		stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecG711U, avframe.FrameTypeInterframe, dts, dts, silence))
	}
	for dts := int64(300); dts <= 600; dts += 20 {
		stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecG711U, avframe.FrameTypeInterframe, dts, dts, loud))
	}

	j := waitForJob(t, m.jobs)
	if j.Window.StartMS != 300 || j.Window.EndMS != 580 {
		t.Fatalf("unexpected speech window: %+v", j.Window)
	}
	if j.Audio == nil || len(j.Audio.Frames) != 15 {
		t.Fatalf("unexpected speech audio track: %+v", j.Audio)
	}
	payload := decodeFramePayload(t, j.Audio.Frames[0])
	if len(payload) != 640 {
		t.Fatalf("speech frame pcm length = %d, want 640", len(payload))
	}
	// 0x80 in mu-law decodes to 32124; the resampler interpolates the first
	// output sample from the previous (silent) frame, then reaches half scale.
	if payload[2] != 0xBE || payload[3] != 0x3E {
		t.Fatalf("speech frame second sample = % x, want be 3e", payload[2:4])
	}
	if db := pcmDBFS16(payload); db < -20 {
		t.Fatalf("speech frame level = %v dBFS, want loud", db)
	}
	if sess.windowsSkipped.Load() != 1 || m.vadSkips.Load() != 1 {
		t.Fatalf("vad skips: session=%d module=%d, want 1/1", sess.windowsSkipped.Load(), m.vadSkips.Load())
	}
	if info := sess.snapshotInfo(); info.WindowsSkipped != 1 || !info.VAD || info.AudioFormat != config.AnalyzeAudioFormatPCM16K {
		t.Fatalf("unexpected session info: %+v", info)
	}
}

func TestProcessUsesBackendEndpointAndHeaders(t *testing.T) {
	top := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("top-level endpoint should not be used for a backend-overridden job")
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer top.Close()

	var gotHeader string
	var gotPath string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeader = r.Header.Get("X-VLM")
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"events":[{"type":"object","text":"person"}]}`))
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
	cfg := samplingSessionConfig()
	cfg.Endpoint = top.URL
	cfg.Headers = map[string]string{"X-Top": "top"}
	m.cfg.Store(&cfg)
	t.Cleanup(m.cancel)

	m.process(&job{
		SchemaVersion: jobSchemaVersion,
		JobID:         "job-1",
		StreamKey:     "live/test",
		SessionID:     "ana_1",
		Backend:       "vlm",
		Window:        jobWindow{StartMS: 0, EndMS: 100},
		Video:         &jobTrack{Codec: "H264", Frames: []jobFrame{{Type: "keyframe", DTSMS: 0, PayloadB64: "AQ=="}}},
		endpoint:      backend.URL,
		headers:       map[string]string{"X-VLM": "1"},
	})

	select {
	case ctx := <-captured:
		if ctx.Extra["session_id"] != "ana_1" || ctx.Extra["backend"] != "vlm" {
			t.Fatalf("event extra missing session or backend: %+v", ctx.Extra)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no analysis result event was emitted")
	}
	if gotHeader != "1" || gotPath != "/" {
		t.Fatalf("backend request header = %q path = %q", gotHeader, gotPath)
	}
}

func TestManualSessionBackendsAndValidation(t *testing.T) {
	cfg := samplingSessionConfig()
	cfg.MaxSessionsPerStream = 2
	cfg.Backends = []config.AnalyzeBackendConfig{
		{
			Name:          "vlm",
			Endpoint:      "http://127.0.0.1:2/vlm",
			StreamPattern: "live/*",
			Sampling:      "keyframes",
			Video:         boolPtr(true),
			Audio:         boolPtr(false),
			Headers:       map[string]string{"X-VLM": "1"},
		},
		{
			Name:          "asr",
			AudioFormat:   "pcm16k",
			Video:         boolPtr(false),
			Audio:         boolPtr(true),
			StreamPattern: "live/*",
		},
	}
	base := analyzeTestConfig()
	base.Analyze = cfg
	s := core.NewServer(base)
	stream, err := s.StreamHub().GetOrCreate("live/test")
	if err != nil {
		t.Fatal(err)
	}
	if err = stream.SetPublisher(&testPublisher{id: "pub-1", info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264, AudioCodec: avframe.CodecAAC, SampleRate: 44100, Channels: 2}}); err != nil {
		t.Fatal(err)
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x67, 0x42}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x12, 0x10}))

	audioOnly, err := s.StreamHub().GetOrCreate("live/g729")
	if err != nil {
		t.Fatal(err)
	}
	if err := audioOnly.SetPublisher(&testPublisher{id: "pub-g729", info: &avframe.MediaInfo{AudioCodec: avframe.CodecG729, SampleRate: 8000, Channels: 1}}); err != nil {
		t.Fatal(err)
	}

	m := NewModule()
	m.server = s
	m.cfg.Store(&cfg)
	m.jobs = make(chan *job, 8)
	t.Cleanup(func() { _ = m.Close() })

	post := func(body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/analyze/sessions", strings.NewReader(body))
		recorder := httptest.NewRecorder()
		m.handleStartSession(recorder, request)
		return recorder
	}
	decodeSession := func(recorder *httptest.ResponseRecorder) SessionInfo {
		t.Helper()
		var created struct {
			Session SessionInfo `json:"session"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &created); err != nil {
			t.Fatal(err)
		}
		return created.Session
	}

	recorder := post(`{"stream_key":"live/test","backend":"vlm"}`)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("vlm start status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	vlm := decodeSession(recorder)
	if vlm.Backend != "vlm" || vlm.Sampling != "keyframes" || vlm.Format != config.AnalyzeFormatRaw || vlm.AudioFormat != config.AnalyzeAudioFormatRaw {
		t.Fatalf("unexpected vlm session: %+v", vlm)
	}

	recorder = post(`{"stream_key":"live/test","backend":"vlm","sampling":"fps:1","format":"jpeg"}`)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("jpeg override start status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	jpeg := decodeSession(recorder)
	if jpeg.Sampling != "fps:1" || jpeg.Format != config.AnalyzeFormatJPEG {
		t.Fatalf("unexpected jpeg session: %+v", jpeg)
	}

	if recorder := post(`{"stream_key":"live/test","backend":"vlm"}`); recorder.Code != http.StatusConflict {
		t.Fatalf("over-limit start status = %d, want 409 (body %s)", recorder.Code, recorder.Body.String())
	}
	if recorder := post(`{"stream_key":"live/test","backend":"missing"}`); recorder.Code != http.StatusBadRequest {
		t.Fatalf("unknown backend status = %d, want 400", recorder.Code)
	}
	if recorder := post(`{"stream_key":"live/test","backend":"vlm","sampling":"every"}`); recorder.Code != http.StatusBadRequest {
		t.Fatalf("bad sampling status = %d, want 400", recorder.Code)
	}
	if recorder := post(`{"stream_key":"live/test","backend":"vlm","format":"jpeg","sampling":"all"}`); recorder.Code != http.StatusBadRequest {
		t.Fatalf("jpeg with all sampling status = %d, want 400", recorder.Code)
	}
	if recorder := post(`{"stream_key":"live/test","backend":"vlm","vad":true}`); recorder.Code != http.StatusBadRequest {
		t.Fatalf("vad without pcm16k status = %d, want 400", recorder.Code)
	}
	if recorder := post(`{"stream_key":"live/g729","backend":"asr"}`); recorder.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unsupported audio codec status = %d, want 422 (body %s)", recorder.Code, recorder.Body.String())
	}
	if recorder := post(`{"stream_key":"live/test","unknown_field":true}`); recorder.Code != http.StatusBadRequest {
		t.Fatalf("unknown field status = %d, want 400", recorder.Code)
	}
}

func TestManualSessionDurationExpires(t *testing.T) {
	cfg := samplingSessionConfig()
	cfg.Audio = false
	base := analyzeTestConfig()
	base.Analyze = cfg
	s := core.NewServer(base)
	stream, err := s.StreamHub().GetOrCreate("live/test")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.SetPublisher(&testPublisher{id: "pub-1", info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264}}); err != nil {
		t.Fatal(err)
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x67, 0x42}))

	m := NewModule()
	m.server = s
	m.cfg.Store(&cfg)
	m.jobs = make(chan *job, 8)
	t.Cleanup(func() { _ = m.Close() })

	request := httptest.NewRequest(http.MethodPost, "/api/v1/analyze/sessions", strings.NewReader(`{"stream_key":"live/test","duration_ms":1000}`))
	recorder := httptest.NewRecorder()
	m.handleStartSession(recorder, request)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("start status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var created struct {
		Session SessionInfo `json:"session"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Session.ExpiresAt == nil || time.Until(*created.Session.ExpiresAt) <= 0 || time.Until(*created.Session.ExpiresAt) > 2*time.Second {
		t.Fatalf("unexpected expires_at: %+v", created.Session.ExpiresAt)
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		m.mu.Lock()
		remaining := len(m.sessions)
		m.mu.Unlock()
		if remaining == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("bounded session was not removed after its duration expired")
		}
		time.Sleep(20 * time.Millisecond)
	}

	short := httptest.NewRequest(http.MethodPost, "/api/v1/analyze/sessions", strings.NewReader(`{"stream_key":"live/test","duration_ms":999}`))
	shortRecorder := httptest.NewRecorder()
	m.handleStartSession(shortRecorder, short)
	if shortRecorder.Code != http.StatusBadRequest {
		t.Fatalf("short duration status = %d, want 400", shortRecorder.Code)
	}
}

func waitForSessions(t *testing.T, m *Module, want int) []SessionInfo {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		sessions := m.AnalyzeSessions()
		if len(sessions) == want {
			return sessions
		}
		if time.Now().After(deadline) {
			t.Fatalf("active sessions = %d, want %d", len(sessions), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPublishStartsMultipleBackendSessions(t *testing.T) {
	cfg := samplingSessionConfig()
	cfg.Backends = []config.AnalyzeBackendConfig{
		{Name: "vlm", Sampling: "keyframes", Format: "raw", Video: boolPtr(true), Audio: boolPtr(false)},
		{Name: "asr", AudioFormat: "pcm16k", Video: boolPtr(false), Audio: boolPtr(true)},
	}
	base := analyzeTestConfig()
	base.Analyze = cfg
	s := core.NewServer(base)
	stream, err := s.StreamHub().GetOrCreate("live/test")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.SetPublisher(&testPublisher{id: "pub-1", info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264, AudioCodec: avframe.CodecG711U, SampleRate: 8000, Channels: 1}}); err != nil {
		t.Fatal(err)
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x67, 0x42}))

	m := NewModule()
	m.server = s
	m.cfg.Store(&cfg)
	m.jobs = make(chan *job, 8)
	t.Cleanup(func() { _ = m.Close() })

	ctx := &core.EventContext{StreamKey: "live/test", PublisherID: "pub-1", PublisherGeneration: 1}
	if err := m.onPublish(ctx); err != nil {
		t.Fatal(err)
	}
	sessions := waitForSessions(t, m, 3)
	backends := make(map[string]SessionInfo, len(sessions))
	for _, sess := range sessions {
		if sess.Trigger != "publish" || sess.Manual {
			t.Fatalf("unexpected publish session: %+v", sess)
		}
		backends[sess.Backend] = sess
	}
	for _, name := range []string{config.DefaultAnalyzeBackend, "vlm", "asr"} {
		if _, ok := backends[name]; !ok {
			t.Fatalf("missing publish session for backend %q: %+v", name, sessions)
		}
	}
	if backends["vlm"].Sampling != "keyframes" || backends["asr"].AudioFormat != config.AnalyzeAudioFormatPCM16K {
		t.Fatalf("backend policies were not applied: %+v", backends)
	}

	// A repeated publish event for the same publisher is deduplicated.
	if err := m.onPublish(ctx); err != nil {
		t.Fatal(err)
	}
	if sessions := m.AnalyzeSessions(); len(sessions) != 3 {
		t.Fatalf("repeated publish created duplicate sessions: %d", len(sessions))
	}
}

func TestPublishRespectsSessionLimit(t *testing.T) {
	cfg := samplingSessionConfig()
	cfg.MaxSessionsPerStream = 1
	cfg.Backends = []config.AnalyzeBackendConfig{
		{Name: "vlm", Sampling: "keyframes", Format: "raw", Video: boolPtr(true), Audio: boolPtr(false)},
	}
	base := analyzeTestConfig()
	base.Analyze = cfg
	s := core.NewServer(base)
	stream, err := s.StreamHub().GetOrCreate("live/test")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.SetPublisher(&testPublisher{id: "pub-1", info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264}}); err != nil {
		t.Fatal(err)
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x67, 0x42}))

	m := NewModule()
	m.server = s
	m.cfg.Store(&cfg)
	m.jobs = make(chan *job, 8)
	t.Cleanup(func() { _ = m.Close() })

	if err := m.onPublish(&core.EventContext{StreamKey: "live/test", PublisherID: "pub-1"}); err != nil {
		t.Fatal(err)
	}
	sessions := waitForSessions(t, m, 1)
	if sessions[0].Backend != config.DefaultAnalyzeBackend {
		t.Fatalf("first publish session backend = %q, want default", sessions[0].Backend)
	}
	if m.sessionLimitRejects.Load() != 1 {
		t.Fatalf("session limit rejects = %d, want 1", m.sessionLimitRejects.Load())
	}
}

func TestModerationTriggerStartsSession(t *testing.T) {
	cfg := samplingSessionConfig()
	cfg.Backends = []config.AnalyzeBackendConfig{
		{Name: "vlm", Sampling: "keyframes", Format: "raw", Video: boolPtr(true), Audio: boolPtr(false), StreamPattern: "live/*"},
	}
	cfg.Triggers = config.AnalyzeTriggerConfig{
		Enabled:  true,
		Events:   []string{"alarm", "moderation"},
		Backend:  "vlm",
		Interval: 500 * time.Millisecond,
		Duration: 30 * time.Second,
		Cooldown: time.Minute,
	}
	base := analyzeTestConfig()
	base.Analyze = cfg
	s := core.NewServer(base)
	stream, err := s.StreamHub().GetOrCreate("live/test")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.SetPublisher(&testPublisher{id: "pub-1", info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264}}); err != nil {
		t.Fatal(err)
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x67, 0x42}))

	m := NewModule()
	m.server = s
	m.cfg.Store(&cfg)
	m.jobs = make(chan *job, 8)
	t.Cleanup(func() { _ = m.Close() })
	for _, hook := range m.Hooks() {
		s.GetEventBus().Register(hook)
	}

	if err := s.GetEventBus().EmitAsync(core.EventModeration, &core.EventContext{StreamKey: "live/test", Extra: map[string]any{"action": "flag"}}); err != nil {
		t.Fatal(err)
	}
	sessions := waitForSessions(t, m, 1)
	sess := sessions[0]
	if sess.Trigger != "moderation" || sess.Backend != "vlm" || sess.Manual {
		t.Fatalf("unexpected trigger session: %+v", sess)
	}
	if sess.Sampling != "keyframes" || sess.ExpiresAt == nil || time.Until(*sess.ExpiresAt) > 31*time.Second {
		t.Fatalf("trigger session did not apply backend/duration policy: %+v", sess)
	}
	if m.triggerStarted.Load() != 1 {
		t.Fatalf("trigger started = %d, want 1", m.triggerStarted.Load())
	}

	// A second moderation event inside the cooldown is skipped.
	if err := s.GetEventBus().EmitAsync(core.EventModeration, &core.EventContext{StreamKey: "live/test"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for m.triggerSkipped.Load() != 1 {
		if time.Now().After(deadline) {
			t.Fatal("cooldown skip was not counted")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if sessions := m.AnalyzeSessions(); len(sessions) != 1 {
		t.Fatalf("cooldown created another session: %d", len(sessions))
	}

	// A stream outside the trigger pattern is ignored.
	if err := s.GetEventBus().EmitAsync(core.EventModeration, &core.EventContext{StreamKey: "other/test"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if sessions := m.AnalyzeSessions(); len(sessions) != 1 {
		t.Fatalf("non-matching stream started a session: %d", len(sessions))
	}
}

func TestTriggerDisabledIgnored(t *testing.T) {
	cfg := samplingSessionConfig()
	cfg.Triggers.Enabled = false
	base := analyzeTestConfig()
	base.Analyze = cfg
	s := core.NewServer(base)
	stream, err := s.StreamHub().GetOrCreate("live/test")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.SetPublisher(&testPublisher{id: "pub-1", info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264}}); err != nil {
		t.Fatal(err)
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x67, 0x42}))

	m := NewModule()
	m.server = s
	m.cfg.Store(&cfg)
	m.jobs = make(chan *job, 8)
	t.Cleanup(m.cancel)

	if err := m.onModerationTrigger(&core.EventContext{StreamKey: "live/test"}); err != nil {
		t.Fatal(err)
	}
	if err := m.onAlarmTrigger(&core.EventContext{Extra: map[string]any{"device_id": "dev-1"}}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if sessions := m.AnalyzeSessions(); len(sessions) != 0 {
		t.Fatalf("disabled triggers started %d sessions", len(sessions))
	}
	if m.triggerStarted.Load() != 0 || m.triggerSkipped.Load() != 0 {
		t.Fatalf("disabled triggers changed counters: started=%d skipped=%d", m.triggerStarted.Load(), m.triggerSkipped.Load())
	}
}

type testAlarmResolver struct {
	deviceID string
	keys     []string
}

func (r *testAlarmResolver) Name() string                   { return "gb28181" }
func (r *testAlarmResolver) Init(*core.Server) error        { return nil }
func (r *testAlarmResolver) Hooks() []core.HookRegistration { return nil }
func (r *testAlarmResolver) Close() error                   { return nil }
func (r *testAlarmResolver) StreamKeysForDevice(deviceID string) []string {
	if deviceID == r.deviceID {
		return r.keys
	}
	return nil
}

func TestAlarmTriggerResolvesDeviceStream(t *testing.T) {
	cfg := samplingSessionConfig()
	cfg.Backends = []config.AnalyzeBackendConfig{
		{Name: "vlm", Sampling: "keyframes", Format: "raw", Video: boolPtr(true), Audio: boolPtr(false), StreamPattern: "*"},
	}
	cfg.Triggers = config.AnalyzeTriggerConfig{
		Enabled:  true,
		Events:   []string{"alarm"},
		Backend:  "vlm",
		Duration: 30 * time.Second,
		Cooldown: time.Minute,
	}
	base := analyzeTestConfig()
	base.Analyze = cfg
	s := core.NewServer(base)
	s.RegisterModule(&testAlarmResolver{deviceID: "dev-1", keys: []string{"live/missing", "live/test"}})
	stream, err := s.StreamHub().GetOrCreate("live/test")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.SetPublisher(&testPublisher{id: "pub-1", info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264}}); err != nil {
		t.Fatal(err)
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x67, 0x42}))

	m := NewModule()
	m.server = s
	m.cfg.Store(&cfg)
	m.jobs = make(chan *job, 8)
	t.Cleanup(func() { _ = m.Close() })
	for _, hook := range m.Hooks() {
		s.GetEventBus().Register(hook)
	}

	// An unknown device does not resolve to a stream.
	if err := s.GetEventBus().EmitAsync(core.EventAlarm, &core.EventContext{Extra: map[string]any{"device_id": "dev-unknown"}}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if sessions := m.AnalyzeSessions(); len(sessions) != 0 {
		t.Fatalf("unknown alarm device started %d sessions", len(sessions))
	}

	if err := s.GetEventBus().EmitAsync(core.EventAlarm, &core.EventContext{Extra: map[string]any{"device_id": "dev-1"}}); err != nil {
		t.Fatal(err)
	}
	sessions := waitForSessions(t, m, 1)
	if sessions[0].StreamKey != "live/test" || sessions[0].Trigger != "alarm" || sessions[0].Backend != "vlm" {
		t.Fatalf("unexpected alarm session: %+v", sessions[0])
	}
}

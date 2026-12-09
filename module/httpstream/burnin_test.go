package httpstream

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

// burnInTestSegment returns a minimally shaped MPEG-TS payload: two packets
// that start with the sync byte.
func burnInTestSegment() []byte {
	data := make([]byte, 2*188)
	data[0] = 0x47
	data[188] = 0x47
	return data
}

func TestBuildSRTClipsToWindow(t *testing.T) {
	cues := []SubtitleCue{
		{StartMS: 1000, EndMS: 3000, Text: "hello"},
		{StartMS: 2500, EndMS: 4000, Text: "world"},
		{StartMS: 5000, EndMS: 6000, Text: "outside"},
	}
	clipped := cuesForWindow(cues, 2000, 3500)
	if len(clipped) != 2 {
		t.Fatalf("clipped cues = %+v, want two overlapping cues", clipped)
	}
	body := string(buildSRT(clipped))
	for _, want := range []string{
		"1\n00:00:02,000 --> 00:00:03,000\nhello\n\n",
		"2\n00:00:02,500 --> 00:00:03,500\nworld\n\n",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("SRT missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "outside") {
		t.Fatalf("SRT retained a cue outside the window:\n%s", body)
	}
	if got := buildSRT(nil); got != nil {
		t.Fatalf("empty SRT = %q, want nil", got)
	}
}

func TestFormatSRTTimestamp(t *testing.T) {
	cases := map[int64]string{
		0:     "00:00:00,000",
		1234:  "00:00:01,234",
		61001: "00:01:01,001",
	}
	for input, want := range cases {
		if got := formatSRTTimestamp(input); got != want {
			t.Errorf("formatSRTTimestamp(%d) = %q, want %q", input, got, want)
		}
	}
}

func TestBuildBurnedMediaPlaylist(t *testing.T) {
	segments := []subtitleSegment{
		{SeqNum: 5, Duration: 2.0, StartMS: 10000, EndMS: 12000},
		{SeqNum: 6, Duration: 1.5, StartMS: 12000, EndMS: 13500, Discontinuity: true},
	}
	playlist := buildBurnedMediaPlaylist(segments)
	for _, want := range []string{
		"#EXTM3U",
		"#EXT-X-TARGETDURATION:2",
		"#EXT-X-MEDIA-SEQUENCE:5",
		"#EXTINF:2.000,\nburned/5.ts",
		"#EXT-X-DISCONTINUITY",
		"#EXTINF:1.500,\nburned/6.ts",
	} {
		if !strings.Contains(playlist, want) {
			t.Fatalf("burned playlist missing %q:\n%s", want, playlist)
		}
	}
}

func TestBurnInArgsPreserveTimelineAndStyle(t *testing.T) {
	cfg := normalizeBurnInConfig(config.HLSBurnInConfig{
		Enabled:      true,
		Preset:       "fast",
		CRF:          20,
		AudioBitrate: "96k",
		ForceStyle:   "FontName=DejaVu Sans,FontSize=20",
	})
	args := burnInArgs(cfg, "mpegts", "/tmp/liveforge burn/subs.srt")
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-f mpegts -i pipe:0",
		"-map 0:v:0 -map 0:a:0?",
		"-copyts",
		"-preset fast",
		"-crf 20",
		"-b:a 96k",
		"-fps_mode passthrough",
		"-f mpegts pipe:1",
		"subtitles='/tmp/liveforge burn/subs.srt'",
		":force_style='FontName=DejaVu Sans,FontSize=20'",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("burn-in args missing %q:\n%s", want, joined)
		}
	}
	noSubs := strings.Join(burnInArgs(cfg, "mp4", ""), " ")
	if strings.Contains(noSubs, "-vf") {
		t.Fatalf("burn-in args without cues should omit the subtitle filter:\n%s", noSubs)
	}
}

func TestBurnInFingerprintTracksCuesAndEncoder(t *testing.T) {
	source := burnInSegment{seq: 1, startMS: 0, endMS: 2000, format: "mpegts"}
	cfg := normalizeBurnInConfig(config.HLSBurnInConfig{Enabled: true})
	first := burnInFingerprint(source, []SubtitleCue{{StartMS: 0, EndMS: 1000, Text: "a"}}, cfg)
	if again := burnInFingerprint(source, []SubtitleCue{{StartMS: 0, EndMS: 1000, Text: "a"}}, cfg); again != first {
		t.Fatalf("fingerprint is not stable: %d vs %d", first, again)
	}
	if changed := burnInFingerprint(source, []SubtitleCue{{StartMS: 0, EndMS: 1000, Text: "b"}}, cfg); changed == first {
		t.Fatal("fingerprint ignored the cue text")
	}
	other := cfg
	other.CRF = 18
	if changed := burnInFingerprint(source, []SubtitleCue{{StartMS: 0, EndMS: 1000, Text: "a"}}, other); changed == first {
		t.Fatal("fingerprint ignored the encoder settings")
	}
}

func TestRenderBurnedSegmentPassesThroughWithoutCues(t *testing.T) {
	m := NewModule()
	var calls atomic.Int64
	m.burnExec = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		calls.Add(1)
		return exec.CommandContext(ctx, "cat")
	}
	cfg := normalizeBurnInConfig(config.HLSBurnInConfig{Enabled: true, Timeout: 5 * time.Second})
	source := burnInSegment{seq: 3, startMS: 0, endMS: 2000, format: "mpegts", data: burnInTestSegment()}

	data, err := m.renderBurnedSegment(context.Background(), "live/test", 1, source, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, source.data) {
		t.Fatal("pass-through segment does not match the source bytes")
	}
	if calls.Load() != 0 {
		t.Fatalf("ffmpeg ran %d times for a cue-less pass-through segment", calls.Load())
	}
}

func TestRenderBurnedSegmentCoalescesAndCaches(t *testing.T) {
	m := NewModule()
	var calls atomic.Int64
	m.burnExec = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		calls.Add(1)
		return exec.CommandContext(ctx, "sh", "-c", "sleep 0.15; cat")
	}
	cfg := normalizeBurnInConfig(config.HLSBurnInConfig{Enabled: true, Timeout: 5 * time.Second})
	source := burnInSegment{seq: 4, startMS: 0, endMS: 2000, format: "mpegts", data: burnInTestSegment()}
	cues := []SubtitleCue{{StartMS: 500, EndMS: 1500, Text: "hello"}}

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			data, err := m.renderBurnedSegment(context.Background(), "live/test", 1, source, cues, cfg)
			if err != nil {
				t.Errorf("render: %v", err)
				return
			}
			if !bytes.Equal(data, source.data) {
				t.Error("stub render did not echo the source segment")
			}
		}()
	}
	wg.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("concurrent renders invoked ffmpeg %d times, want 1", got)
	}

	if _, err := m.renderBurnedSegment(context.Background(), "live/test", 1, source, cues, cfg); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("cached render invoked ffmpeg again (%d calls)", got)
	}

	updated := []SubtitleCue{{StartMS: 500, EndMS: 1500, Text: "hello"}, {StartMS: 1600, EndMS: 2000, Text: "again"}}
	if _, err := m.renderBurnedSegment(context.Background(), "live/test", 1, source, updated, cfg); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("changed cues did not invalidate the cache (%d calls)", got)
	}
}

func TestRenderBurnedSegmentTimeout(t *testing.T) {
	m := NewModule()
	m.burnExec = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", "sleep 2; cat")
	}
	cfg := normalizeBurnInConfig(config.HLSBurnInConfig{Enabled: true, Timeout: 100 * time.Millisecond})
	source := burnInSegment{seq: 5, startMS: 0, endMS: 2000, format: "mpegts", data: burnInTestSegment()}
	if _, err := m.renderBurnedSegment(context.Background(), "live/test", 1, source, []SubtitleCue{{StartMS: 0, EndMS: 500, Text: "x"}}, cfg); err == nil {
		t.Fatal("timed-out render unexpectedly succeeded")
	}
}

func TestBurnInNeedsEncode(t *testing.T) {
	cases := []struct {
		name   string
		info   avframe.MediaInfo
		format string
		want   bool
	}{
		{"h264 ts", avframe.MediaInfo{VideoCodec: avframe.CodecH264}, "mpegts", false},
		{"h264 aac ts", avframe.MediaInfo{VideoCodec: avframe.CodecH264, AudioCodec: avframe.CodecAAC}, "mpegts", false},
		{"h264 opus ts", avframe.MediaInfo{VideoCodec: avframe.CodecH264, AudioCodec: avframe.CodecOpus}, "mpegts", true},
		{"h265 ts", avframe.MediaInfo{VideoCodec: avframe.CodecH265}, "mpegts", true},
		{"h264 fmp4", avframe.MediaInfo{VideoCodec: avframe.CodecH264}, "mp4", true},
	}
	for _, tc := range cases {
		if got := burnInNeedsEncode(tc.info, tc.format); got != tc.want {
			t.Errorf("%s: burnInNeedsEncode() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestBurnInWithRealFFmpeg(t *testing.T) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	inputPath := filepath.Join(t.TempDir(), "input.ts")
	generate := exec.Command(ffmpegPath,
		"-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc=duration=2:size=320x240:rate=15",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2:sample_rate=44100",
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-f", "mpegts", inputPath,
	)
	if out, genErr := generate.CombinedOutput(); genErr != nil {
		t.Fatalf("generate test segment: %v: %s", genErr, out)
	}
	input, err := os.ReadFile(inputPath)
	if err != nil {
		t.Fatal(err)
	}

	m := NewModule()
	cfg := normalizeBurnInConfig(config.HLSBurnInConfig{Enabled: true, Workers: 1, Timeout: 30 * time.Second})
	source := burnInSegment{seq: 1, startMS: 0, endMS: 2000, format: "mpegts", data: input, mustEncode: true}
	// Cover the whole segment so the cue matches whatever start offset the
	// encoder introduced.
	cues := []SubtitleCue{{StartMS: 0, EndMS: 600000, Text: "burned subtitle"}}
	data, err := m.runBurn(context.Background(), cfg, source, cues)
	if err != nil {
		t.Fatal(err)
	}
	if !looksLikeMPEGTS(data) {
		t.Fatal("burned output is not MPEG-TS")
	}
	if bytes.Equal(data, input) {
		t.Fatal("burned output is identical to the input segment")
	}
	plain, err := m.runBurn(context.Background(), cfg, source, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(data, plain) {
		t.Fatal("burning cues did not change the re-encoded segment")
	}

	probePath, probeErr := exec.LookPath("ffprobe")
	if probeErr != nil {
		return
	}
	outputPath := filepath.Join(t.TempDir(), "burned.ts")
	if err := os.WriteFile(outputPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	inputStart := firstVideoPTS(t, probePath, inputPath)
	outputStart := firstVideoPTS(t, probePath, outputPath)
	if diff := inputStart - outputStart; diff > 0.05 || diff < -0.05 {
		t.Fatalf("burned segment shifted the media timeline: input %.3fs, output %.3fs", inputStart, outputStart)
	}
}

func firstVideoPTS(t *testing.T, ffprobePath, mediaPath string) float64 {
	t.Helper()
	cmd := exec.Command(ffprobePath,
		"-v", "error",
		"-select_streams", "v:0",
		"-show_entries", "packet=pts_time",
		"-of", "csv=p=0",
		"-read_intervals", "%+#1",
		mediaPath,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe %s: %v: %s", mediaPath, err, out)
	}
	line := strings.TrimSpace(strings.Split(strings.TrimSpace(string(out)), "\n")[0])
	value := strings.Trim(strings.Split(line, ",")[0], " ,\t")
	pts, err := strconv.ParseFloat(value, 64)
	if err != nil {
		t.Fatalf("parse first PTS %q: %v", value, err)
	}
	return pts
}

func TestBurnedRenditionHandlers(t *testing.T) {
	cfg := &config.Config{}
	cfg.HTTP.Subtitles = config.HLSSubtitleConfig{
		Enabled:           true,
		MaxCues:           8,
		MaxTextBytes:      32,
		MaxCuesPerRequest: 4,
		BurnIn:            config.HLSBurnInConfig{Enabled: true, Timeout: 5 * time.Second},
	}
	server := core.NewServer(cfg)
	stream, err := server.StreamHub().GetOrCreate("live/test")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.SetPublisher(&muxerWorkerPublisher{info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264}}); err != nil {
		t.Fatal(err)
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x01, 0x42}))

	m := NewModule()
	m.server = server
	var calls atomic.Int64
	m.burnExec = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		calls.Add(1)
		return exec.CommandContext(ctx, "cat")
	}
	snapshot := stream.StartupSnapshot()
	manager := NewHLSManager("live/test", "/live/test", 2, 5)
	manager.streamInstanceID = snapshot.StreamInstanceID
	manager.publisherGeneration = snapshot.Generation
	manager.publisherID = snapshot.PublisherID
	manager.segments = []*HLSSegment{{
		SeqNum:   0,
		Duration: 2,
		StartDTS: 0,
		EndDTS:   2000,
		Data:     burnInTestSegment(),
	}}
	m.hlsManagers["live/test"] = manager

	playlist := httptest.NewRecorder()
	m.serveBurnedPlaylist(playlist, httptest.NewRequest(http.MethodGet, "/live/test/burned.m3u8", nil), "live/test")
	if playlist.Code != http.StatusOK || !strings.Contains(playlist.Body.String(), "burned/0.ts") {
		t.Fatalf("burned playlist status = %d, body = %s", playlist.Code, playlist.Body.String())
	}

	master := httptest.NewRecorder()
	m.serveHLSMaster(master, httptest.NewRequest(http.MethodGet, "/live/test/master.m3u8", nil), "live/test")
	if !strings.Contains(master.Body.String(), "burned.m3u8") {
		t.Fatalf("master playlist does not advertise the burned variant:\n%s", master.Body.String())
	}

	passThrough := httptest.NewRecorder()
	m.serveBurnedSegment(passThrough, httptest.NewRequest(http.MethodGet, "/live/test/burned/0.ts", nil), "live/test", 0)
	if passThrough.Code != http.StatusOK || !bytes.Equal(passThrough.Body.Bytes(), manager.segments[0].Data) {
		t.Fatalf("pass-through status = %d, bytes = %d", passThrough.Code, passThrough.Body.Len())
	}
	if calls.Load() != 0 {
		t.Fatalf("cue-less segment invoked ffmpeg %d times", calls.Load())
	}

	m.subtitles.add("live/test", []SubtitleCue{{StartMS: 500, EndMS: 1500, Text: "hello"}}, 8)
	rendered := httptest.NewRecorder()
	m.serveBurnedSegment(rendered, httptest.NewRequest(http.MethodGet, "/live/test/burned/0.ts", nil), "live/test", 0)
	if rendered.Code != http.StatusOK || !bytes.Equal(rendered.Body.Bytes(), manager.segments[0].Data) {
		t.Fatalf("rendered status = %d, bytes = %d", rendered.Code, rendered.Body.Len())
	}
	if calls.Load() != 1 {
		t.Fatalf("cued segment invoked ffmpeg %d times, want 1", calls.Load())
	}
}

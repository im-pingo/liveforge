package capture

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/im-pingo/liveforge/pkg/muxer/fmp4"
	"github.com/im-pingo/liveforge/pkg/muxer/ts"
)

// fakeDVR is a registered module that implements core.DVRClipSource.
type fakeDVR struct {
	mu       sync.Mutex
	segments map[string][]core.DVRClipSegment
}

func (f *fakeDVR) Name() string                   { return "dvr" }
func (f *fakeDVR) Init(*core.Server) error        { return nil }
func (f *fakeDVR) Hooks() []core.HookRegistration { return nil }
func (f *fakeDVR) Close() error                   { return nil }

func (f *fakeDVR) DVRClipSegments(streamKey string) ([]core.DVRClipSegment, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	segments, ok := f.segments[streamKey]
	if !ok {
		return nil, false
	}
	out := make([]core.DVRClipSegment, len(segments))
	copy(out, segments)
	return out, true
}

// plainDVR is a module named "dvr" that does not implement core.DVRClipSource.
type plainDVR struct{}

func (plainDVR) Name() string                   { return "dvr" }
func (plainDVR) Init(*core.Server) error        { return nil }
func (plainDVR) Hooks() []core.HookRegistration { return nil }
func (plainDVR) Close() error                   { return nil }

type parsedClip struct {
	video []*avframe.AVFrame
	audio []*avframe.AVFrame
}

func parseClipFrames(t *testing.T, data []byte) parsedClip {
	t.Helper()
	moof := bytes.Index(data, []byte("moof"))
	if moof < 4 {
		t.Fatalf("clip has no moof box: %d bytes", len(data))
	}
	demuxer, err := fmp4.NewDemuxer(data[:moof-4])
	if err != nil {
		t.Fatalf("parse clip init segment: %v", err)
	}
	frames, err := demuxer.Parse(data[moof-4:])
	if err != nil {
		t.Fatalf("parse clip media segments: %v", err)
	}
	var out parsedClip
	for _, frame := range frames {
		switch {
		case frame.MediaType.IsVideo():
			out.video = append(out.video, frame)
		case frame.MediaType.IsAudio():
			out.audio = append(out.audio, frame)
		}
	}
	sort.SliceStable(out.video, func(i, j int) bool { return out.video[i].DTS < out.video[j].DTS })
	sort.SliceStable(out.audio, func(i, j int) bool { return out.audio[i].DTS < out.audio[j].DTS })
	return out
}

func readClipFrames(t *testing.T, module *Module, id string) parsedClip {
	t.Helper()
	file, _, ok := module.store.open(context.Background(), id)
	if !ok {
		t.Fatal("clip content is unavailable")
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		t.Fatal(err)
	}
	return parseClipFrames(t, data)
}

func series(start, step int64, count int) []int64 {
	out := make([]int64, count)
	for i := range out {
		out[i] = start + int64(i)*step
	}
	return out
}

func concatSeries(parts ...[]int64) []int64 {
	var out []int64
	for _, part := range parts {
		out = append(out, part...)
	}
	return out
}

func assertFrameDTS(t *testing.T, label string, frames []*avframe.AVFrame, want []int64) {
	t.Helper()
	got := make([]int64, len(frames))
	for i, frame := range frames {
		got[i] = frame.DTS
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s DTS = %v, want %v", label, got, want)
	}
}

func postClip(t *testing.T, module *Module, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/captures/clips/"+key, strings.NewReader(body))
	request.SetPathValue("stream_key", key)
	recorder := httptest.NewRecorder()
	module.handleCreateClip(recorder, request)
	return recorder
}

func acceptClip(t *testing.T, module *Module, key, body string) Artifact {
	t.Helper()
	recorder := postClip(t, module, key, body)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var accepted Artifact
	if err := json.Unmarshal(recorder.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}
	return accepted
}

// writeTestGOP writes count video frames starting at baseDTS in 40 ms steps
// (the first frame is a keyframe) and one audio frame every other video frame.
func writeTestGOP(stream *core.Stream, baseDTS int64, count int) {
	for i := 0; i < count; i++ {
		dts := baseDTS + int64(i)*40
		frameType := avframe.FrameTypeInterframe
		payload := testInterPayload()
		if i == 0 {
			frameType = avframe.FrameTypeKeyframe
			payload = testIDRPayload()
		}
		stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264,
			frameType, dts, dts, payload))
		if i%2 == 0 {
			stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC,
				avframe.FrameTypeInterframe, dts, dts, []byte{0x21, 0x10, 0x04}))
		}
	}
}

// writeTSSegment renders a DVR-style MPEG-TS segment: 25 video frames starting
// at startDTS plus audio every other frame, so the last frame sits at
// startDTS+960ms.
func writeTSSegment(t *testing.T, path string, startDTS int64) {
	t.Helper()
	muxer := ts.NewMuxer(avframe.CodecH264, avframe.CodecAAC, testAVCConfig(), []byte{0x12, 0x10})
	var buf bytes.Buffer
	for i := 0; i < 25; i++ {
		dts := startDTS + int64(i)*40
		frameType := avframe.FrameTypeInterframe
		payload := testInterPayload()
		if i == 0 {
			frameType = avframe.FrameTypeKeyframe
			payload = testIDRPayload()
		}
		buf.Write(muxer.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264,
			frameType, dts, dts, payload)))
		if i%2 == 0 {
			buf.Write(muxer.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecAAC,
				avframe.FrameTypeInterframe, dts, dts, []byte{0x21, 0x10, 0x04})))
		}
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// installDVRSegments writes three 960 ms TS segments at DTS 0, 1000 and 2000
// (one second apart on the wall clock) and registers a fake DVR module that
// serves them for live/rewind.
func installDVRSegments(t *testing.T, server *core.Server) {
	t.Helper()
	dir := t.TempDir()
	t0 := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	segments := make([]core.DVRClipSegment, 0, 3)
	for i := 0; i < 3; i++ {
		path := filepath.Join(dir, "seg_"+string(rune('0'+i))+".ts")
		startDTS := int64(i) * 1000
		writeTSSegment(t, path, startDTS)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		segments = append(segments, core.DVRClipSegment{
			SeqNum:     i + 1,
			StartTime:  t0.Add(time.Duration(i) * time.Second),
			StartDTS:   startDTS,
			DurationMS: 960,
			Size:       info.Size(),
			Path:       path,
		})
	}
	dvr := &fakeDVR{segments: map[string][]core.DVRClipSegment{"live/rewind": segments}}
	server.RegisterModule(dvr)
}

func TestHandleCreateClipRewindFromDVRSegments(t *testing.T) {
	module, server, _ := newCaptureTest(t, nil)
	installDVRSegments(t, server)

	accepted := acceptClip(t, module, "live/rewind", `{"from":500,"to":1500}`)
	ready := waitForArtifact(t, module, accepted.ID, 5*time.Second)
	if ready.State != StateReady {
		t.Fatalf("artifact = %+v", ready)
	}
	if ready.Truncated {
		t.Fatal("clip reported truncated for a fully retained range")
	}
	if ready.DurationMS != 1480 {
		t.Fatalf("duration = %d ms, want 1480", ready.DurationMS)
	}
	frames := readClipFrames(t, module, accepted.ID)
	if len(frames.video) == 0 || !frames.video[0].FrameType.IsKeyframe() {
		t.Fatal("clip does not start on a video keyframe")
	}
	// Pre-roll includes the keyframe at DTS 0 although the range starts at 500;
	// the second segment contributes frames 1000..1480.
	assertFrameDTS(t, "video", frames.video, concatSeries(series(0, 40, 25), series(1000, 40, 13)))
	assertFrameDTS(t, "audio", frames.audio, concatSeries(series(0, 80, 13), series(1000, 80, 7)))
}

func TestHandleCreateClipRewindWallClock(t *testing.T) {
	module, server, _ := newCaptureTest(t, nil)
	installDVRSegments(t, server)

	accepted := acceptClip(t, module, "live/rewind",
		`{"from":"2026-12-24T00:00:01.2Z","to":"2026-12-24T00:00:02.4Z"}`)
	ready := waitForArtifact(t, module, accepted.ID, 5*time.Second)
	if ready.State != StateReady {
		t.Fatalf("artifact = %+v", ready)
	}
	if ready.Truncated {
		t.Fatal("clip reported truncated for a fully retained range")
	}
	if ready.DurationMS != 1360 {
		t.Fatalf("duration = %d ms, want 1360", ready.DurationMS)
	}
	frames := readClipFrames(t, module, accepted.ID)
	if len(frames.video) == 0 || !frames.video[0].FrameType.IsKeyframe() {
		t.Fatal("clip does not start on a video keyframe")
	}
	if frames.video[0].DTS != 0 {
		t.Fatalf("first video DTS = %d, want normalized 0", frames.video[0].DTS)
	}
	// The published clip timeline starts at zero relative to the keyframe at
	// 1000: 25 video frames from 0 to 960, then 10 from 1000 to 1360.
	assertFrameDTS(t, "video", frames.video, concatSeries(series(0, 40, 25), series(1000, 40, 10)))
	assertFrameDTS(t, "audio", frames.audio, concatSeries(series(0, 80, 13), series(1000, 80, 5)))
}

func TestHandleCreateClipRewindTruncatedRange(t *testing.T) {
	module, server, _ := newCaptureTest(t, nil)
	installDVRSegments(t, server)

	t.Run("starts before retention", func(t *testing.T) {
		accepted := acceptClip(t, module, "live/rewind",
			`{"from":"2026-12-23T23:59:55Z","to":"2026-12-24T00:00:00.5Z"}`)
		ready := waitForArtifact(t, module, accepted.ID, 5*time.Second)
		if ready.State != StateReady {
			t.Fatalf("artifact = %+v", ready)
		}
		if !ready.Truncated {
			t.Fatal("clip should report truncated when the range starts before retention")
		}
		if ready.DurationMS != 480 {
			t.Fatalf("duration = %d ms, want 480", ready.DurationMS)
		}
		frames := readClipFrames(t, module, accepted.ID)
		assertFrameDTS(t, "video", frames.video, series(0, 40, 13))
		assertFrameDTS(t, "audio", frames.audio, series(0, 80, 7))
	})

	t.Run("ends after retention", func(t *testing.T) {
		accepted := acceptClip(t, module, "live/rewind", `{"from":1500,"to":3500}`)
		ready := waitForArtifact(t, module, accepted.ID, 5*time.Second)
		if ready.State != StateReady {
			t.Fatalf("artifact = %+v", ready)
		}
		if !ready.Truncated {
			t.Fatal("clip should report truncated when the range ends after retention")
		}
		if ready.DurationMS != 1960 {
			t.Fatalf("duration = %d ms, want 1960", ready.DurationMS)
		}
		frames := readClipFrames(t, module, accepted.ID)
		if len(frames.video) == 0 || !frames.video[0].FrameType.IsKeyframe() {
			t.Fatal("clip does not start on a video keyframe")
		}
		// Pre-roll starts at keyframe 1000 and keeps the last retained frame at
		// 2960; the published timeline is normalized to start at zero.
		assertFrameDTS(t, "video", frames.video, concatSeries(series(0, 40, 25), series(1000, 40, 25)))
		assertFrameDTS(t, "audio", frames.audio, concatSeries(series(0, 80, 13), series(1000, 80, 13)))
	})
}

func TestHandleCreateClipRewindFromWithDurationSeconds(t *testing.T) {
	module, server, _ := newCaptureTest(t, nil)
	installDVRSegments(t, server)

	accepted := acceptClip(t, module, "live/rewind", `{"from":500,"duration_seconds":2}`)
	ready := waitForArtifact(t, module, accepted.ID, 5*time.Second)
	if ready.State != StateReady {
		t.Fatalf("artifact = %+v", ready)
	}
	if ready.Truncated {
		t.Fatal("clip reported truncated for a fully retained range")
	}
	if ready.DurationMS != 2480 {
		t.Fatalf("duration = %d ms, want 2480", ready.DurationMS)
	}
	frames := readClipFrames(t, module, accepted.ID)
	assertFrameDTS(t, "video", frames.video, concatSeries(series(0, 40, 25), series(1000, 40, 25), series(2000, 40, 13)))
	assertFrameDTS(t, "audio", frames.audio, concatSeries(series(0, 80, 13), series(1000, 80, 13), series(2000, 80, 7)))
}

func TestHandleCreateClipRejectsInvalidRange(t *testing.T) {
	module, server, _ := newCaptureTest(t, nil)
	installDVRSegments(t, server)

	for _, body := range []string{
		`{"to":1000}`,
		`{"duration_seconds":1,"to":1000}`,
		`{"from":500,"to":"2026-12-24T00:00:01Z"}`,
		`{"from":2000,"to":1000}`,
		`{"from":1000,"to":1000}`,
		`{"from":0,"to":99999}`,
		`{"from":1000,"to":2000,"duration_seconds":1}`,
		`{"from":-1}`,
		`{"from":100.5}`,
		`{"from":true}`,
		`{"from":"not-a-time"}`,
		`{"from":500,"duration_seconds":0.5}`,
		`{"from":500,"duration_seconds":30}`,
		`not json`,
	} {
		recorder := postClip(t, module, "live/rewind", body)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("body %q: status = %d, body = %s, want 400", body, recorder.Code, recorder.Body.String())
		}
	}
}

func TestHandleCreateClipRewindUnavailable(t *testing.T) {
	t.Run("dvr module is absent", func(t *testing.T) {
		module, _, _ := newCaptureTest(t, nil)
		recorder := postClip(t, module, "live/rewind", `{"from":500,"to":1500}`)
		if recorder.Code != http.StatusConflict {
			t.Fatalf("status = %d, body = %s, want 409", recorder.Code, recorder.Body.String())
		}
	})

	t.Run("dvr module has no clip source", func(t *testing.T) {
		module, server, _ := newCaptureTest(t, nil)
		server.RegisterModule(plainDVR{})
		recorder := postClip(t, module, "live/rewind", `{"from":500,"to":1500}`)
		if recorder.Code != http.StatusConflict {
			t.Fatalf("status = %d, body = %s, want 409", recorder.Code, recorder.Body.String())
		}
	})

	t.Run("stream has no retained segments", func(t *testing.T) {
		module, server, _ := newCaptureTest(t, nil)
		installDVRSegments(t, server)
		recorder := postClip(t, module, "live/missing", `{"from":500,"to":1500}`)
		if recorder.Code != http.StatusUnprocessableEntity {
			t.Fatalf("status = %d, body = %s, want 422", recorder.Code, recorder.Body.String())
		}
	})

	t.Run("range is outside retention", func(t *testing.T) {
		module, server, _ := newCaptureTest(t, nil)
		installDVRSegments(t, server)
		recorder := postClip(t, module, "live/rewind", `{"from":5000,"to":6000}`)
		if recorder.Code != http.StatusUnprocessableEntity {
			t.Fatalf("status = %d, body = %s, want 422", recorder.Code, recorder.Body.String())
		}
	})
}

func TestResolveRewindRange(t *testing.T) {
	t0 := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	segments := []core.DVRClipSegment{
		{SeqNum: 2, StartTime: t0.Add(time.Second), StartDTS: 1000, DurationMS: 960, Path: "b.ts"},
		{SeqNum: 1, StartTime: t0, StartDTS: 0, DurationMS: 960, Path: "a.ts"},
		{SeqNum: 3, StartTime: t0.Add(2 * time.Second), StartDTS: 2000, DurationMS: 960, Path: "c.ts"},
		{SeqNum: 4, StartTime: t0.Add(3 * time.Second), StartDTS: -1, DurationMS: 960, Path: "bad.ts"},
		{SeqNum: 5, StartTime: t0.Add(4 * time.Second), StartDTS: 3000, DurationMS: 960, Path: ""},
	}
	t.Run("sorts unsorted segments and shares the end boundary", func(t *testing.T) {
		plan, err := resolveRewindRange(segments, clipRange{
			from: clipPoint{dts: 500},
			to:   clipPoint{dts: 1500},
		})
		if err != nil {
			t.Fatal(err)
		}
		if plan.fromDTS != 500 || plan.truncated {
			t.Fatalf("plan = %+v", plan)
		}
		if len(plan.segments) != 2 || plan.segments[0].path != "a.ts" || plan.segments[1].path != "b.ts" {
			t.Fatalf("segments = %+v", plan.segments)
		}
		for i, seg := range plan.segments {
			if seg.endDTS != 1500 {
				t.Fatalf("segment %d endDTS = %d, want shared bound 1500", i, seg.endDTS)
			}
		}
	})
	t.Run("truncates at the retained end and keeps the last frame", func(t *testing.T) {
		plan, err := resolveRewindRange(segments, clipRange{
			from: clipPoint{dts: 0},
			to:   clipPoint{dts: 3500},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !plan.truncated || len(plan.segments) != 3 {
			t.Fatalf("plan = %+v", plan)
		}
		if plan.segments[0].endDTS != 3500 || plan.segments[2].endDTS != 2961 {
			t.Fatalf("end bounds = %d, %d", plan.segments[0].endDTS, plan.segments[2].endDTS)
		}
	})
	t.Run("range in a gap is reported as truncated", func(t *testing.T) {
		plan, err := resolveRewindRange([]core.DVRClipSegment{
			{SeqNum: 1, StartTime: t0, StartDTS: 0, DurationMS: 960, Path: "a.ts"},
			{SeqNum: 2, StartTime: t0.Add(2 * time.Second), StartDTS: 2000, DurationMS: 960, Path: "b.ts"},
		}, clipRange{from: clipPoint{dts: 1200}, to: clipPoint{dts: 2500}})
		if err != nil {
			t.Fatal(err)
		}
		if !plan.truncated || plan.fromDTS != 2000 || len(plan.segments) != 1 {
			t.Fatalf("plan = %+v", plan)
		}
	})
	t.Run("range entirely inside a gap is unavailable", func(t *testing.T) {
		_, err := resolveRewindRange([]core.DVRClipSegment{
			{SeqNum: 1, StartTime: t0, StartDTS: 0, DurationMS: 960, Path: "a.ts"},
			{SeqNum: 2, StartTime: t0.Add(2 * time.Second), StartDTS: 2000, DurationMS: 960, Path: "b.ts"},
		}, clipRange{from: clipPoint{dts: 1200}, to: clipPoint{dts: 1800}})
		if !errors.Is(err, errClipRangeUnavailable) {
			t.Fatalf("err = %v, want errClipRangeUnavailable", err)
		}
	})
	t.Run("no retained data", func(t *testing.T) {
		if _, err := resolveRewindRange(nil, clipRange{from: clipPoint{dts: 0}, to: clipPoint{dts: 1000}}); !errors.Is(err, errClipRangeUnavailable) {
			t.Fatalf("err = %v, want errClipRangeUnavailable", err)
		}
	})
}

func TestClipPointSubSaturates(t *testing.T) {
	if got := (clipPoint{dts: math.MaxInt64}).sub(clipPoint{dts: 0}); got != time.Duration(math.MaxInt64) {
		t.Fatalf("forward overflow = %d", got)
	}
	if got := (clipPoint{dts: 0}).sub(clipPoint{dts: math.MaxInt64}); got != time.Duration(math.MinInt64) {
		t.Fatalf("backward overflow = %d", got)
	}
	if got := (clipPoint{dts: 1500}).sub(clipPoint{dts: 500}); got != time.Second {
		t.Fatalf("sub = %s", got)
	}
}

func TestClipRangeOverflowRejectedOverHTTP(t *testing.T) {
	module, _, _ := newCaptureTest(t, nil)
	recorder := postClip(t, module, "live/rewind", `{"from":0,"to":9223372036854775807}`)
	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "must not exceed") {
		t.Fatalf("status = %d body = %s", recorder.Code, recorder.Body.String())
	}
}

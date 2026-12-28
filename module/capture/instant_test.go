package capture

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

// TestHandleSnapshotUsesCachedKeyframe verifies that a snapshot decodes the
// newest GOP-cache keyframe immediately instead of waiting for the next
// keyframe. With a 150 ms snapshot timeout the old wait path returns 504.
func TestHandleSnapshotUsesCachedKeyframe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the snapshot test uses a POSIX shell stub")
	}
	module, _, stream := newCaptureTest(t, func(cfg *config.CaptureConfig) {
		cfg.SnapshotTimeout = 150 * time.Millisecond
	})
	module.command = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "/bin/sh", "-c", `cat >/dev/null; printf '\377\330\377\340fake\377\331'`)
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264,
		avframe.FrameTypeKeyframe, 40, 40, testIDRPayload()))
	// A newer interframe must not hide the cached keyframe.
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264,
		avframe.FrameTypeInterframe, 80, 80, testInterPayload()))

	request := httptest.NewRequest(http.MethodPost, "/api/v1/captures/snapshot/live/test", nil)
	request.SetPathValue("stream_key", "live/test")
	recorder := httptest.NewRecorder()
	module.handleSnapshot(recorder, request)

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
}

// TestHandleCreateClipIncludesPreRoll verifies that a live clip starts on the
// newest cached keyframe (the GOP cache pre-roll) and then runs for the
// requested duration from the live edge of the pre-roll.
func TestHandleCreateClipIncludesPreRoll(t *testing.T) {
	module, _, stream := newCaptureTest(t, nil)
	writeTestGOP(stream, 0, 25)

	accepted := acceptClip(t, module, "live/test", `{"duration_seconds":1}`)
	// The temp file appears after the worker has taken the startup snapshot,
	// so writing the live frames below cannot change the pre-roll it seeds.
	waitForTempFile(t, module, accepted.ID, 2*time.Second)

	writeTestGOP(stream, 1000, 25)
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264,
		avframe.FrameTypeKeyframe, 2000, 2000, testIDRPayload()))

	ready := waitForArtifact(t, module, accepted.ID, 5*time.Second)
	if ready.State != StateReady {
		t.Fatalf("artifact = %+v", ready)
	}
	if ready.Truncated {
		t.Fatal("clip reported truncated unexpectedly")
	}
	if ready.DurationMS != 1960 {
		t.Fatalf("duration = %d ms, want 1960", ready.DurationMS)
	}
	frames := readClipFrames(t, module, accepted.ID)
	if len(frames.video) == 0 || !frames.video[0].FrameType.IsKeyframe() {
		t.Fatal("clip does not start on a video keyframe")
	}
	assertFrameDTS(t, "video", frames.video, concatSeries(series(0, 40, 25), series(1000, 40, 25)))
	assertFrameDTS(t, "audio", frames.audio, concatSeries(series(0, 80, 13), series(1000, 80, 13)))
}

func waitForTempFile(t *testing.T, module *Module, id string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	path := module.store.tempPath(id)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("clip worker did not start within %s", timeout)
}

package capture

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func TestRewindClipServiceFromDVRSegments(t *testing.T) {
	module, server, _ := newCaptureTest(t, nil)
	installDVRSegments(t, server)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	artifact, err := module.RewindClip(ctx, "live/rewind", 500, 1500)
	if err != nil {
		t.Fatalf("RewindClip error = %v", err)
	}
	if artifact.State != string(StateReady) || artifact.Kind != string(KindClip) || artifact.StreamKey != "live/rewind" {
		t.Fatalf("artifact = %+v", artifact)
	}
	if artifact.DurationMS != 1480 || artifact.SizeBytes == 0 || artifact.ContentPath != apiPrefix+"/"+artifact.ID+"/content" {
		t.Fatalf("artifact = %+v", artifact)
	}
	frames := readClipFrames(t, module, artifact.ID)
	assertFrameDTS(t, "video", frames.video, concatSeries(series(0, 40, 25), series(1000, 40, 13)))
}

func TestRewindClipServiceValidation(t *testing.T) {
	module, server, _ := newCaptureTest(t, nil)
	installDVRSegments(t, server)
	ctx := context.Background()

	if _, err := module.RewindClip(ctx, "live/rewind", -1, 100); err == nil || !strings.Contains(err.Error(), "non-negative increasing") {
		t.Fatalf("negative from error = %v", err)
	}
	if _, err := module.RewindClip(ctx, "live/rewind", 1000, 1000); err == nil || !strings.Contains(err.Error(), "non-negative increasing") {
		t.Fatalf("empty range error = %v", err)
	}
	if _, err := module.RewindClip(ctx, "live/rewind", 0, 20000); err == nil || !strings.Contains(err.Error(), "must not exceed") {
		t.Fatalf("oversized range error = %v", err)
	}
	// A span whose millisecond count overflows a time.Duration is still
	// rejected as oversized.
	if _, err := module.RewindClip(ctx, "live/rewind", 0, math.MaxInt64); err == nil || !strings.Contains(err.Error(), "must not exceed") {
		t.Fatalf("overflowing range error = %v", err)
	}
	if _, err := module.RewindClip(ctx, "live/rewind", 5000, 6000); !errors.Is(err, core.ErrRewindUnavailable) {
		t.Fatalf("range outside retention error = %v, want ErrRewindUnavailable", err)
	}
	if got := len(module.store.list(100)); got != 0 {
		t.Fatalf("rejected requests should not leave artifacts: %d", got)
	}
}

func TestRewindClipServiceDisabledAndPattern(t *testing.T) {
	disabled, _, _ := newCaptureTest(t, func(c *config.CaptureConfig) { c.Enabled = false })
	if _, err := disabled.RewindClip(context.Background(), "live/rewind", 0, 1000); !errors.Is(err, errDisabled) {
		t.Fatalf("disabled error = %v", err)
	}

	scoped, server, _ := newCaptureTest(t, func(c *config.CaptureConfig) { c.StreamPattern = "live/*" })
	installDVRSegments(t, server)
	_, err := scoped.RewindClip(context.Background(), "other/rewind", 0, 1000)
	if err == nil || !strings.Contains(err.Error(), "not enabled for capture") {
		t.Fatalf("pattern error = %v", err)
	}
	if errors.Is(err, core.ErrRewindUnavailable) {
		t.Fatal("a pattern refusal must not be reported as an unavailable range")
	}
}

func TestRewindClipServiceWithoutDVR(t *testing.T) {
	module, _, _ := newCaptureTest(t, nil)
	if _, err := module.RewindClip(context.Background(), "live/rewind", 0, 1000); !errors.Is(err, core.ErrRewindUnavailable) {
		t.Fatalf("missing dvr module error = %v, want ErrRewindUnavailable", err)
	}

	withPlain, server, _ := newCaptureTest(t, nil)
	server.RegisterModule(plainDVR{})
	if _, err := withPlain.RewindClip(context.Background(), "live/rewind", 0, 1000); !errors.Is(err, core.ErrRewindUnavailable) {
		t.Fatalf("dvr without clip source error = %v, want ErrRewindUnavailable", err)
	}
}

func TestWaitClipReportsTerminalStates(t *testing.T) {
	module, _, _ := newCaptureTest(t, nil)
	artifact, err := module.store.create(KindClip, "live/test")
	if err != nil {
		t.Fatal(err)
	}
	module.store.fail(artifact.ID, errors.New("ffmpeg exited 1"))
	if _, err := module.waitClip(context.Background(), artifact.ID); err == nil || err.Error() != "ffmpeg exited 1" {
		t.Fatalf("failed wait error = %v", err)
	}

	plain, _ := module.store.create(KindClip, "live/test")
	module.store.fail(plain.ID, nil)
	if _, err := module.waitClip(context.Background(), plain.ID); err == nil || err.Error() != "capture failed" {
		t.Fatalf("plain failed wait error = %v", err)
	}

	running, _ := module.store.create(KindClip, "live/test")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := module.waitClip(ctx, running.ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("running wait error = %v", err)
	}

	ready, _ := module.store.create(KindClip, "live/test")
	module.store.complete(ready.ID, 16, time.Second, "video/mp4", false)
	got, err := module.waitClip(context.Background(), ready.ID)
	if err != nil || got.ID != ready.ID || got.State != string(StateReady) {
		t.Fatalf("ready wait = %+v %v", got, err)
	}
}

var _ core.CaptureRewindService = (*Module)(nil)

func TestRunClipFailsWhenCallerStoppedWaiting(t *testing.T) {
	module, server, _ := newCaptureTest(t, nil)
	installDVRSegments(t, server)
	artifact, err := module.store.create(KindClip, "live/rewind")
	if err != nil {
		t.Fatal(err)
	}
	waiter, cancel := context.WithCancel(context.Background())
	cancel()
	window := clipRange{from: clipPoint{dts: 500}, to: clipPoint{dts: 1500}}
	module.runClip(context.Background(), &clipRequest{
		artifact: artifact, streamKey: "live/rewind", rewind: &window, waiter: waiter,
	})
	failed, ok := module.store.get(artifact.ID)
	if !ok || failed.State != StateFailed || !strings.Contains(failed.Error, "stopped waiting") {
		t.Fatalf("artifact = %+v", failed)
	}
}

func TestRequestAbandoned(t *testing.T) {
	if err := (&clipRequest{}).abandoned(); err != nil {
		t.Fatalf("HTTP request without waiter = %v", err)
	}
	waiter, cancel := context.WithCancel(context.Background())
	request := &clipRequest{waiter: waiter}
	if err := request.abandoned(); err != nil {
		t.Fatalf("live waiter = %v", err)
	}
	cancel()
	if err := request.abandoned(); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waiter = %v", err)
	}
}

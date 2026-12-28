package capture

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"runtime"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

func captureMetricCount(t *testing.T, module *Module, result string) uint64 {
	t.Helper()
	registry := prometheus.NewRegistry()
	for _, collector := range module.PrometheusCollectors() {
		if err := registry.Register(collector); err != nil {
			t.Fatalf("register collector: %v", err)
		}
	}
	families, err := registry.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	for _, family := range families {
		if family.GetName() != "liveforge_capture_snapshot_seconds" {
			continue
		}
		for _, metric := range family.GetMetric() {
			for _, label := range metric.GetLabel() {
				if label.GetName() == "result" && label.GetValue() == result {
					return metric.GetHistogram().GetSampleCount()
				}
			}
		}
	}
	return 0
}

func TestHandleSnapshotObservesLatency(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the snapshot test uses a POSIX shell stub")
	}
	module, _, stream := newCaptureTest(t, func(cfg *config.CaptureConfig) {
		cfg.SnapshotTimeout = 500 * time.Millisecond
		cfg.MaxConcurrent = 2
	})
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264,
		avframe.FrameTypeKeyframe, 40, 40, testIDRPayload()))

	module.command = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "/bin/sh", "-c", `cat >/dev/null; printf '\377\330\377\340fake\377\331'`)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/captures/snapshot/live/test", nil)
	request.SetPathValue("stream_key", "live/test")
	recorder := httptest.NewRecorder()
	module.handleSnapshot(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}

	// The in-process service path records the same histogram.
	if _, err := module.Snapshot(context.Background(), "live/test"); err != nil {
		t.Fatalf("Snapshot: %v", err)
	}

	if got := captureMetricCount(t, module, "ok"); got != 2 {
		t.Fatalf("ok snapshot observations = %d, want 2", got)
	}
	if got := captureMetricCount(t, module, "error"); got != 0 {
		t.Fatalf("error snapshot observations = %d, want 0", got)
	}

	module.command = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "/bin/sh", "-c", `cat >/dev/null; echo boom >&2; exit 1`)
	}
	request = httptest.NewRequest(http.MethodPost, "/api/v1/captures/snapshot/live/test", nil)
	request.SetPathValue("stream_key", "live/test")
	recorder = httptest.NewRecorder()
	module.handleSnapshot(recorder, request)
	if recorder.Code == http.StatusOK {
		t.Fatal("failing decoder should not return 200")
	}
	if got := captureMetricCount(t, module, "error"); got != 1 {
		t.Fatalf("error snapshot observations = %d, want 1", got)
	}
	if _, err := module.Snapshot(context.Background(), "live/test"); err == nil {
		t.Fatal("expected Snapshot error from failing decoder")
	}
	if got := captureMetricCount(t, module, "error"); got != 2 {
		t.Fatalf("error snapshot observations after service failure = %d, want 2", got)
	}
}

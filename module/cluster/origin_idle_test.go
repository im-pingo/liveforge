package cluster

import (
	"context"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

func TestWatchOriginIdleCancelsSilentPull(t *testing.T) {
	stream := core.NewStream("live/idle-pull", config.StreamConfig{RingBufferSize: 16}, config.LimitsConfig{}, core.NewEventBus())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := watchOriginIdle(ctx, cancel, stream, 100*time.Millisecond)
	defer stop()

	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("a pull receiving no frames was not canceled")
	}
}

func TestWatchOriginIdleKeepsAdvancingPullAlive(t *testing.T) {
	stream := core.NewStream("live/active-pull", config.StreamConfig{RingBufferSize: 16}, config.LimitsConfig{}, core.NewEventBus())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := watchOriginIdle(ctx, cancel, stream, 150*time.Millisecond)
	defer stop()

	deadline := time.Now().Add(600 * time.Millisecond)
	for time.Now().Before(deadline) {
		stream.WriteFrame(avframe.NewAVFrame(
			avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe,
			0, 0, []byte{1},
		))
		time.Sleep(30 * time.Millisecond)
	}
	select {
	case <-ctx.Done():
		t.Fatal("a pull that keeps receiving frames was canceled as idle")
	default:
	}
}

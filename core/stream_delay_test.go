package core

import (
	"bytes"
	"context"
	"math"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

func delayTestVideo(codec avframe.CodecType, frameType avframe.FrameType, dts int64, payload string) *avframe.AVFrame {
	return avframe.NewAVFrame(avframe.MediaTypeVideo, codec, frameType, dts, dts, []byte(payload))
}

func delayTestAudio(codec avframe.CodecType, dts int64, payload []byte) *avframe.AVFrame {
	return avframe.NewAVFrame(avframe.MediaTypeAudio, codec, avframe.FrameTypeInterframe, dts, dts, payload)
}

func newDelayTestStream(t *testing.T, delayMS int, ringSize int) *Stream {
	t.Helper()
	cfg := newTestStreamConfig()
	cfg.DelayMS = delayMS
	cfg.RingBufferSize = ringSize
	cfg.GOPCache = false
	s := NewStream("live/delay-test", cfg, config.LimitsConfig{}, NewEventBus())
	pub := &testPublisher{
		id: "delay-pub",
		info: &avframe.MediaInfo{
			VideoCodec: avframe.CodecH264,
			AudioCodec: avframe.CodecG711A,
		},
	}
	if err := s.SetPublisher(pub); err != nil {
		t.Fatalf("SetPublisher: %v", err)
	}
	return s
}

// writeVideoKeyframe writes a video sequence header once, then a keyframe.
func writeVideoStartup(t *testing.T, s *Stream) {
	t.Helper()
	if !s.WriteFrame(delayTestVideo(avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, "sps")) {
		t.Fatal("sequence header rejected")
	}
	if !s.WriteFrame(delayTestVideo(avframe.CodecH264, avframe.FrameTypeKeyframe, 0, "key-0")) {
		t.Fatal("keyframe rejected")
	}
}

func TestStreamDelayReleasesViewerFramesAfterConfiguredDelay(t *testing.T) {
	s := newDelayTestStream(t, 1000, 64)
	writeVideoStartup(t, s)
	// Cursors: 0=seq header, 1=keyframe DTS 0, then interframes at 100ms steps.
	dts := int64(0)
	for i := 0; i < 30; i++ {
		dts += 100
		if !s.WriteFrame(delayTestVideo(avframe.CodecH264, avframe.FrameTypeInterframe, dts, "inter")) {
			t.Fatalf("interframe at %d rejected", dts)
		}
	}

	live := s.StartupSnapshot()
	if live.Delayed || live.Viewer {
		t.Fatalf("live snapshot marked viewer=%v delayed=%v", live.Viewer, live.Delayed)
	}
	if live.LiveCursor != 32 {
		t.Fatalf("live LiveCursor = %d, want 32", live.LiveCursor)
	}

	viewer := s.ViewerSnapshot()
	if !viewer.Viewer || !viewer.Delayed {
		t.Fatalf("viewer snapshot marked viewer=%v delayed=%v", viewer.Viewer, viewer.Delayed)
	}
	// Newest DTS is 3000; frames with DTS <= 2000 are released. That is the
	// sequence header (cursor 0), keyframe (cursor 1), and interframes at
	// 100..2000ms (cursors 2..21). The next pending frame is cursor 22.
	if viewer.LiveCursor != 22 {
		t.Fatalf("viewer LiveCursor = %d, want 22", viewer.LiveCursor)
	}
	if viewer.SourceCursor != 1 {
		t.Fatalf("viewer SourceCursor = %d, want keyframe cursor 1", viewer.SourceCursor)
	}
	if len(viewer.ReplayFrames) == 0 || viewer.ReplayFrames[0].FrameType != avframe.FrameTypeKeyframe {
		t.Fatalf("viewer replay does not start with keyframe: %+v", viewer.ReplayFrames)
	}

	reader := s.ViewerReaderAt(viewer.LiveCursor)
	defer reader.Close()
	if got, ok := reader.TryRead(); ok {
		t.Fatalf("viewer read past release cursor: DTS %d", got.DTS)
	}

	// Advance live by 1000ms so release passes the next pending frame.
	for i := 0; i < 10; i++ {
		dts += 100
		s.WriteFrame(delayTestVideo(avframe.CodecH264, avframe.FrameTypeInterframe, dts, "inter"))
	}
	// Newest DTS 4000 -> released DTS <= 3000 -> cursors 0..31, pending 32.
	next := s.ViewerSnapshot()
	if next.LiveCursor != 32 {
		t.Fatalf("viewer LiveCursor after advance = %d, want 32", next.LiveCursor)
	}
	got, ok := reader.TryRead()
	if !ok || got.DTS != 2100 {
		t.Fatalf("viewer first released frame = (%v, %v), want DTS 2100", got, ok)
	}
}

func TestStreamDelayViewerSnapshotReplaysFromNewestKeyframe(t *testing.T) {
	s := newDelayTestStream(t, 500, 128)
	writeVideoStartup(t, s)
	// Second GOP starting at DTS 1000, then interframes.
	s.WriteFrame(delayTestVideo(avframe.CodecH264, avframe.FrameTypeInterframe, 200, "old-inter"))
	s.WriteFrame(delayTestVideo(avframe.CodecH264, avframe.FrameTypeKeyframe, 1000, "key-1"))
	for i := 1; i <= 15; i++ {
		s.WriteFrame(delayTestVideo(avframe.CodecH264, avframe.FrameTypeInterframe, int64(1000+i*100), "inter"))
	}
	// Newest DTS 2500 -> release DTS <= 2000. Latest keyframe <= release is
	// DTS 1000 (cursor 3), so replay starts there.
	viewer := s.ViewerSnapshot()
	if viewer.SourceCursor != 3 {
		t.Fatalf("SourceCursor = %d, want 3", viewer.SourceCursor)
	}
	if len(viewer.ReplayFrames) == 0 || viewer.ReplayFrames[0].DTS != 1000 {
		t.Fatalf("replay first frame = %+v, want DTS 1000 keyframe", viewer.ReplayFrames)
	}
	for i, frame := range viewer.ReplayFrames {
		if frame.FrameType == avframe.FrameTypeSequenceHeader {
			t.Fatalf("replay[%d] includes sequence header", i)
		}
	}
	last := viewer.ReplayFrames[len(viewer.ReplayFrames)-1]
	if last.DTS >= 2001 {
		t.Fatalf("replay includes frame past release: DTS %d", last.DTS)
	}
}

func TestStreamDelayDisabledViewerSnapshotMatchesLive(t *testing.T) {
	s := newDelayTestStream(t, 0, 64)
	writeVideoStartup(t, s)
	live := s.StartupSnapshot()
	viewer := s.ViewerSnapshot()
	if !viewer.Viewer || viewer.Delayed {
		t.Fatalf("viewer snapshot viewer=%v delayed=%v, want true/false", viewer.Viewer, viewer.Delayed)
	}
	if viewer.LiveCursor != live.LiveCursor {
		t.Fatalf("viewer LiveCursor = %d, want %d", viewer.LiveCursor, live.LiveCursor)
	}
	reader := s.ViewerReaderAt(0)
	defer reader.Close()
	if got, ok := reader.TryRead(); !ok || got.DTS != 0 {
		t.Fatalf("viewer read = (%v, %v), want first frame", got, ok)
	}
}

func TestStreamDelayReleasesOnGenerationClose(t *testing.T) {
	s := newDelayTestStream(t, 5000, 64)
	writeVideoStartup(t, s)
	s.WriteFrame(delayTestVideo(avframe.CodecH264, avframe.FrameTypeInterframe, 100, "inter"))

	viewer := s.ViewerSnapshot()
	if viewer.LiveCursor != 0 {
		t.Fatalf("viewer LiveCursor before close = %d, want 0", viewer.LiveCursor)
	}
	end := s.RingBuffer().WriteCursor()
	s.RemovePublisher()

	reader := s.ViewerReaderAt(0)
	defer reader.Close()
	for cursor := int64(0); cursor < end; cursor++ {
		if _, ok := reader.TryRead(); !ok {
			t.Fatalf("viewer could not drain frame %d after generation close", cursor)
		}
	}
	if _, ok := reader.TryRead(); ok {
		t.Fatal("viewer read past generation end after close")
	}
}

func TestStreamDelayUpdatePolicyResetsRelease(t *testing.T) {
	s := newDelayTestStream(t, 5000, 64)
	writeVideoStartup(t, s)
	s.WriteFrame(delayTestVideo(avframe.CodecH264, avframe.FrameTypeInterframe, 100, "inter"))
	if viewer := s.ViewerSnapshot(); viewer.LiveCursor != 0 {
		t.Fatalf("viewer LiveCursor before update = %d, want 0", viewer.LiveCursor)
	}
	cfg := s.Config()
	cfg.DelayMS = 0
	s.UpdatePolicy(cfg, config.LimitsConfig{})
	if viewer := s.ViewerSnapshot(); viewer.LiveCursor != s.RingBuffer().WriteCursor() {
		t.Fatalf("viewer LiveCursor after disabling delay = %d, want %d", viewer.LiveCursor, s.RingBuffer().WriteCursor())
	}
}

func TestStreamDelayReaderWaitsUntilReleaseAdvances(t *testing.T) {
	s := newDelayTestStream(t, 1000, 64)
	writeVideoStartup(t, s)
	s.WriteFrame(delayTestVideo(avframe.CodecH264, avframe.FrameTypeInterframe, 100, "inter"))

	reader := s.ViewerReaderAt(0)
	defer reader.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, ok := reader.ReadContext(ctx); ok {
		t.Fatal("viewer read returned before delay elapsed")
	}

	// Advance DTS by 1000ms to release cursor 0.
	s.WriteFrame(delayTestVideo(avframe.CodecH264, avframe.FrameTypeInterframe, 1100, "inter"))
	readCtx, readCancel := context.WithTimeout(context.Background(), time.Second)
	defer readCancel()
	got, ok := reader.ReadContext(readCtx)
	if !ok || got.FrameType != avframe.FrameTypeSequenceHeader {
		t.Fatalf("viewer read = (%v, %v), want released sequence header", got, ok)
	}
}

func TestStreamMuteDirectiveReplacesViewerAudioOnly(t *testing.T) {
	s := newDelayTestStream(t, 0, 64)
	writeVideoStartup(t, s)
	audioPayload := []byte{0x11, 0x22, 0x33, 0x44}
	s.WriteFrame(delayTestAudio(avframe.CodecG711A, 50, audioPayload))
	s.WriteFrame(delayTestAudio(avframe.CodecG711A, 150, audioPayload))
	s.WriteFrame(delayTestAudio(avframe.CodecG711A, 250, audioPayload))

	if !s.AddOutputDirective("mute", 100, 200) {
		t.Fatal("AddOutputDirective(mute) rejected")
	}
	if s.OutputDirectiveCount() != 1 {
		t.Fatalf("OutputDirectiveCount() = %d, want 1", s.OutputDirectiveCount())
	}

	viewer := s.ViewerReaderAt(0)
	defer viewer.Close()
	var audioSeen []*avframe.AVFrame
	for {
		frame, ok := viewer.TryRead()
		if !ok {
			break
		}
		if frame.MediaType.IsAudio() {
			audioSeen = append(audioSeen, frame)
		}
	}
	if len(audioSeen) != 3 {
		t.Fatalf("viewer audio frames = %d, want 3", len(audioSeen))
	}
	if !bytes.Equal(audioSeen[0].Payload, audioPayload) {
		t.Fatalf("audio before mute window changed: %x", audioSeen[0].Payload)
	}
	if !bytes.Equal(audioSeen[1].Payload, []byte{0xD5, 0xD5, 0xD5, 0xD5}) {
		t.Fatalf("muted audio payload = %x, want G.711A silence", audioSeen[1].Payload)
	}
	if !bytes.Equal(audioSeen[2].Payload, audioPayload) {
		t.Fatalf("audio after mute window changed: %x", audioSeen[2].Payload)
	}

	// The shared frame in the ring must remain untouched for internal readers.
	live := s.StartupSnapshot()
	if live.LiveCursor != s.RingBuffer().WriteCursor() {
		t.Fatal("live snapshot cursor changed")
	}
	liveReader := s.RingBuffer().NewReaderAt(0)
	defer liveReader.Close()
	foundOriginal := false
	for {
		frame, ok := liveReader.TryRead()
		if !ok {
			break
		}
		if frame.MediaType.IsAudio() && frame.DTS == 150 {
			foundOriginal = bytes.Equal(frame.Payload, audioPayload)
		}
	}
	if !foundOriginal {
		t.Fatal("mute directive mutated the shared ring frame")
	}
}

func TestStreamMuteDirectiveDropsUnsupportedCodecAudio(t *testing.T) {
	s := newDelayTestStream(t, 0, 64)
	writeVideoStartup(t, s)
	s.WriteFrame(delayTestAudio(avframe.CodecAAC, 150, []byte{0xAA, 0xBB}))
	if !s.AddOutputDirective("mute", 100, 300) {
		t.Fatal("AddOutputDirective(mute) rejected")
	}
	viewer := s.ViewerReaderAt(0)
	defer viewer.Close()
	for {
		frame, ok := viewer.TryRead()
		if !ok {
			break
		}
		if frame.MediaType.IsAudio() && frame.DTS == 150 {
			t.Fatal("AAC audio frame was not dropped during mute")
		}
	}
}

func TestStreamCutDirectiveDropsUntilNextKeyframe(t *testing.T) {
	s := newDelayTestStream(t, 0, 64)
	writeVideoStartup(t, s)
	s.WriteFrame(delayTestVideo(avframe.CodecH264, avframe.FrameTypeInterframe, 50, "i50"))
	s.WriteFrame(delayTestVideo(avframe.CodecH264, avframe.FrameTypeInterframe, 150, "i150"))
	s.WriteFrame(delayTestAudio(avframe.CodecG711A, 160, []byte{1, 2}))
	s.WriteFrame(delayTestVideo(avframe.CodecH264, avframe.FrameTypeKeyframe, 400, "k400"))
	s.WriteFrame(delayTestVideo(avframe.CodecH264, avframe.FrameTypeInterframe, 450, "i450"))
	s.WriteFrame(delayTestVideo(avframe.CodecH264, avframe.FrameTypeKeyframe, 1000, "k1000"))
	s.WriteFrame(delayTestVideo(avframe.CodecH264, avframe.FrameTypeInterframe, 1050, "i1050"))

	if !s.AddOutputDirective("cut", 100, 500) {
		t.Fatal("AddOutputDirective(cut) rejected")
	}

	for viewerIndex := 0; viewerIndex < 2; viewerIndex++ {
		viewer := s.ViewerReaderAt(0)
		var dtsSeen []int64
		for {
			frame, ok := viewer.TryRead()
			if !ok {
				break
			}
			if frame.FrameType == avframe.FrameTypeSequenceHeader {
				continue
			}
			dtsSeen = append(dtsSeen, frame.DTS)
		}
		viewer.Close()
		want := []int64{0, 50, 1000, 1050}
		if len(dtsSeen) != len(want) {
			t.Fatalf("viewer %d saw DTS %v, want %v", viewerIndex, dtsSeen, want)
		}
		for i := range want {
			if dtsSeen[i] != want[i] {
				t.Fatalf("viewer %d saw DTS %v, want %v", viewerIndex, dtsSeen, want)
			}
		}
	}
}

func TestStreamAddOutputDirectiveValidation(t *testing.T) {
	s := newDelayTestStream(t, 0, 64)
	if s.AddOutputDirective("blur", 0, 100) {
		t.Fatal("AddOutputDirective accepted unsupported action")
	}
	if s.AddOutputDirective("mute", 100, 100) {
		t.Fatal("AddOutputDirective accepted empty window")
	}
	if s.AddOutputDirective("cut", 200, 100) {
		t.Fatal("AddOutputDirective accepted inverted window")
	}
	if s.OutputDirectiveCount() != 0 {
		t.Fatalf("OutputDirectiveCount() = %d, want 0", s.OutputDirectiveCount())
	}
	if s.LiveDTS() != math.MinInt64 && s.LiveDTS() != 0 {
		t.Fatalf("unexpected LiveDTS %d before frames", s.LiveDTS())
	}
}

func TestStreamOutputDirectivesClearedOnNewPublisher(t *testing.T) {
	s := newDelayTestStream(t, 0, 64)
	writeVideoStartup(t, s)
	s.AddOutputDirective("mute", 0, 1000)
	if s.OutputDirectiveCount() != 1 {
		t.Fatal("directive not installed")
	}
	s.RemovePublisher()
	if err := s.SetPublisher(&testPublisher{id: "delay-pub-2"}); err != nil {
		t.Fatalf("SetPublisher: %v", err)
	}
	if s.OutputDirectiveCount() != 0 {
		t.Fatalf("directives survived generation change: %d", s.OutputDirectiveCount())
	}
}

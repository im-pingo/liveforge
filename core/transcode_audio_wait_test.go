package core

import (
	"context"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/pkg/avframe"
)

func TestTranscodeManagerWaitForAudioSourceCursor(t *testing.T) {
	stream := newTranscodeTestStream(avframe.CodecG711U)
	defer stream.Close()
	tm := stream.TranscodeManager()

	missingCtx, cancelMissing := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelMissing()
	if tm.WaitForAudioSourceCursor(avframe.CodecG711A, stream.RingBuffer().WriteCursor()+1, missingCtx) {
		t.Fatal("waited successfully without an audio-only track")
	}

	reader, release, err := tm.GetOrCreateAudioReaderAt(avframe.CodecG711A, stream.StartupSnapshot())
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer release()

	stream.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe,
		9000, 9000, []byte{0x01, 0x02},
	))
	stream.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeAudio, avframe.CodecG711A, avframe.FrameTypeInterframe,
		9020, 9020, []byte{0x11, 0x22},
	))

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if !tm.WaitForAudioSourceCursor(avframe.CodecG711A, stream.RingBuffer().WriteCursor(), ctx) {
		t.Fatal("audio-only transcode producer did not consume the written source frames")
	}

	// The combined-track wait must keep ignoring audio-only tracks.
	combinedCtx, cancelCombined := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelCombined()
	if tm.WaitForSourceCursor(avframe.CodecG711A, stream.RingBuffer().WriteCursor(), combinedCtx) {
		t.Fatal("combined-track wait matched an audio-only track")
	}
}

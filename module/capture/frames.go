package capture

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
	pkgrtp "github.com/im-pingo/liveforge/pkg/rtp"
)

var (
	errStreamNotPublishing = errors.New("stream is not publishing")
	errNoVideo             = errors.New("stream has no video track")
	errNoMedia             = errors.New("stream has no capturable media")
	errUnsupportedVideo    = errors.New("capture supports H.264 and H.265 video")
	errSnapshotTimeout     = errors.New("timed out waiting for a video keyframe")
	errArtifactTooLarge    = errors.New("capture artifact exceeds capture.max_artifact_bytes")
	errCapacity            = errors.New("capture capacity is exhausted")
)

// annexBParameterSets renders a stream's video sequence header as the Annex-B
// parameter-set prefix an ffmpeg elementary-stream demuxer expects.
func annexBParameterSets(codec avframe.CodecType, sequenceHeader *avframe.AVFrame) ([]byte, error) {
	if sequenceHeader == nil || len(sequenceHeader.Payload) == 0 {
		return nil, fmt.Errorf("stream has no %s sequence header", codec)
	}
	data := pkgrtp.VideoToAnnexB(codec, sequenceHeader.Payload, true)
	if len(data) == 0 {
		return nil, fmt.Errorf("decode %s sequence header", codec)
	}
	return data, nil
}

// annexBFrame renders one encoded video access unit as Annex-B.
func annexBFrame(frame *avframe.AVFrame) ([]byte, error) {
	if frame == nil || len(frame.Payload) == 0 {
		return nil, errors.New("empty video frame")
	}
	data := pkgrtp.VideoToAnnexB(frame.Codec, frame.Payload, false)
	if len(data) == 0 {
		return nil, fmt.Errorf("decode %s frame", frame.Codec)
	}
	return data, nil
}

// ffmpegInputFormat maps the stream codec to an ffmpeg elementary-stream
// demuxer. Only codecs this API can decode are accepted.
func ffmpegInputFormat(codec avframe.CodecType) (string, bool) {
	switch codec {
	case avframe.CodecH264:
		return "h264", true
	case avframe.CodecH265:
		return "hevc", true
	default:
		return "", false
	}
}

// snapshotSource validates that a stream can produce a JPEG snapshot and
// returns one generation-consistent view of its headers and live cursor.
func snapshotSource(stream *core.Stream) (core.StreamStartupSnapshot, avframe.CodecType, []byte, error) {
	if stream == nil || stream.State() != core.StreamStatePublishing {
		return core.StreamStartupSnapshot{}, 0, nil, errStreamNotPublishing
	}
	snapshot := stream.StartupSnapshot()
	if !snapshot.Ready {
		return core.StreamStartupSnapshot{}, 0, nil, errStreamNotPublishing
	}
	if !snapshot.MediaInfo.HasVideo() {
		return core.StreamStartupSnapshot{}, 0, nil, errNoVideo
	}
	codec := snapshot.MediaInfo.VideoCodec
	if _, ok := ffmpegInputFormat(codec); !ok {
		return core.StreamStartupSnapshot{}, 0, nil, errUnsupportedVideo
	}
	parameterSets, err := annexBParameterSets(codec, snapshot.VideoSequenceHeader)
	if err != nil {
		return core.StreamStartupSnapshot{}, 0, nil, err
	}
	return snapshot, codec, parameterSets, nil
}

// latestCachedKeyframe returns the newest cached video keyframe for codec and
// its index in frames. It returns (nil, -1) when the replay holds no usable
// keyframe.
func latestCachedKeyframe(frames []*avframe.AVFrame, codec avframe.CodecType) (*avframe.AVFrame, int) {
	for i := len(frames) - 1; i >= 0; i-- {
		frame := frames[i]
		if frame == nil || !frame.MediaType.IsVideo() || frame.Codec != codec {
			continue
		}
		if frame.FrameType != avframe.FrameTypeKeyframe || len(frame.Payload) == 0 {
			continue
		}
		return frame, i
	}
	return nil, -1
}

// cachedPreRoll returns the replay frames from the newest cached video
// keyframe onward. The slice aliases the snapshot; callers must not modify it.
func cachedPreRoll(frames []*avframe.AVFrame, codec avframe.CodecType) []*avframe.AVFrame {
	if _, index := latestCachedKeyframe(frames, codec); index >= 0 {
		return frames[index:]
	}
	return nil
}

// waitForKeyframe reads from the given snapshot's live cursor until the next
// video keyframe. A reader overwrite resumes at the new live cursor.
func waitForKeyframe(ctx context.Context, stream *core.Stream, snapshot core.StreamStartupSnapshot) (*avframe.AVFrame, error) {
	reader := stream.RingBuffer().NewReaderAt(snapshot.LiveCursor)
	defer reader.Close()

	for {
		if !stream.IsPublisherGeneration(snapshot.Generation) {
			return nil, errStreamNotPublishing
		}
		frame, ok, err := core.ReadFrameContext(ctx, reader)
		if err != nil {
			if errors.Is(err, core.ErrReaderOverwritten) {
				continue
			}
			if ctx.Err() != nil {
				return nil, errSnapshotTimeout
			}
			return nil, err
		}
		if !ok {
			return nil, errStreamNotPublishing
		}
		if frame.MediaType.IsVideo() && frame.FrameType.IsKeyframe() {
			return frame, nil
		}
	}
}

// cappedBuffer keeps child-process diagnostics bounded.
type cappedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	remaining := b.max - b.buf.Len()
	if remaining > 0 {
		if len(p) > remaining {
			b.buf.Write(p[:remaining])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string {
	return strings.TrimSpace(b.buf.String())
}

// isJPEG validates the SOI/EOI markers so a partial ffmpeg write is never
// published as a snapshot.
func isJPEG(data []byte) bool {
	return len(data) >= 4 &&
		data[0] == 0xFF && data[1] == 0xD8 &&
		data[len(data)-2] == 0xFF && data[len(data)-1] == 0xD9
}

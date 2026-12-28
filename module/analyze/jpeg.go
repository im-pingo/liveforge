package analyze

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/im-pingo/liveforge/pkg/avframe"
	pkgrtp "github.com/im-pingo/liveforge/pkg/rtp"
)

const (
	maxJPEGBytes     = 4 << 20
	maxGOPBytes      = 16 << 20
	jpegMaxStderr    = 8 << 10
	jpegQuality      = "3"
	jpegCodecName    = "JPEG"
	pcm16kCodecName  = "PCM_S16LE"
	pcm16kSampleRate = 16000
	pcm16kChannels   = 1
)

// commandFunc builds an external command. Tests replace it to run a stub
// decoder without requiring ffmpeg on the build host.
type commandFunc func(ctx context.Context, name string, args ...string) *exec.Cmd

// ffmpegInputFormat maps the stream codec to an ffmpeg elementary-stream
// demuxer. Only codecs this path can package are accepted.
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

// gopBuffer keeps the Annex-B access units from the latest keyframe so a
// selected frame can be decoded by ffmpeg without decoding in-process. The
// buffer is bounded and becomes invalid when the bound is exceeded or the
// codec changes; sampling resumes at the next keyframe.
type gopBuffer struct {
	codec         avframe.CodecType
	parameterSets []byte
	frames        [][]byte
	bytes         int64
	valid         bool
	maxFrames     int
	maxBytes      int64
}

func newGOPBuffer(codec avframe.CodecType, sequenceHeader []byte, maxFrames int, maxBytes int64) *gopBuffer {
	g := &gopBuffer{codec: codec, maxFrames: maxFrames, maxBytes: maxBytes}
	if maxFrames <= 0 {
		g.maxFrames = 600
	}
	if maxBytes <= 0 {
		g.maxBytes = maxGOPBytes
	}
	if _, ok := ffmpegInputFormat(codec); !ok || len(sequenceHeader) == 0 {
		return g
	}
	g.parameterSets = pkgrtp.VideoToAnnexB(codec, sequenceHeader, true)
	g.valid = len(g.parameterSets) > 0
	return g
}

// append adds one access unit to the GOP. It reports whether the frame is
// buffered; a false result leaves the buffer invalid until the next keyframe.
func (g *gopBuffer) append(frame *avframe.AVFrame) bool {
	if g == nil || !g.valid {
		return false
	}
	if frame == nil || frame.Codec != g.codec || len(frame.Payload) == 0 {
		g.valid = false
		return false
	}
	annexB := pkgrtp.VideoToAnnexB(frame.Codec, frame.Payload, false)
	if len(annexB) == 0 {
		g.valid = false
		return false
	}
	if len(g.frames)+1 > g.maxFrames || g.bytes+int64(len(annexB)) > g.maxBytes {
		g.valid = false
		return false
	}
	g.frames = append(g.frames, annexB)
	g.bytes += int64(len(annexB))
	return true
}

// stream renders the parameter sets and buffered access units as one Annex-B
// elementary stream for ffmpeg.
func (g *gopBuffer) stream() []byte {
	if g == nil || !g.valid {
		return nil
	}
	total := len(g.parameterSets)
	for _, frame := range g.frames {
		total += len(frame)
	}
	out := make([]byte, 0, total)
	out = append(out, g.parameterSets...)
	for _, frame := range g.frames {
		out = append(out, frame...)
	}
	return out
}

// jpegDecodeArgs returns the ffmpeg invocation that decodes the selected
// access unit from an elementary stream on stdin and writes one JPEG to stdout.
func jpegDecodeArgs(inputFormat string, frameIndex int) []string {
	return []string{
		"-hide_banner", "-loglevel", "error", "-nostats",
		"-f", inputFormat,
		"-i", "pipe:0",
		"-vf", fmt.Sprintf(`select=eq(n\,%d)`, frameIndex),
		"-frames:v", "1",
		"-an",
		"-c:v", "mjpeg",
		"-q:v", jpegQuality,
		"-f", "image2pipe",
		"pipe:1",
	}
}

// runJPEGDecode decodes one frame of an Annex-B elementary stream to JPEG in
// an external ffmpeg process.
func runJPEGDecode(ctx context.Context, command commandFunc, ffmpegPath, inputFormat string, input []byte, frameIndex int) ([]byte, error) {
	if len(input) == 0 {
		return nil, errors.New("empty video GOP")
	}
	if command == nil {
		command = exec.CommandContext
	}
	cmd := command(ctx, ffmpegPath, jpegDecodeArgs(inputFormat, frameIndex)...)
	stderr := &cappedBuffer{max: jpegMaxStderr}
	stdout := &cappedBuffer{max: maxJPEGBytes + 1}
	cmd.Stderr = stderr
	cmd.Stdout = stdout
	cmd.Stdin = bytes.NewReader(input)
	if err := cmd.Run(); err != nil {
		message := stderr.String()
		if message != "" {
			return nil, fmt.Errorf("ffmpeg jpeg decode: %w: %s", err, message)
		}
		return nil, fmt.Errorf("ffmpeg jpeg decode: %w", err)
	}
	data := stdout.Bytes()
	if len(data) > maxJPEGBytes {
		return nil, fmt.Errorf("jpeg frame exceeds %d bytes", maxJPEGBytes)
	}
	if !isJPEG(data) {
		return nil, errors.New("ffmpeg did not produce a JPEG image")
	}
	return data, nil
}

// cappedBuffer keeps child-process output bounded.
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

func (b *cappedBuffer) Bytes() []byte  { return b.buf.Bytes() }
func (b *cappedBuffer) String() string { return strings.TrimSpace(b.buf.String()) }

// isJPEG validates the SOI/EOI markers so a partial ffmpeg write is never
// published as an image frame.
func isJPEG(data []byte) bool {
	return len(data) >= 4 &&
		data[0] == 0xFF && data[1] == 0xD8 &&
		data[len(data)-2] == 0xFF && data[len(data)-1] == 0xD9
}

package analyze

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

// assembler turns one session's frame stream into bounded analysis windows.
// It applies sampling, JPEG image extraction, 16 kHz PCM audio conversion, and
// VAD gating according to the session policy.
type assembler struct {
	s         *session
	info      trackInfo
	hasVideo  bool
	audioOnly bool
	policy    samplingPolicy

	current *builder

	haveVideoSample bool
	lastVideoDTS    int64
	gop             *gopBuffer

	transcoder       audioTranscoder
	transcoderCodec  avframe.CodecType
	transcoderFailed bool
	failedCodec      avframe.CodecType

	vad *vadGate
}

func newAssembler(s *session, info trackInfo, hasVideo bool) *assembler {
	a := &assembler{
		s:         s,
		info:      info,
		hasVideo:  hasVideo,
		audioOnly: !s.cfg.Video || !hasVideo,
		policy:    s.policy,
	}
	if a.policy.vad {
		a.vad = newVADGate(a.policy.vadThresholdDB)
	}
	return a
}

func (a *assembler) close() {
	if a.transcoder != nil {
		a.transcoder.close()
		a.transcoder = nil
	}
}

// resetWindow abandons the current window and any buffered GOP. Used when the
// ring reader is overwritten and continuity is lost.
func (a *assembler) resetWindow() {
	a.current = nil
	a.gop = nil
}

func (a *assembler) flush() {
	if a.current == nil {
		return
	}
	current := a.current
	a.current = nil
	if a.vad != nil && !current.speech {
		a.s.windowsSkipped.Add(1)
		a.s.module.vadSkips.Add(1)
		return
	}
	j := current.build(uuid.NewString(), a.s.key, a.s.publisherID, a.s.instanceID.Load(), a.s.generation.Load())
	a.s.emitWindow(j)
}

func (a *assembler) noteDecodeError(message string) {
	if message == "" {
		return
	}
	a.s.decodeErrors.Add(1)
	a.s.module.decodeErrors.Add(1)
	a.s.noteError("decode media: " + message)
}

func (a *assembler) processFrame(frame *avframe.AVFrame) {
	if frame == nil || frame.FrameType == avframe.FrameTypeSequenceHeader {
		return
	}
	if frame.MediaType.IsVideo() {
		a.processVideo(frame)
		return
	}
	a.processAudio(frame)
}

func (a *assembler) processVideo(frame *avframe.AVFrame) {
	if !a.s.cfg.Video || !a.hasVideo {
		return
	}
	if a.policy.format == config.AnalyzeFormatJPEG {
		a.processVideoJPEG(frame)
		return
	}
	switch a.policy.kind {
	case config.AnalyzeSamplingKeyframes:
		a.processVideoKeyframes(frame)
	case config.AnalyzeSamplingFPS:
		a.processVideoFPSKeyframes(frame)
	default:
		a.processVideoAll(frame)
	}
}

func (a *assembler) processVideoAll(frame *avframe.AVFrame) {
	if a.current == nil {
		if frame.FrameType.IsKeyframe() {
			a.current = newBuilder(frame, a.info, a.policy)
		}
		return
	}
	if a.current.video != nil && frame.Codec != a.current.videoCodec {
		a.flush()
		if frame.FrameType.IsKeyframe() {
			a.current = newBuilder(frame, a.info, a.policy)
		}
		return
	}
	if frame.FrameType.IsKeyframe() && frame.DTS-a.current.startDTS >= a.s.cfg.Interval.Milliseconds() {
		a.flush()
		a.current = newBuilder(frame, a.info, a.policy)
		return
	}
	a.current.add(frame)
	if a.current.full(&a.s.cfg) {
		a.flush()
	}
}

// processVideoKeyframes keeps only keyframes in raw windows; audio frames
// between keyframes still join the open window.
func (a *assembler) processVideoKeyframes(frame *avframe.AVFrame) {
	if !frame.FrameType.IsKeyframe() {
		return
	}
	if a.current == nil {
		a.current = newBuilder(frame, a.info, a.policy)
		return
	}
	if a.current.video != nil && frame.Codec != a.current.videoCodec {
		a.flush()
		a.current = newBuilder(frame, a.info, a.policy)
		return
	}
	if frame.DTS-a.current.startDTS >= a.s.cfg.Interval.Milliseconds() {
		a.flush()
		a.current = newBuilder(frame, a.info, a.policy)
		return
	}
	a.current.add(frame)
	if a.current.full(&a.s.cfg) {
		a.flush()
	}
}

// processVideoFPSKeyframes throttles raw keyframe sampling to at most fps:N.
// Raw jobs never decode interframes, so the effective rate is bounded by the
// stream's keyframe interval.
func (a *assembler) processVideoFPSKeyframes(frame *avframe.AVFrame) {
	if !frame.FrameType.IsKeyframe() {
		return
	}
	if a.haveVideoSample && frame.DTS-a.lastVideoDTS < a.policy.minGapMS {
		return
	}
	if a.current != nil && a.current.video != nil && frame.Codec != a.current.videoCodec {
		a.flush()
	}
	a.haveVideoSample = true
	a.lastVideoDTS = frame.DTS
	if a.current == nil {
		a.current = newBuilder(frame, a.info, a.policy)
		return
	}
	if frame.DTS-a.current.startDTS >= a.s.cfg.Interval.Milliseconds() {
		a.flush()
		a.current = newBuilder(frame, a.info, a.policy)
		return
	}
	a.current.add(frame)
	if a.current.full(&a.s.cfg) {
		a.flush()
	}
}

// processVideoJPEG buffers the current GOP and decodes selected frames to
// JPEG with the external ffmpeg process.
func (a *assembler) processVideoJPEG(frame *avframe.AVFrame) {
	keyframe := frame.FrameType.IsKeyframe()
	if keyframe {
		a.gop = newGOPBuffer(frame.Codec, a.info.VideoSequenceHeader, a.gopMaxFrames(), maxGOPBytes)
		if !a.gop.append(frame) {
			a.noteDecodeError(fmt.Sprintf("cannot decode %s keyframe to jpeg", frame.Codec))
			return
		}
	} else {
		if a.policy.kind == config.AnalyzeSamplingKeyframes {
			return
		}
		if a.gop == nil || !a.gop.append(frame) {
			return
		}
	}
	if a.gop == nil || !a.gop.valid || len(a.gop.frames) == 0 {
		return
	}
	eligible := false
	switch a.policy.kind {
	case config.AnalyzeSamplingKeyframes:
		eligible = keyframe
	case config.AnalyzeSamplingFPS:
		eligible = !a.haveVideoSample || frame.DTS-a.lastVideoDTS >= a.policy.minGapMS
	}
	if !eligible {
		return
	}
	inputFormat, ok := ffmpegInputFormat(frame.Codec)
	if !ok {
		a.noteDecodeError(fmt.Sprintf("unsupported video codec %s", frame.Codec))
		return
	}
	index := len(a.gop.frames) - 1
	img, err := a.decodeJPEG(inputFormat, index)
	if err != nil {
		a.noteDecodeError(err.Error())
		return
	}
	a.haveVideoSample = true
	a.lastVideoDTS = frame.DTS
	if a.current != nil && a.current.video != nil && frame.Codec != a.current.videoCodec {
		a.flush()
	}
	if a.current == nil {
		a.current = newBuilderWithPayload(frame, img, a.info, a.policy)
		return
	}
	if frame.DTS-a.current.startDTS >= a.s.cfg.Interval.Milliseconds() {
		a.flush()
		a.current = newBuilderWithPayload(frame, img, a.info, a.policy)
		return
	}
	a.current.addPayload(frame, img, int64(len(img)))
	if a.current.full(&a.s.cfg) {
		a.flush()
	}
}

func (a *assembler) gopMaxFrames() int {
	if a.s.cfg.MaxFrames > 0 {
		return a.s.cfg.MaxFrames
	}
	return 600
}

func (a *assembler) decodeJPEG(inputFormat string, frameIndex int) ([]byte, error) {
	timeout := a.s.cfg.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(a.s.ctx, timeout)
	defer cancel()
	return runJPEGDecode(ctx, a.s.module.command, a.policy.ffmpegPath, inputFormat, a.gop.stream(), frameIndex)
}

func (a *assembler) processAudio(frame *avframe.AVFrame) {
	if !a.s.cfg.Audio {
		return
	}
	payload := frame.Payload
	mediaBytes := int64(len(frame.Payload))
	var pcm []byte
	if a.policy.audioFormat == config.AnalyzeAudioFormatPCM16K {
		decoded, err := a.transcodeAudio(frame)
		if err != nil {
			return
		}
		if len(decoded) == 0 {
			return
		}
		pcm = decoded
		payload = decoded
		mediaBytes = int64(len(decoded))
	}
	speech := false
	if a.vad != nil {
		speech = a.vad.feed(pcm)
	}
	if a.current == nil {
		if a.audioOnly {
			a.current = newBuilderWithPayload(frame, payload, a.info, a.policy)
			a.current.speech = speech
		}
		return
	}
	if a.current.audio != nil && frame.Codec != a.current.audioCodec {
		a.flush()
		if a.audioOnly {
			a.current = newBuilderWithPayload(frame, payload, a.info, a.policy)
			a.current.speech = speech
		}
		return
	}
	if a.audioOnly && frame.DTS-a.current.startDTS >= a.s.cfg.Interval.Milliseconds() {
		a.flush()
		a.current = newBuilderWithPayload(frame, payload, a.info, a.policy)
		a.current.speech = speech
		return
	}
	a.current.addPayload(frame, payload, mediaBytes)
	if speech {
		a.current.speech = true
	}
	if a.current.full(&a.s.cfg) {
		a.flush()
	}
}

func (a *assembler) transcodeAudio(frame *avframe.AVFrame) ([]byte, error) {
	if a.transcoder != nil && a.transcoderCodec == frame.Codec {
		pcm, err := a.transcoder.transcode(frame.Payload)
		if err != nil {
			a.noteDecodeError(fmt.Sprintf("decode %s audio: %v", frame.Codec, err))
			return nil, err
		}
		return pcm, nil
	}
	if a.transcoder != nil {
		a.transcoder.close()
		a.transcoder = nil
	}
	transcoder, err := newAudioTranscoder(frame.Codec, a.info)
	if err != nil {
		if !a.transcoderFailed || a.failedCodec != frame.Codec {
			a.transcoderFailed = true
			a.failedCodec = frame.Codec
			a.noteDecodeError(err.Error())
		}
		return nil, err
	}
	a.transcoder = transcoder
	a.transcoderCodec = frame.Codec
	a.transcoderFailed = false
	pcm, err := transcoder.transcode(frame.Payload)
	if err != nil {
		a.noteDecodeError(fmt.Sprintf("decode %s audio: %v", frame.Codec, err))
		return nil, err
	}
	return pcm, nil
}

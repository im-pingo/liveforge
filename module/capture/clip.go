package capture

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/im-pingo/liveforge/pkg/muxer/fmp4"
)

const clipKeyframeGrace = 2 * time.Second

// clipRequest is one queued clip job. Live requests carry the publishing
// stream and a duration; rewind requests carry a range resolved against the
// DVR segment index.
type clipRequest struct {
	artifact  *Artifact
	stream    *core.Stream
	streamKey string
	duration  time.Duration
	rewind    *clipRange
	// waiter is the in-process caller's context for service requests. When it
	// ends before the job finishes, the job is cancelled so no unused clip is
	// produced. HTTP requests return 202 immediately and leave it nil.
	waiter context.Context
}

// abandoned returns an error once a service caller has stopped waiting for
// the clip, so the job fails instead of committing an unused artifact.
func (r *clipRequest) abandoned() error {
	if r.waiter != nil && r.waiter.Err() != nil {
		return fmt.Errorf("clip caller stopped waiting: %w", r.waiter.Err())
	}
	return nil
}

// runClip remuxes a bounded section of a live stream or retained DVR segments
// into a fragmented MP4. No media is decoded: video frames keep their encoded
// bitstream and audio frames are copied into the fMP4 track.
func (m *Module) runClip(ctx context.Context, req *clipRequest) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled {
		m.failArtifact(req.artifact.ID, errDisabled)
		return
	}
	if err := req.abandoned(); err != nil {
		m.failArtifact(req.artifact.ID, err)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, cfg.ClipTimeout)
	defer cancel()
	if req.waiter != nil {
		stop := context.AfterFunc(req.waiter, cancel)
		defer stop()
	}

	var err error
	if req.rewind != nil {
		err = m.writeRewindClip(ctx, req, *cfg)
	} else {
		err = m.writeClip(ctx, req, *cfg)
	}
	if err != nil {
		m.failArtifact(req.artifact.ID, err)
	}
}

func (m *Module) writeClip(ctx context.Context, req *clipRequest, cfg config.CaptureConfig) error {
	snapshot := req.stream.StartupSnapshot()
	if !snapshot.Ready {
		return errStreamNotPublishing
	}

	videoCodec := avframe.CodecType(0)
	if snapshot.MediaInfo.HasVideo() && snapshot.VideoSequenceHeader != nil {
		videoCodec = snapshot.MediaInfo.VideoCodec
	}
	audioCodec := avframe.CodecType(0)
	audioOmitted := ""
	if snapshot.MediaInfo.HasAudio() {
		if snapshot.AudioSequenceHeader == nil {
			audioOmitted = "stream audio sequence header is missing"
		} else if codec := snapshot.MediaInfo.AudioCodec; !clipAudioSupported(codec) {
			audioOmitted = fmt.Sprintf("audio codec %s is not supported in clips", codec)
		} else {
			audioCodec = snapshot.MediaInfo.AudioCodec
		}
	}
	if videoCodec == 0 && audioCodec == 0 {
		return errNoMedia
	}
	if audioOmitted != "" {
		m.store.setAudioOmitted(req.artifact.ID, audioOmitted)
	}

	tempPath := m.store.tempPath(req.artifact.ID)
	file, openErr := os.OpenFile(tempPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if openErr != nil {
		return fmt.Errorf("create clip: %w", openErr)
	}
	closed := false
	defer func() {
		if !closed {
			_ = file.Close()
			_ = os.Remove(tempPath)
		}
	}()

	muxer := fmp4.NewMuxer(videoCodec, audioCodec)
	initSegment := muxer.Init(
		snapshot.VideoSequenceHeader,
		snapshot.AudioSequenceHeader,
		snapshot.MediaInfo.Width,
		snapshot.MediaInfo.Height,
		snapshot.MediaInfo.SampleRate,
		snapshot.MediaInfo.Channels,
	)
	if len(initSegment) == 0 {
		return fmt.Errorf("build clip init segment")
	}
	if _, err := file.Write(initSegment); err != nil {
		return fmt.Errorf("write clip init segment: %w", err)
	}

	reader := req.stream.RingBuffer().NewReaderAt(snapshot.LiveCursor)
	defer reader.Close()

	var (
		started     bool
		preRoll     bool
		startDTS    int64
		anchorDTS   int64
		lastDTS     int64
		videoBase   int64
		audioBase   int64
		videoBaseOK bool
		audioBaseOK bool
		gop         []*avframe.AVFrame
		frames      int
		truncated   bool
		stopped     bool
	)
	durationMS := req.duration.Milliseconds()
	graceMS := clipKeyframeGrace.Milliseconds()

	flush := func(framesToWrite []*avframe.AVFrame) error {
		if len(framesToWrite) == 0 {
			return nil
		}
		segment := muxer.WriteSegmentWithBaseDTS(framesToWrite, videoBase, audioBase)
		if len(segment) == 0 {
			return nil
		}
		if _, err := file.Write(segment); err != nil {
			return fmt.Errorf("write clip segment: %w", err)
		}
		offset, err := file.Seek(0, io.SeekCurrent)
		if err != nil {
			return fmt.Errorf("clip size: %w", err)
		}
		if offset > cfg.MaxArtifactBytes {
			truncated = true
			return errArtifactTooLarge
		}
		return nil
	}

	// addFrame appends one encoded frame. Pre-roll frames extend the clip
	// before the live edge without consuming the duration budget; after the
	// pre-roll the clip runs for duration from anchorDTS. It reports stop=true
	// when the frame closed the clip or hit the artifact size limit.
	addFrame := func(frame *avframe.AVFrame) (bool, error) {
		if frame == nil || frame.FrameType == avframe.FrameTypeSequenceHeader {
			return false, nil
		}
		if frame.MediaType.IsVideo() {
			if videoCodec == 0 || frame.Codec != videoCodec {
				return false, nil
			}
			if !started {
				if !frame.FrameType.IsKeyframe() {
					return false, nil
				}
				started = true
				startDTS = frame.DTS
				anchorDTS = frame.DTS
			} else if !preRoll {
				if frame.FrameType.IsKeyframe() && frame.DTS-anchorDTS >= durationMS {
					// End on the next GOP boundary so the clip stays decodable
					// without rewriting the trailing GOP.
					return true, nil
				}
				if frame.DTS-anchorDTS >= durationMS+graceMS {
					truncated = true
					return true, nil
				}
			}
			if !videoBaseOK {
				videoBase = frame.DTS
				videoBaseOK = true
			}
			lastDTS = frame.DTS
			if preRoll && frame.DTS > anchorDTS {
				anchorDTS = frame.DTS
			}
			gop = append(gop, frame)
			frames++
			if frame.FrameType.IsKeyframe() && len(gop) > 1 {
				if err := flush(gop[:len(gop)-1]); err != nil {
					if errors.Is(err, errArtifactTooLarge) {
						return true, nil
					}
					return false, err
				}
				gop = []*avframe.AVFrame{frame}
			}
			return false, nil
		}
		if audioCodec == 0 || frame.Codec != audioCodec {
			return false, nil
		}
		if !started {
			if videoCodec != 0 {
				return false, nil
			}
			started = true
			startDTS = frame.DTS
			anchorDTS = frame.DTS
		}
		if !preRoll && videoCodec == 0 && frame.DTS-anchorDTS >= durationMS {
			return true, nil
		}
		if !audioBaseOK {
			audioBase = frame.DTS
			audioBaseOK = true
		}
		if frame.DTS > lastDTS {
			lastDTS = frame.DTS
		}
		if preRoll && frame.DTS > anchorDTS {
			anchorDTS = frame.DTS
		}
		gop = append(gop, frame)
		frames++
		return false, nil
	}

	// Seed the clip with the newest cached GOP so the clip begins on a
	// keyframe before the live edge instead of waiting for the next one.
	preRoll = true
	for _, frame := range cachedPreRoll(snapshot.ReplayFrames, videoCodec) {
		stop, err := addFrame(frame)
		if err != nil {
			return err
		}
		if stop {
			stopped = true
			break
		}
	}
	preRoll = false
	// anchorDTS now holds the newest pre-roll DTS, so the live duration budget
	// runs from the live edge of the pre-roll.

	if !stopped {
		for {
			if ctx.Err() != nil {
				truncated = true
				break
			}
			if !req.stream.IsPublisherGeneration(snapshot.Generation) {
				break
			}
			frame, ok, err := core.ReadFrameContext(ctx, reader)
			if err != nil {
				if errors.Is(err, core.ErrReaderOverwritten) {
					if !started {
						continue
					}
					truncated = true
					continue
				}
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					truncated = true
					break
				}
				return err
			}
			if !ok {
				break
			}
			stop, err := addFrame(frame)
			if err != nil {
				return err
			}
			if stop {
				break
			}
		}
	}

	if frames == 0 {
		return errNoMedia
	}
	if err := flush(gop); err != nil && !errors.Is(err, errArtifactTooLarge) {
		return err
	}
	if err := req.abandoned(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close clip: %w", err)
	}
	closed = true

	info, err := os.Stat(tempPath)
	if err != nil {
		return fmt.Errorf("stat clip: %w", err)
	}
	duration := time.Duration(lastDTS-startDTS) * time.Millisecond
	if duration < 0 {
		duration = 0
	}
	if err := m.store.commitFile(ctx, req.artifact.ID, info.Size(), duration, truncated); err != nil {
		return err
	}
	m.clipsDone.Add(1)
	return nil
}

// clipAudioSupported reports whether the fragmented MP4 writer can describe
// the codec in an audio track.
func clipAudioSupported(codec avframe.CodecType) bool {
	switch codec {
	case avframe.CodecAAC, avframe.CodecOpus, avframe.CodecMP3:
		return true
	default:
		return false
	}
}

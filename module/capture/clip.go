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

// clipRequest is one queued clip job.
type clipRequest struct {
	artifact *Artifact
	stream   *core.Stream
	duration time.Duration
}

// runClip remuxes a bounded section of a live stream into a fragmented MP4.
// No media is decoded: video frames keep their encoded bitstream and audio
// frames are copied into the fMP4 track.
func (m *Module) runClip(ctx context.Context, req *clipRequest) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled {
		m.failArtifact(req.artifact.ID, errDisabled)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, cfg.ClipTimeout)
	defer cancel()

	if err := m.writeClip(ctx, req, *cfg); err != nil {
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
		startDTS    int64
		lastDTS     int64
		videoBase   int64
		audioBase   int64
		videoBaseOK bool
		audioBaseOK bool
		gop         []*avframe.AVFrame
		frames      int
		truncated   bool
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
		if frame.FrameType == avframe.FrameTypeSequenceHeader {
			continue
		}
		if frame.MediaType.IsVideo() {
			if videoCodec == 0 || frame.Codec != videoCodec {
				continue
			}
			if !started {
				if !frame.FrameType.IsKeyframe() {
					continue
				}
				started = true
				startDTS = frame.DTS
			} else if frame.FrameType.IsKeyframe() && frame.DTS-startDTS >= durationMS {
				// End on the next GOP boundary so the clip stays decodable
				// without rewriting the trailing GOP.
				break
			} else if frame.DTS-startDTS >= durationMS+graceMS {
				truncated = true
				break
			}
			if !videoBaseOK {
				videoBase = frame.DTS
				videoBaseOK = true
			}
			lastDTS = frame.DTS
			gop = append(gop, frame)
			frames++
			if frame.FrameType.IsKeyframe() && len(gop) > 1 {
				if err := flush(gop[:len(gop)-1]); err != nil {
					if errors.Is(err, errArtifactTooLarge) {
						break
					}
					return err
				}
				gop = []*avframe.AVFrame{frame}
			}
			continue
		}
		if audioCodec == 0 || frame.Codec != audioCodec {
			continue
		}
		if !started {
			if videoCodec != 0 {
				continue
			}
			started = true
			startDTS = frame.DTS
		}
		if videoCodec == 0 && frame.DTS-startDTS >= durationMS {
			break
		}
		if !audioBaseOK {
			audioBase = frame.DTS
			audioBaseOK = true
		}
		if frame.DTS > lastDTS {
			lastDTS = frame.DTS
		}
		gop = append(gop, frame)
		frames++
	}

	if frames == 0 {
		return errNoMedia
	}
	if err := flush(gop); err != nil && !errors.Is(err, errArtifactTooLarge) {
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

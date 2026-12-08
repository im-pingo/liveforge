package analyze

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

// session taps one publisher generation until it stops. A continuity loss
// abandons the current window instead of bridging the gap, matching the
// repository's media-continuity rules.
type session struct {
	module      *Module
	stream      *core.Stream
	key         string
	publisherID string
	generation  uint64
	cfg         config.AnalyzeConfig

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	ready  chan struct{}
	onDone func()
}

func newSession(m *Module, stream *core.Stream, key, publisherID string, generation uint64, cfg config.AnalyzeConfig) *session {
	ctx, cancel := context.WithCancel(m.ctx)
	return &session{
		module:      m,
		stream:      stream,
		key:         key,
		publisherID: publisherID,
		generation:  generation,
		cfg:         cfg,
		ctx:         ctx,
		cancel:      cancel,
		done:        make(chan struct{}),
		ready:       make(chan struct{}),
	}
}

func (s *session) stop() { s.cancel() }

func (s *session) wait() { <-s.done }

func (s *session) waitUntil(deadline time.Time) bool {
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-s.done:
		return true
	case <-timer.C:
		return false
	}
}

func (s *session) run() {
	defer close(s.done)
	if s.onDone != nil {
		defer s.onDone()
	}
	defer s.cancel()

	snapshot, ok := s.stream.WaitForStartup(s.ctx)
	if !ok {
		return
	}
	if s.generation != 0 && snapshot.Generation != s.generation {
		return
	}
	s.generation = snapshot.Generation
	instanceID := snapshot.StreamInstanceID

	reader := s.stream.RingBuffer().NewReaderAt(snapshot.LiveCursor)
	defer reader.Close()
	close(s.ready)

	info := trackInfo{
		VideoSequenceHeader: snapshot.MediaInfo.VideoSequenceHeader,
		AudioSequenceHeader: snapshot.MediaInfo.AudioSequenceHeader,
		SampleRate:          snapshot.MediaInfo.SampleRate,
		Channels:            snapshot.MediaInfo.Channels,
	}
	// An audio-only source must still be analyzed when video is enabled in
	// policy; it simply has no keyframe to wait for.
	audioOnly := !s.cfg.Video || !snapshot.MediaInfo.HasVideo()

	var current *builder
	flush := func() {
		if current == nil {
			return
		}
		j := current.build(uuid.NewString(), s.key, s.publisherID, instanceID, s.generation)
		current = nil
		s.module.enqueue(j)
	}

	for {
		frame, ok, err := core.ReadFrameContext(s.ctx, reader)
		if err != nil {
			if errors.Is(err, core.ErrReaderOverwritten) {
				s.module.overwrites.Add(1)
				current = nil
				continue
			}
			slog.Warn("analysis reader stopped", "module", "analyze", "stream", s.key, "error", err)
			return
		}
		if !ok {
			if s.ctx.Err() == nil {
				flush()
			}
			return
		}
		if !s.stream.IsPublisherGeneration(s.generation) {
			flush()
			return
		}
		if frame.FrameType == avframe.FrameTypeSequenceHeader {
			continue
		}

		if frame.MediaType.IsVideo() {
			if !s.cfg.Video || !snapshot.MediaInfo.HasVideo() {
				continue
			}
			if current == nil {
				if frame.FrameType.IsKeyframe() {
					current = newBuilder(frame, info)
				}
				continue
			}
			if current.video != nil && frame.Codec != current.videoCodec {
				flush()
				if frame.FrameType.IsKeyframe() {
					current = newBuilder(frame, info)
				}
				continue
			}
			if frame.FrameType.IsKeyframe() && frame.DTS-current.startDTS >= s.cfg.Interval.Milliseconds() {
				flush()
				current = newBuilder(frame, info)
				continue
			}
			current.add(frame)
			if current.full(&s.cfg) {
				flush()
			}
			continue
		}

		if !s.cfg.Audio {
			continue
		}
		if current == nil {
			if audioOnly {
				current = newBuilder(frame, info)
			}
			continue
		}
		if current.audio != nil && frame.Codec != current.audioCodec {
			flush()
			if audioOnly {
				current = newBuilder(frame, info)
			}
			continue
		}
		if audioOnly && frame.DTS-current.startDTS >= s.cfg.Interval.Milliseconds() {
			flush()
			current = newBuilder(frame, info)
			continue
		}
		current.add(frame)
		if current.full(&s.cfg) {
			flush()
		}
	}
}

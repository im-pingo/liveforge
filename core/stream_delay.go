package core

import (
	"context"
	"math"
	"strings"
	"sync/atomic"

	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/im-pingo/liveforge/pkg/util"
)

const (
	// delayFramesPerSecondEstimate bounds the extra ring capacity reserved for
	// the configured output delay. Typical live streams carry 40-100 frames per
	// second across video and audio; 120 leaves headroom.
	delayFramesPerSecondEstimate = 120
	minDelayRingExtraFrames      = 256
	// outputDirectiveRetentionMS keeps an expired directive long enough for
	// delayed viewers to finish reading its DTS window before pruning.
	outputDirectiveRetentionMS = 5000
	maxOutputDirectives        = 256
)

// delayFrame records the live DTS of a frame written at a ring cursor so the
// delayed release cursor can advance once the frame is delay_ms behind live.
type delayFrame struct {
	cursor int64
	dts    int64
}

// outputDirectiveKind identifies a viewer-only output action.
type outputDirectiveKind uint8

const (
	outputDirectiveMute outputDirectiveKind = iota + 1
	outputDirectiveCut
)

// outputDirective is immutable except for resumeDTS, which is set atomically
// by the first viewer that observes the resuming keyframe.
type outputDirective struct {
	kind      outputDirectiveKind
	startDTS  int64
	endDTS    int64
	resumeDTS atomic.Int64
}

// delayRingSize returns the ring capacity needed to retain the configured
// output delay in addition to the base ring capacity.
func delayRingSize(baseRingSize, delayMS int) int {
	if delayMS <= 0 {
		return baseRingSize
	}
	extra := delayMS * delayFramesPerSecondEstimate / 1000
	if extra < minDelayRingExtraFrames {
		extra = minDelayRingExtraFrames
	}
	return baseRingSize + extra
}

// resetDelayStateLocked clears pending delay tracking and releases viewers at
// cursor. Caller must hold writeMu.
func (s *Stream) resetDelayStateLocked(cursor int64) {
	s.delayPending = s.delayPending[:0]
	s.delayHead = 0
	s.delayMaxDTS = math.MinInt64
	s.lastDTS.Store(math.MinInt64)
	s.delayRelease.Store(cursor)
}

// advanceDelayLocked appends the frame about to be written at pos and returns
// the new exclusive release cursor for delayed viewers. It must be called
// before ringBuffer.Write so a limited reader never sees a slot before its
// payload is stored. Caller must hold writeMu.
func (s *Stream) advanceDelayLocked(pos int64, frame *avframe.AVFrame) int64 {
	next := pos + 1
	if frame.DTS > s.lastDTS.Load() {
		s.lastDTS.Store(frame.DTS)
	}
	if s.config.DelayMS <= 0 {
		if len(s.delayPending) > 0 {
			s.delayPending = s.delayPending[:0]
			s.delayHead = 0
		}
		s.delayMaxDTS = math.MinInt64
		return next
	}
	s.delayPending = append(s.delayPending, delayFrame{cursor: pos, dts: frame.DTS})
	if s.delayMaxDTS == math.MinInt64 || frame.DTS > s.delayMaxDTS {
		s.delayMaxDTS = frame.DTS
	}
	threshold := s.delayMaxDTS - int64(s.config.DelayMS)
	for s.delayHead < len(s.delayPending) && s.delayPending[s.delayHead].dts <= threshold {
		s.delayHead++
	}
	release := next
	if s.delayHead < len(s.delayPending) {
		release = s.delayPending[s.delayHead].cursor
	}
	// Frames older than the ring's retained window are gone; never release a
	// cursor behind the oldest retained slot.
	if oldest := next - s.ringBuffer.Size(); release < oldest {
		release = oldest
	}
	if prev := s.delayRelease.Load(); release < prev {
		release = prev
	}
	if release > next {
		release = next
	}
	if s.delayHead == len(s.delayPending) {
		s.delayPending = s.delayPending[:0]
		s.delayHead = 0
	} else if s.delayHead >= 512 {
		n := copy(s.delayPending, s.delayPending[s.delayHead:])
		s.delayPending = s.delayPending[:n]
		s.delayHead = 0
	}
	return release
}

// releaseDelayLocked releases every frame of the closing generation so
// delayed readers can drain to the generation boundary. Caller must hold
// writeMu.
func (s *Stream) releaseDelayLocked() {
	s.delayPending = s.delayPending[:0]
	s.delayHead = 0
	s.delayMaxDTS = math.MinInt64
	s.delayRelease.Store(s.ringBuffer.WriteCursor())
	s.ringBuffer.Notify()
}

// ViewerSnapshot returns the startup snapshot used by viewer-facing protocols.
// With output delay configured, LiveCursor and ReplayFrames describe the
// delayed release position instead of the live write cursor. Internal
// consumers (recording, DVR, analysis, moderation) must keep using
// StartupSnapshot.
func (s *Stream) ViewerSnapshot() StreamStartupSnapshot {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.viewerSnapshotLocked()
}

func (s *Stream) viewerSnapshotLocked() StreamStartupSnapshot {
	if s.config.DelayMS <= 0 {
		snapshot := s.startupSnapshotLocked()
		snapshot.Viewer = true
		return snapshot
	}
	liveCursor := s.ringBuffer.WriteCursor()
	release := s.delayRelease.Load()
	if release < s.generationStartCursor {
		release = s.generationStartCursor
	}
	if release > liveCursor {
		release = liveCursor
	}
	replayFrames, sourceCursor := s.delayedReplayLocked(release)
	publisherID := ""
	if !isNilPublisher(s.publisher) {
		publisherID = s.publisher.ID()
	}
	return StreamStartupSnapshot{
		StreamInstanceID:      s.instanceID,
		Generation:            s.publisherGeneration,
		PublisherID:           publisherID,
		GenerationStartCursor: s.generationStartCursor,
		MediaInfo:             cloneMediaInfo(s.mediaInfo),
		VideoSequenceHeader:   s.videoSeqHeader,
		AudioSequenceHeader:   s.audioSeqHeader,
		ReplayFrames:          replayFrames,
		LiveCursor:            release,
		SourceCursor:          sourceCursor,
		GenerationDone:        s.generationDone,
		Ready:                 s.startupReady,
		Viewer:                true,
		Delayed:               true,
		audioCodecEpoch:       s.audioCodecEpoch,
		generationBoundary:    s.generationBoundary,
	}
}

// delayedReplayLocked returns the replay prefix ending at release that starts
// at the newest video keyframe at or before release. When no keyframe is
// available in the retained range it returns no replay and release as the
// source cursor. Caller must hold writeMu.
func (s *Stream) delayedReplayLocked(release int64) ([]*avframe.AVFrame, int64) {
	start := s.generationStartCursor
	if oldest := s.ringBuffer.WriteCursor() - s.ringBuffer.Size(); oldest > start {
		start = oldest
	}
	if release <= start {
		return nil, release
	}
	reader := s.ringBuffer.NewReaderAt(start)
	defer reader.Close()
	frames := make([]*avframe.AVFrame, 0, release-start)
	keyframeIndex := -1
	var keyframeCursor int64
	for cursor := start; cursor < release; cursor++ {
		read := reader.TryReadResult()
		if !read.OK || read.Overwritten != 0 || read.Value == nil {
			break
		}
		frame := read.Value
		if frame.MediaType.IsVideo() && frame.FrameType.IsKeyframe() {
			keyframeIndex = len(frames)
			keyframeCursor = cursor
		}
		if frame.FrameType != avframe.FrameTypeSequenceHeader {
			frames = append(frames, frame)
		}
	}
	if keyframeIndex < 0 {
		return nil, release
	}
	replay := frames[keyframeIndex:]
	if len(replay) == 0 {
		return nil, release
	}
	return replay, keyframeCursor
}

// ViewerReaderAt creates a ring reader for viewer-facing consumers. It applies
// the stream's output delay release cursor and viewer-only moderation
// directives (mute/cut). Internal consumers must keep reading from the live
// ring cursor instead.
func (s *Stream) ViewerReaderAt(pos int64) *util.RingReader[*avframe.AVFrame] {
	reader := s.ringBuffer.NewReaderAtWithLimit(pos, &s.delayRelease)
	reader.SetTransform(s.applyViewerOutput)
	return reader
}

// WaitForViewerStartup waits until the current generation is publishing and
// ready, then returns the viewer-facing snapshot.
func (s *Stream) WaitForViewerStartup(ctx context.Context) (StreamStartupSnapshot, bool) {
	for {
		if ctx.Err() != nil {
			return StreamStartupSnapshot{}, false
		}
		s.writeMu.Lock()
		s.mu.RLock()
		if s.state == StreamStatePublishing && s.startupReady {
			snapshot := s.viewerSnapshotLocked()
			s.mu.RUnlock()
			s.writeMu.Unlock()
			return snapshot, true
		}
		changed := s.startupStateChanged
		s.mu.RUnlock()
		s.writeMu.Unlock()

		select {
		case <-ctx.Done():
			return StreamStartupSnapshot{}, false
		case <-changed:
		}
	}
}

// LiveDTS returns the newest live media DTS observed in the current
// generation, or math.MinInt64 when no frame has been written yet.
func (s *Stream) LiveDTS() int64 {
	return s.lastDTS.Load()
}

// AddOutputDirective installs a viewer-only mute or cut directive for the DTS
// window [startDTS, endDTS). It returns false when the action or window is
// invalid. Directives never affect internal consumers (recording, DVR,
// analysis).
func (s *Stream) AddOutputDirective(action string, startDTS, endDTS int64) bool {
	var kind outputDirectiveKind
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "mute":
		kind = outputDirectiveMute
	case "cut":
		kind = outputDirectiveCut
	default:
		return false
	}
	if endDTS <= startDTS {
		return false
	}
	directive := &outputDirective{kind: kind, startDTS: startDTS, endDTS: endDTS}
	for {
		old := s.directives.Load()
		var next []*outputDirective
		if old != nil {
			next = append(next, (*old)...)
		}
		next = append(next, directive)
		next = s.pruneOutputDirectives(next)
		if len(next) > maxOutputDirectives {
			next = next[len(next)-maxOutputDirectives:]
		}
		if s.directives.CompareAndSwap(old, &next) {
			return true
		}
	}
}

// OutputDirectiveCount returns the number of active viewer output directives.
func (s *Stream) OutputDirectiveCount() int {
	directives := s.directives.Load()
	if directives == nil {
		return 0
	}
	return len(*directives)
}

func (s *Stream) pruneOutputDirectives(directives []*outputDirective) []*outputDirective {
	liveDTS := s.lastDTS.Load()
	if liveDTS == math.MinInt64 {
		return directives
	}
	kept := directives[:0]
	for _, directive := range directives {
		limit := directive.endDTS
		if directive.kind == outputDirectiveCut {
			if resume := directive.resumeDTS.Load(); resume > limit {
				limit = resume
			}
		}
		if liveDTS > limit+int64(s.config.DelayMS)+outputDirectiveRetentionMS {
			continue
		}
		kept = append(kept, directive)
	}
	return kept
}

// applyViewerOutput is the per-viewer RingReader transform that enforces
// moderation mute and cut directives without decoding.
func (s *Stream) applyViewerOutput(frame *avframe.AVFrame) (*avframe.AVFrame, bool) {
	if frame == nil {
		return nil, false
	}
	list := s.directives.Load()
	if list == nil {
		return frame, true
	}
	directives := *list
	if len(directives) == 0 {
		return frame, true
	}
	out := frame
	keep := true
	for _, directive := range directives {
		if frame.FrameType == avframe.FrameTypeSequenceHeader {
			continue
		}
		switch directive.kind {
		case outputDirectiveMute:
			if !frame.MediaType.IsAudio() || frame.DTS < directive.startDTS || frame.DTS >= directive.endDTS {
				continue
			}
			silence, ok := muteSilencePayload(frame)
			if !ok {
				keep = false
				continue
			}
			if out == frame {
				cloned := *frame
				out = &cloned
			}
			out.Payload = silence
		case outputDirectiveCut:
			if frame.DTS < directive.startDTS {
				continue
			}
			if resume := directive.resumeDTS.Load(); resume != 0 && frame.DTS >= resume {
				continue
			}
			if frame.MediaType.IsVideo() && frame.FrameType.IsKeyframe() && frame.DTS >= directive.endDTS {
				directive.resumeDTS.Store(frame.DTS)
				continue
			}
			keep = false
		}
	}
	if !keep {
		return nil, false
	}
	return out, true
}

// muteSilencePayload returns a pre-encoded silence payload for codecs with a
// well-defined silence representation. Codecs without one drop the frame so a
// viewer never receives an invalid payload.
func muteSilencePayload(frame *avframe.AVFrame) ([]byte, bool) {
	switch frame.Codec {
	case avframe.CodecG711A:
		payload := make([]byte, len(frame.Payload))
		for i := range payload {
			payload[i] = 0xD5
		}
		return payload, true
	case avframe.CodecG711U:
		payload := make([]byte, len(frame.Payload))
		for i := range payload {
			payload[i] = 0xFF
		}
		return payload, true
	case avframe.CodecOpus:
		// RFC 6716 canonical 20 ms silence frame.
		return []byte{0xF8, 0xFF, 0xFE}, true
	default:
		return nil, false
	}
}

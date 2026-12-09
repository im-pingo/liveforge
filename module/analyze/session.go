package analyze

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

// SessionInfo is the bounded operator view of one analysis session.
type SessionInfo struct {
	ID                  string    `json:"id"`
	StreamKey           string    `json:"stream_key"`
	Mode                string    `json:"mode"`
	Manual              bool      `json:"manual"`
	State               string    `json:"state"`
	PublisherID         string    `json:"publisher_id,omitempty"`
	StreamInstanceID    uint64    `json:"stream_instance_id"`
	PublisherGeneration uint64    `json:"publisher_generation"`
	StartedAt           time.Time `json:"started_at"`
	WindowsSent         uint64    `json:"windows_sent"`
	WindowsDropped      uint64    `json:"windows_dropped"`
	EventsReceived      uint64    `json:"events_received"`
	MediaBytes          uint64    `json:"media_bytes"`
	LastError           string    `json:"last_error,omitempty"`
}

// session taps one publisher generation until it stops. A continuity loss
// abandons the current window instead of bridging the gap, matching the
// repository's media-continuity rules.
type session struct {
	module      *Module
	stream      *core.Stream
	key         string
	id          string
	manual      bool
	publisherID string
	cfg         config.AnalyzeConfig

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	ready  chan struct{}
	onDone func()

	generation atomic.Uint64
	instanceID atomic.Uint64
	state      atomic.Value // string
	lastError  atomic.Value // string

	windowsSent    atomic.Uint64
	windowsDropped atomic.Uint64
	events         atomic.Uint64
	mediaBytes     atomic.Uint64
	startedAt      time.Time

	info     trackInfo
	streamer *streamSession
}

func newSession(m *Module, stream *core.Stream, key, publisherID string, generation uint64, cfg config.AnalyzeConfig) *session {
	ctx, cancel := context.WithCancel(m.ctx)
	s := &session{
		module:      m,
		stream:      stream,
		key:         key,
		id:          newSessionID(),
		publisherID: publisherID,
		cfg:         cfg,
		ctx:         ctx,
		cancel:      cancel,
		done:        make(chan struct{}),
		ready:       make(chan struct{}),
		startedAt:   time.Now(),
	}
	s.generation.Store(generation)
	s.state.Store("starting")
	s.lastError.Store("")
	return s
}

func newSessionID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "ana_" + strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return "ana_" + hex.EncodeToString(b[:])
}

func sessionMode(cfg config.AnalyzeConfig) string {
	if strings.EqualFold(strings.TrimSpace(cfg.Mode), "stream") {
		return "stream"
	}
	return "jobs"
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

func (s *session) setState(state string) {
	s.state.Store(state)
}

func (s *session) noteError(message string) {
	if message == "" {
		return
	}
	s.lastError.Store(truncateRunes(message, 512))
}

func (s *session) snapshotInfo() SessionInfo {
	state, _ := s.state.Load().(string)
	lastErr, _ := s.lastError.Load().(string)
	return SessionInfo{
		ID:                  s.id,
		StreamKey:           s.key,
		Mode:                sessionMode(s.cfg),
		Manual:              s.manual,
		State:               state,
		PublisherID:         s.publisherID,
		StreamInstanceID:    s.instanceID.Load(),
		PublisherGeneration: s.generation.Load(),
		StartedAt:           s.startedAt,
		WindowsSent:         s.windowsSent.Load(),
		WindowsDropped:      s.windowsDropped.Load(),
		EventsReceived:      s.events.Load(),
		MediaBytes:          s.mediaBytes.Load(),
		LastError:           lastErr,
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
	expected := s.generation.Load()
	if expected != 0 && snapshot.Generation != expected {
		return
	}
	s.generation.Store(snapshot.Generation)
	s.instanceID.Store(snapshot.StreamInstanceID)

	s.info = trackInfo{
		VideoSequenceHeader: snapshot.MediaInfo.VideoSequenceHeader,
		AudioSequenceHeader: snapshot.MediaInfo.AudioSequenceHeader,
		SampleRate:          snapshot.MediaInfo.SampleRate,
		Channels:            snapshot.MediaInfo.Channels,
		VideoCodec:          snapshot.MediaInfo.VideoCodec,
		AudioCodec:          snapshot.MediaInfo.AudioCodec,
	}
	// An audio-only source must still be analyzed when video is enabled in
	// policy; it simply has no keyframe to wait for.
	audioOnly := !s.cfg.Video || !snapshot.MediaInfo.HasVideo()

	if sessionMode(s.cfg) == "stream" {
		s.streamer = newStreamSession(s, s.startMessage())
		s.streamer.start()
		defer func() {
			s.streamer.stop()
			s.streamer.wait()
		}()
	}

	reader := s.stream.RingBuffer().NewReaderAt(snapshot.LiveCursor)
	defer reader.Close()
	s.setState("running")
	close(s.ready)

	var current *builder
	flush := func() {
		if current == nil {
			return
		}
		j := current.build(uuid.NewString(), s.key, s.publisherID, s.instanceID.Load(), s.generation.Load())
		current = nil
		s.emitWindow(j)
	}
	processFrame := func(frame *avframe.AVFrame) {
		if frame == nil {
			return
		}
		if frame.FrameType == avframe.FrameTypeSequenceHeader {
			return
		}
		if frame.MediaType.IsVideo() {
			if !s.cfg.Video || !snapshot.MediaInfo.HasVideo() {
				return
			}
			if current == nil {
				if frame.FrameType.IsKeyframe() {
					current = newBuilder(frame, s.info)
				}
				return
			}
			if current.video != nil && frame.Codec != current.videoCodec {
				flush()
				if frame.FrameType.IsKeyframe() {
					current = newBuilder(frame, s.info)
				}
				return
			}
			if frame.FrameType.IsKeyframe() && frame.DTS-current.startDTS >= s.cfg.Interval.Milliseconds() {
				flush()
				current = newBuilder(frame, s.info)
				return
			}
			current.add(frame)
			if current.full(&s.cfg) {
				flush()
			}
			return
		}

		if !s.cfg.Audio {
			return
		}
		if current == nil {
			if audioOnly {
				current = newBuilder(frame, s.info)
			}
			return
		}
		if current.audio != nil && frame.Codec != current.audioCodec {
			flush()
			if audioOnly {
				current = newBuilder(frame, s.info)
			}
			return
		}
		if audioOnly && frame.DTS-current.startDTS >= s.cfg.Interval.Milliseconds() {
			flush()
			current = newBuilder(frame, s.info)
			return
		}
		current.add(frame)
		if current.full(&s.cfg) {
			flush()
		}
	}

	// Backfill the cached GOP that precedes the live cursor so a session that
	// starts mid-GOP still begins on a keyframe with decoder context.
	for _, frame := range snapshot.ReplayFrames {
		processFrame(frame)
	}
	if s.ctx.Err() != nil {
		flush()
		return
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
		if !s.stream.IsPublisherGeneration(s.generation.Load()) {
			flush()
			return
		}
		processFrame(frame)
	}
}

// emitWindow routes one finished window to the configured transport. Stream
// windows are counted when actually written, so a disconnected backend shows
// up as queue drops rather than false sends.
func (s *session) emitWindow(j *job) {
	if j == nil || !j.hasMedia() {
		return
	}
	if s.streamer != nil {
		if !s.streamer.enqueue(j) {
			s.windowsDropped.Add(1)
			s.module.streamWindowsDropped.Add(1)
		}
		return
	}
	if s.module.enqueue(j) {
		s.windowsSent.Add(1)
		if j.MediaBytes > 0 {
			s.mediaBytes.Add(uint64(j.MediaBytes)) // #nosec G115 -- MediaBytes sums non-negative frame payload sizes.
		}
		return
	}
	s.windowsDropped.Add(1)
}

func (s *session) startMessage() *streamStart {
	msg := &streamStart{
		Type:                "start",
		SchemaVersion:       streamSchemaVersion,
		SessionID:           s.id,
		StreamKey:           s.key,
		PublisherID:         s.publisherID,
		StreamInstanceID:    s.instanceID.Load(),
		PublisherGeneration: s.generation.Load(),
		IntervalMS:          s.cfg.Interval.Milliseconds(),
		Video:               s.cfg.Video,
		Audio:               s.cfg.Audio,
		SampleRate:          s.info.SampleRate,
		Channels:            s.info.Channels,
	}
	if s.info.VideoCodec != 0 {
		msg.VideoCodec = s.info.VideoCodec.String()
	}
	if s.info.AudioCodec != 0 {
		msg.AudioCodec = s.info.AudioCodec.String()
	}
	if len(s.info.VideoSequenceHeader) > 0 {
		msg.VideoSequenceHeaderB64 = encodeBase64(s.info.VideoSequenceHeader)
	}
	if len(s.info.AudioSequenceHeader) > 0 {
		msg.AudioSequenceHeaderB64 = encodeBase64(s.info.AudioSequenceHeader)
	}
	return msg
}

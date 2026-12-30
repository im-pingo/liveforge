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

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/tracing"
)

// SessionInfo is the bounded operator view of one analysis session.
type SessionInfo = core.AnalyzeSession

// sessionOptions carries session identity and lifetime settings that are not
// part of the analysis policy.
type sessionOptions struct {
	backend  string
	trigger  string
	manual   bool
	duration time.Duration
}

// session taps one publisher generation until it stops or its bounded
// lifetime expires. A continuity loss abandons the current window instead of
// bridging the gap, matching the repository's media-continuity rules.
type session struct {
	module      *Module
	stream      *core.Stream
	key         string
	id          string
	backend     string
	trigger     string
	manual      bool
	publisherID string
	cfg         config.AnalyzeConfig
	policy      samplingPolicy
	expiresAt   time.Time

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
	windowsSkipped atomic.Uint64
	events         atomic.Uint64
	mediaBytes     atomic.Uint64
	decodeErrors   atomic.Uint64
	startedAt      time.Time

	info     trackInfo
	streamer *streamSession
}

func newSession(m *Module, stream *core.Stream, key, publisherID string, generation uint64, cfg config.AnalyzeConfig, opts sessionOptions) (*session, error) {
	policy, err := newSamplingPolicy(cfg)
	if err != nil {
		return nil, err
	}
	var (
		ctx       context.Context
		cancel    context.CancelFunc
		expiresAt time.Time
	)
	if opts.duration > 0 {
		ctx, cancel = context.WithTimeout(m.ctx, opts.duration)
		expiresAt = time.Now().Add(opts.duration)
	} else {
		ctx, cancel = context.WithCancel(m.ctx)
	}
	backend := strings.TrimSpace(opts.backend)
	if backend == "" {
		backend = config.DefaultAnalyzeBackend
	}
	trigger := strings.TrimSpace(opts.trigger)
	if trigger == "" {
		trigger = "manual"
	}
	s := &session{
		module:      m,
		stream:      stream,
		key:         key,
		id:          newSessionID(),
		backend:     backend,
		trigger:     trigger,
		manual:      opts.manual,
		publisherID: publisherID,
		cfg:         cfg,
		policy:      policy,
		expiresAt:   expiresAt,
		ctx:         ctx,
		cancel:      cancel,
		done:        make(chan struct{}),
		ready:       make(chan struct{}),
		startedAt:   time.Now(),
	}
	s.generation.Store(generation)
	s.state.Store("starting")
	s.lastError.Store("")
	return s, nil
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
	info := SessionInfo{
		ID:                  s.id,
		StreamKey:           s.key,
		Backend:             s.backend,
		Trigger:             s.trigger,
		Mode:                sessionMode(s.cfg),
		Manual:              s.manual,
		State:               state,
		Sampling:            s.policy.samplingLabel(),
		Format:              s.policy.format,
		AudioFormat:         s.policy.audioFormat,
		VAD:                 s.policy.vad,
		PublisherID:         s.publisherID,
		StreamInstanceID:    s.instanceID.Load(),
		PublisherGeneration: s.generation.Load(),
		StartedAt:           s.startedAt,
		WindowsSent:         s.windowsSent.Load(),
		WindowsDropped:      s.windowsDropped.Load(),
		WindowsSkipped:      s.windowsSkipped.Load(),
		EventsReceived:      s.events.Load(),
		MediaBytes:          s.mediaBytes.Load(),
		DecodeErrors:        s.decodeErrors.Load(),
		LastError:           lastErr,
	}
	if !s.expiresAt.IsZero() {
		expires := s.expiresAt
		info.ExpiresAt = &expires
	}
	return info
}

func (s *session) run() {
	defer close(s.done)
	if s.onDone != nil {
		defer s.onDone()
	}
	defer s.cancel()
	var span *tracing.Span
	if tracing.Enabled() {
		_, span = tracing.Start(context.Background(), tracing.SpanKindInternal, "ai.analyze.session",
			tracing.String("ai.session.id", s.id),
			tracing.String("ai.session.backend", s.backend),
			tracing.String("ai.session.trigger", s.trigger),
			tracing.String("stream.key", s.key),
		)
		defer func() {
			span.SetAttribute("ai.session.windows_sent", int64(s.windowsSent.Load()))       // #nosec G115 -- bounded by session lifetime.
			span.SetAttribute("ai.session.windows_dropped", int64(s.windowsDropped.Load())) // #nosec G115 -- bounded by session lifetime.
			span.SetAttribute("ai.session.events", int64(s.events.Load()))                  // #nosec G115 -- bounded by session lifetime.
			if lastErr, _ := s.lastError.Load().(string); lastErr != "" {
				span.SetAttribute("ai.session.last_error", lastErr)
				span.SetStatusError(lastErr)
			}
			span.End()
		}()
	}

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
	assembler := newAssembler(s, s.info, snapshot.MediaInfo.HasVideo())
	defer assembler.close()
	s.setState("running")
	close(s.ready)

	// Backfill the cached GOP that precedes the live cursor so a session that
	// starts mid-GOP still begins on a keyframe with decoder context.
	for _, frame := range snapshot.ReplayFrames {
		assembler.processFrame(frame)
	}
	if s.ctx.Err() != nil {
		assembler.flush()
		return
	}

	for {
		frame, ok, err := core.ReadFrameContext(s.ctx, reader)
		if err != nil {
			if errors.Is(err, core.ErrReaderOverwritten) {
				s.module.overwrites.Add(1)
				assembler.resetWindow()
				continue
			}
			if s.ctx.Err() != nil {
				return
			}
			slog.Warn("analysis reader stopped", "module", "analyze", "stream", s.key, "error", err)
			return
		}
		if !ok {
			if s.ctx.Err() == nil {
				assembler.flush()
			}
			return
		}
		if !s.stream.IsPublisherGeneration(s.generation.Load()) {
			assembler.flush()
			return
		}
		assembler.processFrame(frame)
	}
}

// emitWindow routes one finished window to the configured transport. Stream
// windows are counted when actually written, so a disconnected backend shows
// up as queue drops rather than false sends.
func (s *session) emitWindow(j *job) {
	if j == nil || !j.hasMedia() {
		return
	}
	j.SessionID = s.id
	j.Backend = s.backend
	j.Sampling = s.policy.samplingLabel()
	j.Format = s.policy.format
	j.AudioFormat = s.policy.audioFormat
	j.endpoint = strings.TrimSpace(s.cfg.Endpoint)
	j.headers = s.cfg.Headers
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
			s.mediaBytes.Add(uint64(j.MediaBytes)) // #nosec G115 -- MediaBytes sums non-negative payload sizes.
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
		Backend:             s.backend,
		Sampling:            s.policy.samplingLabel(),
		Format:              s.policy.format,
		AudioFormat:         s.policy.audioFormat,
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
	if s.policy.format == config.AnalyzeFormatJPEG {
		msg.VideoCodec = jpegCodecName
		msg.VideoSequenceHeaderB64 = ""
	}
	if s.policy.audioFormat == config.AnalyzeAudioFormatPCM16K {
		msg.AudioCodec = pcm16kCodecName
		msg.AudioSequenceHeaderB64 = ""
		msg.SampleRate = pcm16kSampleRate
		msg.Channels = pcm16kChannels
	}
	return msg
}

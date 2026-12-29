package dvr

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/internal/localfs"
	"github.com/im-pingo/liveforge/internal/objectstore"
	"github.com/im-pingo/liveforge/pkg/audiocodec"
	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/im-pingo/liveforge/pkg/muxer/ts"
	"github.com/im-pingo/liveforge/pkg/util"
)

// Session manages DVR segment writing for a single stream.
type Session struct {
	streamKey   string
	stream      *core.Stream
	snapshot    core.StreamStartupSnapshot
	snapshotMu  sync.RWMutex
	publisherID string
	cfg         config.DVRConfig
	index       *SegmentIndex
	segDir      string
	storage     *dvrStorage
	dir         *localfs.Dir

	muxer       *ts.Muxer
	segFile     segmentFile
	segPending  *localfs.Pending
	segFinal    string
	segStartDTS int64
	lastDTS     int64
	segSeqNum   int
	wallStart   time.Time

	videoSeq   []byte
	audioSeq   []byte
	videoCodec avframe.CodecType
	audioCodec avframe.CodecType
	audioOnly  bool

	reader      *util.RingReader[*avframe.AVFrame]
	done        chan struct{}
	finished    chan struct{}
	lifecycle   atomic.Uint32
	runMu       sync.Mutex
	runStarted  bool
	closeCalled bool
	finishOnce  sync.Once
	storageOnce sync.Once
	storageErr  error
	startedAt   time.Time
	lastError   atomic.Pointer[string]
	metrics     *DVRMetrics
	wrapSegment func(segmentFile) segmentFile

	objects   dvrObjectBackend
	uploadSem chan struct{}
	uploadWG  sync.WaitGroup
}

// startupSnapshot returns the session's immutable startup view.
func (s *Session) startupSnapshot() core.StreamStartupSnapshot {
	s.snapshotMu.RLock()
	defer s.snapshotMu.RUnlock()
	return s.snapshot
}

// setStartupSnapshot publishes a refreshed startup view; it is read by
// publish-event matching on the module goroutine.
func (s *Session) setStartupSnapshot(snapshot core.StreamStartupSnapshot) {
	s.snapshotMu.Lock()
	s.snapshot = snapshot
	s.snapshotMu.Unlock()
}

type segmentFile interface {
	Write([]byte) (int, error)
	Sync() error
	Close() error
	Name() string
}

const (
	sessionActive uint32 = iota
	sessionStopping
	sessionStopped
)

// NewSession creates a DVR session for the given stream.
func NewSession(streamKey string, stream *core.Stream, cfg config.DVRConfig, existingIndex *SegmentIndex, startSeq int) (*Session, error) {
	return newSession(streamKey, stream, cfg, existingIndex, startSeq, nil)
}

func newSession(streamKey string, stream *core.Stream, cfg config.DVRConfig, existingIndex *SegmentIndex, startSeq int, metrics *DVRMetrics) (*Session, error) {
	storage, err := newDVRStorage(cfg.Path)
	if err != nil {
		return nil, err
	}
	snapshot := stream.StartupSnapshot()
	session, err := newSessionWithStorage(streamKey, stream, snapshot, cfg, existingIndex, startSeq, metrics, storage, nil)
	if err != nil {
		_ = storage.Close()
		return nil, err
	}
	session.storage = storage
	return session, nil
}

func newSessionWithStorage(streamKey string, stream *core.Stream, snapshot core.StreamStartupSnapshot, cfg config.DVRConfig, existingIndex *SegmentIndex, startSeq int, metrics *DVRMetrics, storage dvrDirectoryStore, existingDir *localfs.Dir) (*Session, error) {
	if !validStreamKey(streamKey) {
		return nil, fmt.Errorf("dvr: invalid stream key")
	}
	dir := existingDir
	segDir := resolvePath(cfg.Path, streamKey)
	if dir == nil {
		var err error
		dir, segDir, err = storage.openStreamDir(cfg.Path, streamKey)
		if err != nil {
			return nil, err
		}
	}

	if metrics == nil {
		metrics = &DVRMetrics{}
	}
	var objects dvrObjectBackend
	if provider, ok := storage.(dvrObjectProvider); ok {
		objects = provider.dvrObjects()
	}
	var remote []objectstore.Info
	var remoteErr error
	if objects != nil {
		listCtx, cancelList := context.WithTimeout(context.Background(), dvrObjectListTimeout)
		remote, remoteErr = objects.listSegments(listCtx, streamKey)
		cancelList()
	}
	idx := existingIndex
	recoveredPartials := 0
	if idx == nil {
		var err error
		idx, startSeq, recoveredPartials, err = rebuildSegmentIndex(dir, segDir, cfg.SegmentDuration, startSeq, remote)
		if err != nil {
			if existingDir == nil {
				_ = dir.Close()
			}
			return nil, err
		}
	}

	session := &Session{
		streamKey:   streamKey,
		stream:      stream,
		snapshot:    snapshot,
		cfg:         cfg,
		index:       idx,
		segDir:      segDir,
		dir:         dir,
		segStartDTS: -1,
		lastDTS:     -1,
		segSeqNum:   startSeq,
		done:        make(chan struct{}),
		finished:    make(chan struct{}),
		startedAt:   time.Now().UTC(),
		metrics:     metrics,
		objects:     objects,
	}
	if objects != nil {
		session.uploadSem = make(chan struct{}, dvrSegmentUploadConcurrency)
	}
	if recoveredPartials > 0 {
		metrics.writeFailures.Add(uint64(recoveredPartials))
		session.setLastError(fmt.Errorf("dvr: recovered %d crash partial segment(s)", recoveredPartials))
	}
	if remoteErr != nil {
		session.setLastError(remoteErr)
	}
	if objects != nil && idx != nil {
		session.resumePendingUploads()
	}
	return session, nil
}

// resumePendingUploads re-queues local segments that never reached the object
// store before a restart. Local files are removed only after a successful
// upload, so any remaining local segment is pending.
func (s *Session) resumePendingUploads() {
	for _, segment := range s.index.Segments() {
		if _, err := s.dir.Stat(segment.Filename); err != nil {
			continue
		}
		s.enqueueUpload(segment.Filename)
	}
}

// Run starts the DVR segment writing loop. Blocks until Stop or stream closes.
func (s *Session) Run() {
	s.runMu.Lock()
	if s.runStarted {
		s.runMu.Unlock()
		return
	}
	s.runStarted = true
	closeCalled := s.closeCalled
	s.runMu.Unlock()
	if closeCalled {
		s.finish()
		return
	}
	defer s.finish()
	readCtx, cancelRead := context.WithCancel(context.Background())
	defer cancelRead()
	go func() {
		select {
		case <-s.done:
			cancelRead()
		case <-readCtx.Done():
		}
	}()
	snapshot := s.startupSnapshot()
	if snapshot.Generation != 0 && !s.stream.IsPublisherGeneration(snapshot.Generation) {
		if _, ended := snapshot.GenerationEndCursor(); !ended {
			return
		}
	}
	if snapshot.Generation != 0 && !snapshot.Ready {
		readySnapshot, ok := waitDVRStartup(readCtx, s.stream, snapshot)
		if !ok {
			return
		}
		snapshot = readySnapshot
		s.setStartupSnapshot(snapshot)
	}
	s.videoCodec = snapshot.MediaInfo.VideoCodec
	s.audioCodec = snapshot.MediaInfo.AudioCodec
	s.audioOnly = snapshot.MediaInfo.VideoCodec == 0
	allowUndeclaredTracks := snapshot.Generation == 0 &&
		snapshot.MediaInfo.VideoCodec == 0 && snapshot.MediaInfo.AudioCodec == 0
	transcodedAudio := false
	var releaseInput func()
	releaseInput = func() {}
	if s.audioCodec != 0 && !isDVRSupportedAudio(s.audioCodec) {
		if tm := s.stream.TranscodeManager(); tm != nil &&
			audiocodec.Global().CanTranscode(s.audioCodec, avframe.CodecAAC) &&
			len(audiocodec.Global().SequenceHeader(avframe.CodecAAC)) > 0 {
			reader, release, err := tm.GetOrCreateReaderAtFromHistory(avframe.CodecAAC, snapshot)
			if err == nil {
				s.reader = reader
				releaseInput = release
				s.audioCodec = avframe.CodecAAC
				s.audioSeq = append([]byte(nil), audiocodec.Global().SequenceHeader(avframe.CodecAAC)...)
				transcodedAudio = true
			} else {
				slog.Warn("dvr: audio transcode unavailable", "stream", s.streamKey, "codec", s.audioCodec, "error", err)
			}
		}
		if !transcodedAudio {
			// Keep DVR segments playable as video-only when optional audio
			// transcoding is not installed.
			s.audioCodec = 0
			s.audioSeq = nil
		}
	}
	defer releaseInput()
	if vsh := snapshot.VideoSequenceHeader; vsh != nil {
		s.videoSeq = append([]byte(nil), vsh.Payload...)
	}
	if ash := snapshot.AudioSequenceHeader; ash != nil && ash.Codec == s.audioCodec {
		s.audioSeq = append([]byte(nil), ash.Payload...)
	}
	generationCtx, cancelGeneration := context.WithCancel(readCtx)
	defer cancelGeneration()
	go func() {
		select {
		case <-snapshot.GenerationDone:
			cancelGeneration()
		case <-generationCtx.Done():
		}
	}()

	if !transcodedAudio {
		for _, frame := range snapshot.ReplayFrames {
			if snapshot.Generation != 0 && !s.stream.IsPublisherGeneration(snapshot.Generation) {
				if _, ended := snapshot.GenerationEndCursor(); !ended {
					return
				}
			}
			if !dvrFrameAccepted(frame, s.videoCodec, s.audioCodec, allowUndeclaredTracks) {
				continue
			}
			s.processFrame(frame)
		}
	}
	if s.reader == nil {
		s.reader = s.stream.RingBuffer().NewReaderAt(snapshot.LiveCursor)
	}

	for {
		frame, ok, readErr := core.ReadFrameContext(generationCtx, s.reader)
		if readErr != nil {
			s.setLastError(readErr)
			s.closeSegment(true)
			return
		}
		if !ok {
			if transcodedAudio {
				s.drainTranscodedGenerationTail(snapshot, allowUndeclaredTracks)
			} else {
				s.drainSourceGenerationTail(snapshot, allowUndeclaredTracks)
			}
			return
		}
		if snapshot.Generation != 0 && !s.stream.IsPublisherGeneration(snapshot.Generation) {
			endCursor, ended := snapshot.GenerationEndCursor()
			if !ended || (!transcodedAudio && s.reader.ReadCursor() > endCursor) {
				return
			}
		}
		if !dvrFrameAccepted(frame, s.videoCodec, s.audioCodec, allowUndeclaredTracks) {
			continue
		}
		s.processFrame(frame)
	}
}

func (s *Session) drainTranscodedGenerationTail(snapshot core.StreamStartupSnapshot, allowUndeclaredTracks bool) {
	if s.reader == nil {
		return
	}
	_, ended := snapshot.GenerationEndCursor()
	if !ended {
		return
	}
	waitCtx, cancelWait := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelWait()
	for {
		frame, ok, readErr := core.ReadFrameContext(waitCtx, s.reader)
		if readErr != nil {
			s.setLastError(readErr)
			s.closeSegment(true)
			return
		}
		if !ok {
			return
		}
		if !dvrFrameAccepted(frame, s.videoCodec, s.audioCodec, allowUndeclaredTracks) {
			continue
		}
		s.processFrame(frame)
	}
}

func (s *Session) drainSourceGenerationTail(snapshot core.StreamStartupSnapshot, allowUndeclaredTracks bool) {
	if s.reader == nil {
		return
	}
	endCursor, ended := snapshot.GenerationEndCursor()
	if !ended {
		return
	}
	for s.reader.ReadCursor() < endCursor {
		frame, ok, readErr := core.TryReadFrame(s.reader)
		if readErr != nil {
			s.setLastError(readErr)
			s.closeSegment(true)
			return
		}
		if !ok || s.reader.ReadCursor() > endCursor {
			return
		}
		if !dvrFrameAccepted(frame, s.videoCodec, s.audioCodec, allowUndeclaredTracks) {
			continue
		}
		s.processFrame(frame)
	}
}

func waitDVRStartup(ctx context.Context, stream *core.Stream, pending core.StreamStartupSnapshot) (core.StreamStartupSnapshot, bool) {
	if pending.Generation == 0 || pending.GenerationDone == nil || pending.PublisherID == "" {
		return core.StreamStartupSnapshot{}, false
	}
	if pending.Ready {
		return pending, stream.IsPublisherGeneration(pending.Generation)
	}

	waitCtx, cancel := context.WithCancel(ctx)
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		select {
		case <-pending.GenerationDone:
			cancel()
		case <-waitCtx.Done():
		}
	}()
	snapshot, ok := stream.WaitForStartup(waitCtx)
	cancel()
	<-watcherDone
	if !ok || snapshot.Generation != pending.Generation || snapshot.PublisherID != pending.PublisherID {
		return core.StreamStartupSnapshot{}, false
	}
	return snapshot, stream.IsPublisherGeneration(snapshot.Generation)
}

func isDVRSupportedAudio(codec avframe.CodecType) bool {
	return codec == avframe.CodecAAC || codec == avframe.CodecMP3
}

func dvrFrameAccepted(frame *avframe.AVFrame, videoCodec, audioCodec avframe.CodecType, allowUndeclaredTracks bool) bool {
	if frame == nil {
		return false
	}
	if frame.MediaType.IsVideo() {
		if allowUndeclaredTracks && frame.FrameType == avframe.FrameTypeSequenceHeader {
			return true
		}
		return videoCodec != 0 && frame.Codec == videoCodec
	}
	if frame.MediaType.IsAudio() {
		if allowUndeclaredTracks && frame.FrameType == avframe.FrameTypeSequenceHeader {
			return true
		}
		return audioCodec != 0 && frame.Codec == audioCodec
	}
	return false
}

func (s *Session) finish() {
	s.finishOnce.Do(func() {
		s.closeSegment(false)
		s.uploadWG.Wait()
		s.lifecycle.Store(sessionStopped)
		if s.storage != nil {
			_ = s.closeStorage()
		}
		close(s.finished)
	})
}

// Wait blocks until Run has finalized the current segment.
func (s *Session) Wait() { <-s.finished }

func (s *Session) WaitUntil(deadline time.Time) bool {
	remaining := time.Until(deadline)
	if remaining <= 0 {
		select {
		case <-s.finished:
			return true
		default:
			return false
		}
	}
	timer := time.NewTimer(remaining)
	defer timer.Stop()
	select {
	case <-s.finished:
		return true
	case <-timer.C:
		return false
	}
}

func (s *Session) processFrame(frame *avframe.AVFrame) {
	if frame.FrameType == avframe.FrameTypeSequenceHeader {
		if frame.MediaType.IsVideo() {
			s.videoSeq = append([]byte(nil), frame.Payload...)
			s.videoCodec = frame.Codec
		} else if frame.MediaType.IsAudio() {
			s.audioSeq = append([]byte(nil), frame.Payload...)
			s.audioCodec = frame.Codec
		}
		return
	}

	if s.muxer == nil {
		s.muxer = ts.NewMuxer(s.videoCodec, s.audioCodec, s.videoSeq, s.audioSeq)
	}

	shouldRotate := frame.MediaType.IsVideo() && frame.FrameType.IsKeyframe() && s.shouldSplit()
	if s.audioOnly && frame.MediaType.IsAudio() {
		shouldRotate = s.shouldSplit()
	}
	if s.segFile == nil || shouldRotate {
		s.closeSegment(false)
		s.openSegment()
	}

	data := s.muxer.WriteFrame(frame)
	if data != nil && s.segFile != nil {
		if err := s.writeSegment(data); err != nil {
			s.setLastError(err)
			s.metrics.writeFailures.Add(1)
			s.closeSegment(true)
			return
		}
	}

	if s.segStartDTS < 0 {
		s.segStartDTS = frame.DTS
	}
	s.lastDTS = frame.DTS
}

func (s *Session) shouldSplit() bool {
	if s.segStartDTS < 0 {
		return false
	}
	dur := s.cfg.SegmentDuration
	if dur <= 0 {
		dur = 6 * time.Second
	}
	elapsed := time.Duration(s.lastDTS-s.segStartDTS) * time.Millisecond
	return elapsed >= dur
}

func (s *Session) openSegment() {
	filename := fmt.Sprintf("seg_%06d.ts", s.segSeqNum)
	for {
		if _, err := s.dir.Stat(filename); errors.Is(err, localfs.ErrNotFound) {
			break
		} else if err != nil {
			s.setLastError(err)
			s.metrics.writeFailures.Add(1)
			return
		}
		s.segSeqNum++
		filename = fmt.Sprintf("seg_%06d.ts", s.segSeqNum)
	}
	partialName := filename + ".partial"
	if _, err := s.dir.Stat(partialName); err == nil {
		stamp := time.Now().UnixNano()
		if _, err := s.dir.MoveToUnique(partialName, func(attempt int) string {
			return fmt.Sprintf("%s.orphan-%d.failed", filename, stamp+int64(attempt))
		}); err != nil {
			s.setLastError(err)
			s.metrics.writeFailures.Add(1)
			return
		}
		s.setLastError(fmt.Errorf("dvr: preserved orphan partial segment"))
		s.metrics.writeFailures.Add(1)
	} else if !errors.Is(err, localfs.ErrNotFound) {
		s.setLastError(err)
		s.metrics.writeFailures.Add(1)
		return
	}

	pending, err := s.dir.CreatePending(partialName, 0644)
	if err != nil {
		slog.Error("dvr: create segment", "stream", s.streamKey, "error", err)
		s.setLastError(err)
		s.metrics.writeFailures.Add(1)
		return
	}

	file := segmentFile(pending.File)
	if s.wrapSegment != nil {
		file = s.wrapSegment(file)
	}
	s.segFile = file
	s.segPending = pending
	s.segFinal = filename
	s.wallStart = time.Now()
	s.segStartDTS = -1
}

func (s *Session) closeSegment(failed bool) {
	if s.segFile == nil {
		return
	}
	if !failed {
		if err := s.segFile.Sync(); err != nil {
			failed = true
			s.setLastError(err)
			s.metrics.writeFailures.Add(1)
		}
	}
	if err := s.segFile.Close(); err != nil && !failed {
		failed = true
		s.setLastError(err)
		s.metrics.writeFailures.Add(1)
	}
	if failed {
		s.preservePending("write")
		s.segSeqNum++
		s.resetSegment()
		return
	}
	if err := s.segPending.PublishAs(s.segFinal); err != nil {
		s.setLastError(err)
		s.metrics.writeFailures.Add(1)
		s.preservePending("publish")
		s.segSeqNum++
		s.resetSegment()
		return
	}

	dur := float64(0)
	if s.segStartDTS >= 0 && s.lastDTS > s.segStartDTS {
		dur = float64(s.lastDTS-s.segStartDTS) / 1000.0
	}

	info, _ := s.segPending.StatSibling(s.segFinal)
	size := int64(0)
	if info != nil {
		size = info.Size()
	}

	filename := s.segFinal
	s.index.Add(Segment{
		SeqNum:    s.segSeqNum,
		StartTime: s.wallStart,
		StartDTS:  s.segStartDTS,
		Duration:  dur,
		Filename:  filename,
		Size:      size,
		DiskPath:  filepath.Join(s.segDir, filename),
	})
	s.metrics.segmentsWritten.Add(1)
	if size > 0 {
		s.metrics.segmentBytes.Add(uint64(size))
	}
	if s.objects != nil {
		s.enqueueUpload(filename)
	}

	s.segSeqNum++
	s.resetSegment()
}

func (s *Session) preservePending(label string) {
	stamp := time.Now().UnixNano()
	if _, err := s.segPending.PreserveAs(func(attempt int) string {
		return fmt.Sprintf("%s.%s-%d.failed", s.segFinal, label, stamp+int64(attempt))
	}); err != nil {
		s.setLastError(err)
	}
}

func (s *Session) resetSegment() {
	_ = s.segPending.Close()
	s.segFile = nil
	s.segPending = nil
	s.segFinal = ""
	s.segStartDTS = -1
}

func (s *Session) writeSegment(data []byte) error {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		n, err := s.segFile.Write(data)
		if err == nil && n == len(data) {
			return nil
		}
		if n > 0 {
			return fmt.Errorf("dvr: partial segment write: %d/%d", n, len(data))
		}
		if err == nil {
			err = fmt.Errorf("dvr: short segment write")
		}
		lastErr = err
		if attempt < 2 {
			s.metrics.writeRetries.Add(1)
		}
	}
	return fmt.Errorf("dvr: write segment after 3 attempts: %w", lastErr)
}

func (s *Session) setLastError(err error) {
	if err == nil {
		return
	}
	message := err.Error()
	s.lastError.Store(&message)
}

func (s *Session) Status() SessionStatus {
	status := SessionStatus{StreamKey: s.streamKey, Live: s.IsLive(), StartedAt: s.startedAt, Metrics: s.metrics.Snapshot()}
	if last := s.lastError.Load(); last != nil {
		status.LastError = *last
	}
	return status
}

// Stop signals the session to exit its write loop.
func (s *Session) Stop() {
	if !s.lifecycle.CompareAndSwap(sessionActive, sessionStopping) {
		return
	}
	select {
	case <-s.done:
	default:
		close(s.done)
	}
}

// Close stops the session, waits for finalization when Run has started, and
// releases any storage boundary owned by this standalone session.
func (s *Session) Close() error {
	s.runMu.Lock()
	s.closeCalled = true
	started := s.runStarted
	s.runMu.Unlock()
	s.Stop()
	if started {
		s.Wait()
	} else {
		s.finish()
	}
	return s.closeStorage()
}

// IsLive returns true if the stream is still publishing.
func (s *Session) IsLive() bool {
	return s.lifecycle.Load() == sessionActive
}

func (s *Session) IsStopping() bool { return s.lifecycle.Load() == sessionStopping }

// Index returns the session's segment index.
func (s *Session) Index() *SegmentIndex {
	return s.index
}

// openIndexedSegment opens a retained segment for playback. When an object
// store backend is configured, the remote copy is preferred and the local
// staging file is used as a fallback for segments still pending upload.
func (s *Session) openIndexedSegment(ctx context.Context, segment Segment) (objectstore.ReadSeekCloser, time.Time, error) {
	var remoteErr error
	if s.objects != nil {
		openCtx, cancel := context.WithTimeout(ctx, dvrObjectOpTimeout)
		reader, modTime, err := s.objects.openSegment(openCtx, s.streamKey, segment.Filename)
		cancel()
		if err == nil {
			return reader, modTime, nil
		}
		remoteErr = err
	}
	file, info, err := s.dir.Open(segment.Filename)
	if err != nil {
		if remoteErr != nil {
			return nil, time.Time{}, errors.Join(remoteErr, err)
		}
		return nil, time.Time{}, err
	}
	return file, info.ModTime(), nil
}

func (s *Session) cleanBefore(cutoff time.Time) CleanupResult {
	return s.index.CleanBeforeWithRemover(cutoff, func(segment Segment) error {
		var errs []error
		if s.objects != nil {
			removeCtx, cancel := context.WithTimeout(context.Background(), dvrObjectOpTimeout)
			if err := s.objects.removeSegment(removeCtx, s.streamKey, segment.Filename); err != nil {
				errs = append(errs, err)
			}
			cancel()
		}
		if err := s.dir.Remove(segment.Filename); err != nil && !errors.Is(err, localfs.ErrNotFound) {
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	})
}

const (
	dvrSegmentUploadConcurrency = 2
	dvrSegmentUploadTimeout     = 2 * time.Minute
)

func (s *Session) enqueueUpload(filename string) {
	if s.objects == nil {
		return
	}
	s.uploadWG.Add(1)
	go func() {
		defer s.uploadWG.Done()
		s.uploadSem <- struct{}{}
		defer func() { <-s.uploadSem }()
		s.uploadSegment(filename)
	}()
}

func (s *Session) uploadSegment(filename string) {
	seq := parseSeqNum(filename)
	if seq < 0 {
		return
	}
	if _, ok := s.index.SegmentBySeqNum(seq); !ok {
		return
	}
	file, info, err := s.dir.Open(filename)
	if err != nil {
		if !errors.Is(err, localfs.ErrNotFound) {
			s.recordUploadError(fmt.Errorf("dvr: open segment %s for upload: %w", filename, err))
		}
		return
	}
	uploadCtx, cancel := context.WithTimeout(context.Background(), dvrSegmentUploadTimeout)
	uploadErr := s.objects.putSegment(uploadCtx, s.streamKey, filename, file, info.Size())
	cancel()
	_ = file.Close()
	if uploadErr != nil {
		s.recordUploadError(uploadErr)
		return
	}
	if _, ok := s.index.SegmentBySeqNum(seq); !ok {
		// The segment expired while it was uploading; do not leave the
		// uploaded copy behind.
		removeCtx, cancelRemove := context.WithTimeout(context.Background(), dvrObjectOpTimeout)
		_ = s.objects.removeSegment(removeCtx, s.streamKey, filename)
		cancelRemove()
		return
	}
	if err := s.dir.Remove(filename); err != nil && !errors.Is(err, localfs.ErrNotFound) {
		s.recordUploadError(fmt.Errorf("dvr: remove uploaded segment %s: %w", filename, err))
	}
}

func (s *Session) recordUploadError(err error) {
	if err == nil {
		return
	}
	s.setLastError(err)
	s.metrics.uploadFailures.Add(1)
}

func (s *Session) closeStorage() error {
	s.storageOnce.Do(func() {
		if s.dir != nil {
			s.storageErr = errors.Join(s.storageErr, s.dir.Close())
		}
		if s.storage != nil {
			s.storageErr = errors.Join(s.storageErr, s.storage.Close())
		}
	})
	return s.storageErr
}

func resolvePath(pathTemplate, streamKey string) string {
	if pathTemplate == "" {
		pathTemplate = filepath.Join(".", "dvr", "{stream_key}")
	}
	p := strings.ReplaceAll(pathTemplate, "{stream_key}", streamKey)
	return filepath.Clean(p)
}

func validStreamKey(streamKey string) bool {
	return util.ValidStreamKey(streamKey)
}

func rebuildSegmentIndex(dir *localfs.Dir, segDir string, segmentDuration time.Duration, minimumNext int, remote []objectstore.Info) (*SegmentIndex, int, int, error) {
	entries, err := dir.List(context.Background())
	if err != nil {
		return nil, 0, 0, fmt.Errorf("dvr: scan retained segments: %w", err)
	}
	recovered := 0
	for _, entry := range entries {
		filename := filepath.Base(filepath.FromSlash(entry.RelPath))
		if strings.HasSuffix(filename, ".ts.partial") {
			finalName := strings.TrimSuffix(filename, ".partial")
			stamp := time.Now().UnixNano()
			if _, err := dir.MoveToUnique(filename, func(attempt int) string {
				return fmt.Sprintf("%s.orphan-%d.failed", finalName, stamp+int64(attempt))
			}); err != nil {
				return nil, 0, recovered, fmt.Errorf("dvr: preserve crash partial: %w", err)
			}
			recovered++
			continue
		}
	}
	segments, next := buildRetainedSegments(entries, segDir, segmentDuration, minimumNext)
	segments, next = mergeRemoteSegments(segments, next, remote, segDir, segmentDuration)
	idx := NewSegmentIndex()
	for _, segment := range segments {
		idx.Add(segment)
	}
	return idx, next, recovered, nil
}

// mergeRemoteSegments adds object-store segments that are not present on the
// local staging directory. Local entries win when both copies exist.
func mergeRemoteSegments(local []Segment, next int, remote []objectstore.Info, segDir string, segmentDuration time.Duration) ([]Segment, int) {
	if len(remote) == 0 {
		return local, next
	}
	duration := segmentDuration.Seconds()
	if duration <= 0 {
		duration = 6
	}
	seen := make(map[int]struct{}, len(local))
	for _, segment := range local {
		seen[segment.SeqNum] = struct{}{}
	}
	merged := append([]Segment(nil), local...)
	for _, info := range remote {
		filename := path.Base(info.Key)
		seq := parseSeqNum(filename)
		if seq < 0 {
			continue
		}
		if _, duplicate := seen[seq]; duplicate {
			continue
		}
		seen[seq] = struct{}{}
		merged = append(merged, Segment{
			SeqNum:    seq,
			StartTime: info.ModTime,
			Duration:  duration,
			Filename:  filename,
			Size:      info.Size,
			DiskPath:  filepath.Join(segDir, filename),
		})
		if seq >= next {
			next = seq + 1
		}
	}
	sort.Slice(merged, func(i, j int) bool { return merged[i].SeqNum < merged[j].SeqNum })
	return merged, next
}

func buildRetainedSegments(entries []localfs.Entry, segDir string, segmentDuration time.Duration, minimumNext int) ([]Segment, int) {
	duration := segmentDuration.Seconds()
	if duration <= 0 {
		duration = 6
	}
	next := minimumNext
	seen := make(map[int]struct{}, len(entries))
	segments := make([]Segment, 0, len(entries))
	for _, entry := range entries {
		filename := filepath.Base(filepath.FromSlash(entry.RelPath))
		seq := parseSeqNum(filename)
		if seq < 0 {
			continue
		}
		if _, duplicate := seen[seq]; duplicate {
			continue
		}
		seen[seq] = struct{}{}
		segments = append(segments, Segment{
			SeqNum:    seq,
			StartTime: entry.ModTime,
			Duration:  duration,
			Filename:  filename,
			Size:      entry.Size,
			DiskPath:  filepath.Join(segDir, filename),
		})
		if seq >= next {
			next = seq + 1
		}
	}
	sort.Slice(segments, func(i, j int) bool { return segments[i].SeqNum < segments[j].SeqNum })
	return segments, next
}

package httpstream

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

const (
	defaultBurnInWorkers         = 2
	defaultBurnInPreset          = "veryfast"
	defaultBurnInCRF             = 23
	defaultBurnInAudioBitrate    = "128k"
	defaultBurnInTimeout         = 30 * time.Second
	defaultBurnInCacheSegments   = 16
	defaultBurnInCacheBytes      = int64(64 << 20)
	defaultBurnInMaxSegmentBytes = int64(64 << 20)
	burnInMaxStderr              = 8 << 10
	burnInMaxStdinBytes          = 64 << 20
	burnInMaxWorkers             = 16
)

var errBurnInUnavailable = errors.New("burn-in segment is unavailable")

// burnInCommand builds an external ffmpeg command. Tests replace it to run a
// stub without requiring ffmpeg on the build host.
type burnInCommand func(ctx context.Context, name string, args ...string) *exec.Cmd

// burnInSegment is one HLS segment ready to be handed to ffmpeg. The payload
// is a self-contained TS segment or, for fMP4 segments, the init segment
// followed by the media segment.
type burnInSegment struct {
	seq        int
	startMS    int64
	endMS      int64
	format     string
	data       []byte
	mustEncode bool
}

// burnInCacheEntry is one rendered segment keyed by the cue fingerprint that
// produced it, so late cues invalidate the cached rendition.
type burnInCacheEntry struct {
	fingerprint uint64
	data        []byte
}

type burnInCall struct {
	fingerprint uint64
	done        chan struct{}
	data        []byte
	err         error
}

// burnInStream bounds the rendered-segment cache and de-duplicates concurrent
// renders for one stream generation.
type burnInStream struct {
	generation uint64

	mu       sync.Mutex
	cache    map[int]*burnInCacheEntry
	inflight map[int]*burnInCall
	bytes    int64
}

func newBurnInStream(generation uint64) *burnInStream {
	return &burnInStream{
		generation: generation,
		cache:      make(map[int]*burnInCacheEntry),
		inflight:   make(map[int]*burnInCall),
	}
}

func (s *burnInStream) lookup(seq int, fingerprint uint64) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.cache[seq]
	if !ok || entry.fingerprint != fingerprint {
		return nil, false
	}
	return entry.data, true
}

func (s *burnInStream) storeLocked(seq int, fingerprint uint64, data []byte, cfg config.HLSBurnInConfig) {
	if previous, ok := s.cache[seq]; ok {
		s.bytes -= int64(len(previous.data))
	}
	s.cache[seq] = &burnInCacheEntry{fingerprint: fingerprint, data: data}
	s.bytes += int64(len(data))
	for len(s.cache) > cfg.CacheSegments {
		s.evictLowestLocked()
	}
	for s.bytes > cfg.CacheBytes && len(s.cache) > 1 {
		s.evictLowestLocked()
	}
}

func (s *burnInStream) evictLowestLocked() {
	lowest := -1
	for seq := range s.cache {
		if lowest == -1 || seq < lowest {
			lowest = seq
		}
	}
	if lowest == -1 {
		return
	}
	s.bytes -= int64(len(s.cache[lowest].data))
	delete(s.cache, lowest)
}

func (s *burnInStream) pruneBefore(minSeq int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for seq, entry := range s.cache {
		if seq < minSeq {
			s.bytes -= int64(len(entry.data))
			delete(s.cache, seq)
		}
	}
}

// burnInManager owns per-stream rendered-segment caches. Renders happen on
// demand, so no ffmpeg process runs unless a client requests the burned
// rendition.
type burnInManager struct {
	mu      sync.Mutex
	streams map[string]*burnInStream
}

func newBurnInManager() *burnInManager {
	return &burnInManager{streams: make(map[string]*burnInStream)}
}

func (b *burnInManager) state(streamKey string, generation uint64) *burnInStream {
	b.mu.Lock()
	defer b.mu.Unlock()
	state, ok := b.streams[streamKey]
	if !ok || state.generation != generation {
		state = newBurnInStream(generation)
		b.streams[streamKey] = state
	}
	return state
}

func (b *burnInManager) prune(streamKey string, minSeq int) {
	b.mu.Lock()
	state := b.streams[streamKey]
	b.mu.Unlock()
	if state != nil {
		state.pruneBefore(minSeq)
	}
}

func (b *burnInManager) drop(streamKey string) {
	b.mu.Lock()
	delete(b.streams, streamKey)
	b.mu.Unlock()
}

// burnInConfig returns the normalized burn-in policy and whether the burned
// rendition is currently served.
func (m *Module) burnInConfig() (config.HLSBurnInConfig, bool) {
	if m.server == nil {
		return config.HLSBurnInConfig{}, false
	}
	subtitles := m.server.Config().HTTP.Subtitles
	if !subtitles.Enabled || !subtitles.BurnIn.Enabled {
		return config.HLSBurnInConfig{}, false
	}
	return normalizeBurnInConfig(subtitles.BurnIn), true
}

func normalizeBurnInConfig(cfg config.HLSBurnInConfig) config.HLSBurnInConfig {
	if cfg.FFmpegPath == "" {
		cfg.FFmpegPath = "ffmpeg"
	}
	if cfg.Workers <= 0 {
		cfg.Workers = defaultBurnInWorkers
	}
	if cfg.Workers > burnInMaxWorkers {
		cfg.Workers = burnInMaxWorkers
	}
	switch cfg.Preset {
	case "ultrafast", "superfast", "veryfast", "faster", "fast",
		"medium", "slow", "slower", "veryslow", "placebo":
	default:
		cfg.Preset = defaultBurnInPreset
	}
	if cfg.CRF <= 0 || cfg.CRF > 51 {
		cfg.CRF = defaultBurnInCRF
	}
	if cfg.AudioBitrate == "" {
		cfg.AudioBitrate = defaultBurnInAudioBitrate
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultBurnInTimeout
	}
	if cfg.CacheSegments <= 0 {
		cfg.CacheSegments = defaultBurnInCacheSegments
	}
	if cfg.CacheBytes <= 0 {
		cfg.CacheBytes = defaultBurnInCacheBytes
	}
	if cfg.MaxSegmentBytes <= 0 {
		cfg.MaxSegmentBytes = defaultBurnInMaxSegmentBytes
	}
	return cfg
}

// burnInArgs builds the ffmpeg invocation. Timestamps are preserved with
// -copyts so the burned segments stay on the source media timeline and remain
// switchable with the original variant.
func burnInArgs(cfg config.HLSBurnInConfig, inputFormat, subtitlePath string) []string {
	args := []string{
		"-hide_banner", "-loglevel", "error",
		"-nostdin", "-nostats",
		"-f", inputFormat,
		"-i", "pipe:0",
		"-map", "0:v:0",
		"-map", "0:a:0?",
		"-copyts",
	}
	if subtitlePath != "" {
		filter := "subtitles=" + filterQuote(subtitlePath)
		if style := strings.TrimSpace(cfg.ForceStyle); style != "" {
			filter += ":force_style=" + filterQuote(style)
		}
		args = append(args, "-vf", filter)
	}
	args = append(args,
		"-c:v", "libx264",
		"-preset", cfg.Preset,
		"-crf", fmt.Sprintf("%d", cfg.CRF),
		"-pix_fmt", "yuv420p",
		"-c:a", "aac",
		"-b:a", cfg.AudioBitrate,
		"-fps_mode", "passthrough",
		"-muxdelay", "0",
		"-muxpreload", "0",
		"-f", "mpegts",
		"pipe:1",
	)
	return args
}

// filterQuote quotes a value for an ffmpeg filtergraph. The single-quote
// quoting form keeps commas and colons literal.
func filterQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// buildSRT renders cues as SRT. Cue times stay in the stream media domain so
// libass matches them against the timestamps preserved by -copyts.
func buildSRT(cues []SubtitleCue) []byte {
	if len(cues) == 0 {
		return nil
	}
	var b strings.Builder
	for index, cue := range cues {
		fmt.Fprintf(&b, "%d\n%s --> %s\n%s\n\n", index+1, formatSRTTimestamp(cue.StartMS), formatSRTTimestamp(cue.EndMS), cue.Text)
	}
	return []byte(b.String())
}

func formatSRTTimestamp(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	hours := ms / 3_600_000
	ms %= 3_600_000
	minutes := ms / 60_000
	ms %= 60_000
	seconds := ms / 1_000
	millis := ms % 1_000
	return fmt.Sprintf("%02d:%02d:%02d,%03d", hours, minutes, seconds, millis)
}

// cuesForWindow clips cues to one segment window. The cue registry stores
// times in the stream media DTS domain, shared with the segment boundaries.
func cuesForWindow(cues []SubtitleCue, startMS, endMS int64) []SubtitleCue {
	out := make([]SubtitleCue, 0, len(cues))
	for _, cue := range cues {
		from, to := cue.StartMS, cue.EndMS
		if from < startMS {
			from = startMS
		}
		if to > endMS {
			to = endMS
		}
		if to <= from {
			continue
		}
		out = append(out, SubtitleCue{StartMS: from, EndMS: to, Text: cue.Text})
	}
	return out
}

func burnInFingerprint(source burnInSegment, cues []SubtitleCue, cfg config.HLSBurnInConfig) uint64 {
	h := fnv.New64a()
	writeFingerprint(h, source.format)
	writeFingerprint(h, fmt.Sprintf("|%d|%d|%t|%s|%d|%s|%s|", source.startMS, source.endMS, source.mustEncode, cfg.Preset, cfg.CRF, cfg.AudioBitrate, cfg.ForceStyle))
	for _, cue := range cues {
		writeFingerprint(h, fmt.Sprintf("%d:%d:%s\n", cue.StartMS, cue.EndMS, cue.Text))
	}
	return h.Sum64()
}

func writeFingerprint(w io.Writer, value string) {
	_, _ = io.WriteString(w, value)
}

// burnInSource assembles one demuxable segment payload from the active HLS or
// LL-HLS manager. It reports false when the segment is no longer retained.
func (m *Module) burnInSource(streamKey string, stream *core.Stream, seq int) (burnInSegment, bool) {
	snapshot := stream.ViewerSnapshot()
	info := snapshot.MediaInfo
	source := burnInSegment{seq: seq}
	llhls := m.server.Config().HTTP.LLHLS
	if llhls.Enabled {
		manager := m.getOrCreateLLHLS(streamKey, stream)
		if manager == nil {
			return burnInSegment{}, false
		}
		segment, ok := findSubtitleSegment(manager.SubtitleSegments(), seq)
		if !ok {
			return burnInSegment{}, false
		}
		data, ok := manager.GetFullSegment(seq)
		if !ok {
			return burnInSegment{}, false
		}
		payload := data
		format := "mpegts"
		if llhls.Container == "fmp4" {
			initSegment, ok := manager.GetInitSegment()
			if !ok {
				return burnInSegment{}, false
			}
			payload = make([]byte, 0, len(initSegment)+len(data))
			payload = append(payload, initSegment...)
			payload = append(payload, data...)
			format = "mp4"
		}
		source.startMS = segment.StartMS
		source.endMS = segment.EndMS
		source.format = format
		source.data = payload
		source.mustEncode = burnInNeedsEncode(info, format)
		return source, true
	}

	manager := m.getOrCreateHLS(streamKey, stream)
	if manager == nil {
		return burnInSegment{}, false
	}
	segment, ok := findSubtitleSegment(manager.SubtitleSegments(), seq)
	if !ok {
		return burnInSegment{}, false
	}
	data, ok := manager.GetSegment(seq)
	if !ok {
		return burnInSegment{}, false
	}
	source.startMS = segment.StartMS
	source.endMS = segment.EndMS
	source.format = "mpegts"
	source.data = data
	source.mustEncode = burnInNeedsEncode(info, "mpegts")
	return source, true
}

// burnInNeedsEncode reports whether every segment must be re-encoded even
// without cues. Passing source segments through is only safe when the burned
// variant keeps a single codec pair: H.264 video and AAC (or no) audio in MPEG-TS.
func burnInNeedsEncode(info avframe.MediaInfo, format string) bool {
	if format != "mpegts" {
		return true
	}
	if info.VideoCodec != avframe.CodecH264 {
		return true
	}
	return info.HasAudio() && info.AudioCodec != avframe.CodecAAC
}

func findSubtitleSegment(segments []subtitleSegment, seq int) (subtitleSegment, bool) {
	for _, segment := range segments {
		if segment.SeqNum == seq {
			return segment, true
		}
	}
	return subtitleSegment{}, false
}

// renderBurnedSegment returns the rendered bytes for one segment, using the
// cache and coalescing concurrent renders of the same segment.
func (m *Module) renderBurnedSegment(ctx context.Context, streamKey string, generation uint64, source burnInSegment, cues []SubtitleCue, cfg config.HLSBurnInConfig) ([]byte, error) {
	if cue, ok := m.aigcBurnInCue(streamKey, source.startMS, source.endMS); ok {
		cues = append(append([]SubtitleCue(nil), cues...), cue)
	}
	cues = cuesForWindow(cues, source.startMS, source.endMS)
	if !source.mustEncode && len(cues) == 0 {
		return source.data, nil
	}
	fingerprint := burnInFingerprint(source, cues, cfg)
	state := m.burnIn.state(streamKey, generation)
	for attempt := 0; attempt < 2; attempt++ {
		if data, ok := state.lookup(source.seq, fingerprint); ok {
			return data, nil
		}
		state.mu.Lock()
		if call, ok := state.inflight[source.seq]; ok {
			state.mu.Unlock()
			select {
			case <-call.done:
				if call.fingerprint == fingerprint && call.err != nil {
					return nil, call.err
				}
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		call := &burnInCall{fingerprint: fingerprint, done: make(chan struct{})}
		state.inflight[source.seq] = call
		state.mu.Unlock()

		call.data, call.err = m.runBurn(ctx, cfg, source, cues)
		state.mu.Lock()
		delete(state.inflight, source.seq)
		if call.err == nil {
			state.storeLocked(source.seq, fingerprint, call.data, cfg)
		}
		state.mu.Unlock()
		close(call.done)
		return call.data, call.err
	}
	return nil, errBurnInUnavailable
}

// runBurn executes one ffmpeg render with bounded concurrency and output size.
func (m *Module) runBurn(ctx context.Context, cfg config.HLSBurnInConfig, source burnInSegment, cues []SubtitleCue) ([]byte, error) {
	if int64(len(source.data)) > burnInMaxStdinBytes {
		return nil, fmt.Errorf("burn-in input segment exceeds %d bytes", burnInMaxStdinBytes)
	}
	ctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()

	subtitlePath := ""
	if len(cues) > 0 {
		file, err := os.CreateTemp("", "liveforge-burn-*.srt")
		if err != nil {
			return nil, fmt.Errorf("create subtitle file: %w", err)
		}
		subtitlePath = file.Name()
		defer os.Remove(subtitlePath)
		if _, err := file.Write(buildSRT(cues)); err != nil {
			_ = file.Close()
			return nil, fmt.Errorf("write subtitle file: %w", err)
		}
		if err := file.Close(); err != nil {
			return nil, fmt.Errorf("write subtitle file: %w", err)
		}
	}

	semaphore := m.burnSemaphore(cfg.Workers)
	select {
	case semaphore <- struct{}{}:
		defer func() { <-semaphore }()
	case <-ctx.Done():
		return nil, fmt.Errorf("burn-in is busy: %w", ctx.Err())
	}

	cmd := m.burnCommand(ctx, cfg.FFmpegPath, burnInArgs(cfg, source.format, subtitlePath)...)
	stderr := &cappedWriter{max: burnInMaxStderr}
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("open ffmpeg stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("open ffmpeg stdout: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start ffmpeg: %w", err)
	}

	writeErrCh := make(chan error, 1)
	go func() {
		_, err := stdin.Write(source.data)
		closeErr := stdin.Close()
		if err == nil {
			err = closeErr
		}
		writeErrCh <- err
	}()

	data, readErr := io.ReadAll(io.LimitReader(stdout, cfg.MaxSegmentBytes+1))
	if readErr != nil || int64(len(data)) > cfg.MaxSegmentBytes {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		<-writeErrCh
		if readErr != nil {
			return nil, fmt.Errorf("read ffmpeg output: %w", readErr)
		}
		return nil, fmt.Errorf("burned segment exceeds %d bytes", cfg.MaxSegmentBytes)
	}
	waitErr := cmd.Wait()
	if writeErr := <-writeErrCh; writeErr != nil && waitErr == nil {
		return nil, fmt.Errorf("write ffmpeg input: %w", writeErr)
	}
	if waitErr != nil {
		message := strings.TrimSpace(stderr.String())
		if message == "" {
			message = waitErr.Error()
		}
		return nil, fmt.Errorf("ffmpeg burn-in: %s", message)
	}
	if !looksLikeMPEGTS(data) {
		return nil, fmt.Errorf("ffmpeg burn-in produced invalid MPEG-TS")
	}
	return data, nil
}

func looksLikeMPEGTS(data []byte) bool {
	if len(data) == 0 || len(data)%188 != 0 || data[0] != 0x47 {
		return false
	}
	return len(data) < 376 || data[188] == 0x47
}

func (m *Module) burnCommand(ctx context.Context, name string, args ...string) *exec.Cmd {
	if m.burnExec != nil {
		return m.burnExec(ctx, name, args...)
	}
	return exec.CommandContext(ctx, name, args...)
}

// burnSemaphore returns the current render limiter, replacing it when the
// worker count changes on hot reload. In-flight holders keep the old channel.
func (m *Module) burnSemaphore(workers int) chan struct{} {
	if workers < 1 {
		workers = 1
	}
	if workers > burnInMaxWorkers {
		workers = burnInMaxWorkers
	}
	m.burnSemMu.Lock()
	defer m.burnSemMu.Unlock()
	if m.burnSem == nil || m.burnSemSize != workers {
		m.burnSem = make(chan struct{}, workers)
		m.burnSemSize = workers
	}
	return m.burnSem
}

// cappedWriter keeps the first max bytes of ffmpeg diagnostics.
type cappedWriter struct {
	mu  sync.Mutex
	max int
	buf bytes.Buffer
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	total := len(p)
	if remaining := w.max - w.buf.Len(); remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		w.buf.Write(p)
	}
	return total, nil
}

func (w *cappedWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.TrimSpace(w.buf.String())
}

// serveBurnedPlaylist mirrors the media segment window as a burned-in
// variant. The playlist keeps the source media sequence so players can switch
// between renditions.
func (m *Module) serveBurnedPlaylist(w http.ResponseWriter, _ *http.Request, streamKey string) {
	if _, ok := m.burnInConfig(); !ok {
		writeHTTPError(w, "burned subtitles are disabled", http.StatusNotFound)
		return
	}
	stream, found := m.server.StreamHub().Find(streamKey)
	if !found || stream.State() != core.StreamStatePublishing {
		writeHTTPError(w, "stream not found or not publishing", http.StatusNotFound)
		return
	}
	if !streamHasVideo(stream) {
		writeHTTPError(w, "stream has no video track", http.StatusNotFound)
		return
	}
	segments := m.subtitleSegments(streamKey, stream)
	if len(segments) == 0 {
		writeHTTPError(w, "initial burned segment not ready", http.StatusServiceUnavailable)
		return
	}
	m.burnIn.prune(streamKey, segments[0].SeqNum)
	body := buildBurnedMediaPlaylist(segments)
	m.setCORSHeaders(w)
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	_ = writeHTTPResponse(w, []byte(body), httpStreamWriteTimeout)
}

// serveBurnedSegment renders one segment with the current cues. Segments that
// need no rendering are served as-is.
func (m *Module) serveBurnedSegment(w http.ResponseWriter, r *http.Request, streamKey string, seq int) {
	cfg, ok := m.burnInConfig()
	if !ok {
		writeHTTPError(w, "burned subtitles are disabled", http.StatusNotFound)
		return
	}
	stream, found := m.server.StreamHub().Find(streamKey)
	if !found || stream.State() != core.StreamStatePublishing {
		writeHTTPError(w, "stream not found or not publishing", http.StatusNotFound)
		return
	}
	if !streamHasVideo(stream) {
		writeHTTPError(w, "stream has no video track", http.StatusNotFound)
		return
	}
	segments := m.subtitleSegments(streamKey, stream)
	segment, ok := findSubtitleSegment(segments, seq)
	if !ok {
		writeHTTPError(w, "burned segment not found", http.StatusNotFound)
		return
	}
	m.burnIn.prune(streamKey, segments[0].SeqNum)
	source, ok := m.burnInSource(streamKey, stream, segment.SeqNum)
	if !ok {
		writeHTTPError(w, "burned segment is no longer available", http.StatusNotFound)
		return
	}
	generation := stream.ViewerSnapshot().Generation
	cues := m.subtitles.snapshotDefault(streamKey)
	data, err := m.renderBurnedSegment(r.Context(), streamKey, generation, source, cues, cfg)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			writeHTTPError(w, "burned segment timed out", http.StatusGatewayTimeout)
			return
		}
		if errors.Is(err, errBurnInUnavailable) {
			writeHTTPError(w, "burned segment is unavailable", http.StatusServiceUnavailable)
			return
		}
		slog.Warn("burned subtitle segment failed", "module", "httpstream", "stream", streamKey, "seq", seq, "error", err)
		writeHTTPError(w, "burned segment is unavailable", http.StatusBadGateway)
		return
	}
	m.setCORSHeaders(w)
	w.Header().Set("Content-Type", "video/mp2t")
	w.Header().Set("Cache-Control", "public, max-age=5")
	_ = writeHTTPResponse(w, data, httpStreamWriteTimeout)
}

func streamHasVideo(stream *core.Stream) bool {
	info := stream.ViewerSnapshot().MediaInfo
	return info.HasVideo()
}

// buildBurnedMediaPlaylist mirrors the media segment window for the burned
// variant. The source variant remains a single media playlist.
func buildBurnedMediaPlaylist(segments []subtitleSegment) string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n")
	maxDuration := 1.0
	for _, segment := range segments {
		if segment.Duration > maxDuration {
			maxDuration = segment.Duration
		}
	}
	fmt.Fprintf(&b, "#EXT-X-TARGETDURATION:%d\n", int(math.Ceil(maxDuration)))
	sequence := 0
	if len(segments) > 0 {
		sequence = segments[0].SeqNum
	}
	fmt.Fprintf(&b, "#EXT-X-MEDIA-SEQUENCE:%d\n", sequence)
	for _, segment := range segments {
		if segment.Discontinuity {
			b.WriteString("#EXT-X-DISCONTINUITY\n")
		}
		fmt.Fprintf(&b, "#EXTINF:%.3f,\nburned/%d.ts\n", segment.Duration, segment.SeqNum)
	}
	return b.String()
}

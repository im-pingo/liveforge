package capture

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"sort"
	"strconv"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/im-pingo/liveforge/pkg/muxer/fmp4"
	"github.com/im-pingo/liveforge/pkg/muxer/ts"
)

var (
	errDVRUnavailable       = errors.New("DVR recording is not enabled")
	errClipRangeUnavailable = errors.New("clip range is not retained in DVR")
	errInvalidClipBody      = errors.New("invalid clip request body")
)

// tsTimestampWrapMS is roughly one 33-bit 90 kHz timestamp period in
// milliseconds. MPEG-TS PTS/DTS fields wrap after this span, so rewind
// remuxing unwraps timestamps relative to the segment's first frame.
const tsTimestampWrapMS = (int64(1) << 33) / 90

// clipBody is the request payload for POST /api/v1/captures/clips/{stream_key}.
// from and to stay raw so the API can accept either an RFC 3339 wall-clock
// timestamp or a non-negative media DTS in milliseconds.
type clipBody struct {
	DurationSeconds float64         `json:"duration_seconds"`
	From            json.RawMessage `json:"from"`
	To              json.RawMessage `json:"to"`
}

// clipPoint is one boundary of a rewind range. It is either a wall-clock time
// or a media DTS in milliseconds, never both.
type clipPoint struct {
	wall bool
	at   time.Time
	dts  int64
}

func (p clipPoint) add(d time.Duration) clipPoint {
	if p.wall {
		return clipPoint{wall: true, at: p.at.Add(d)}
	}
	return clipPoint{dts: p.dts + d.Milliseconds()}
}

func (p clipPoint) after(other clipPoint) bool {
	if p.wall {
		return p.at.After(other.at)
	}
	return p.dts > other.dts
}

func (p clipPoint) sub(other clipPoint) time.Duration {
	if p.wall {
		return p.at.Sub(other.at)
	}
	delta := p.dts - other.dts
	const maxDeltaMS = int64(math.MaxInt64 / int64(time.Millisecond))
	switch {
	case delta > maxDeltaMS:
		return time.Duration(math.MaxInt64)
	case delta < -maxDeltaMS:
		return time.Duration(math.MinInt64)
	}
	return time.Duration(delta) * time.Millisecond
}

// clipRange is a rewind window resolved against DVR segments.
type clipRange struct {
	from clipPoint
	to   clipPoint
}

// clipPlan describes a validated clip request: either a live clip with a
// duration or a rewind clip with an explicit range.
type clipPlan struct {
	duration time.Duration
	rewind   *clipRange
}

func parseClipPoint(raw json.RawMessage) (clipPoint, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return clipPoint{}, false, nil
	}
	if trimmed[0] == '"' {
		var value string
		if err := json.Unmarshal(trimmed, &value); err != nil {
			return clipPoint{}, false, errInvalidClipPoint
		}
		at, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			return clipPoint{}, false, errInvalidClipPoint
		}
		return clipPoint{wall: true, at: at.UTC()}, true, nil
	}
	dts, err := strconv.ParseInt(string(trimmed), 10, 64)
	if err != nil || dts < 0 {
		return clipPoint{}, false, errInvalidClipPoint
	}
	return clipPoint{dts: dts}, true, nil
}

var errInvalidClipPoint = errors.New("must be an RFC 3339 time or a non-negative integer media DTS in milliseconds")

func parseClipPlan(r *http.Request, w http.ResponseWriter, cfg *config.CaptureConfig) (clipPlan, error) {
	var body clipBody
	if r.Body != nil {
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxClipBodyBytes))
		if err := decoder.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			return clipPlan{}, errInvalidClipBody
		}
	}
	from, hasFrom, err := parseClipPoint(body.From)
	if err != nil {
		return clipPlan{}, fmt.Errorf("from %w", err)
	}
	to, hasTo, err := parseClipPoint(body.To)
	if err != nil {
		return clipPlan{}, fmt.Errorf("to %w", err)
	}
	if !hasFrom {
		if hasTo {
			return clipPlan{}, errors.New("to requires from")
		}
		duration, durationErr := clipDurationValue(body.DurationSeconds, cfg)
		if durationErr != nil {
			return clipPlan{}, durationErr
		}
		return clipPlan{duration: duration}, nil
	}
	if hasTo {
		if body.DurationSeconds != 0 {
			return clipPlan{}, errors.New("duration_seconds cannot be combined with to")
		}
		if from.wall != to.wall {
			return clipPlan{}, errors.New("from and to must use the same time domain")
		}
		if !to.after(from) {
			return clipPlan{}, errors.New("to must be after from")
		}
		if span := to.sub(from); span > cfg.MaxClipDuration {
			return clipPlan{}, fmt.Errorf("clip range must not exceed %.0f seconds", cfg.MaxClipDuration.Seconds())
		}
		return clipPlan{rewind: &clipRange{from: from, to: to}}, nil
	}
	duration, err := clipDurationValue(body.DurationSeconds, cfg)
	if err != nil {
		return clipPlan{}, err
	}
	return clipPlan{rewind: &clipRange{from: from, to: from.add(duration)}}, nil
}

func clipDurationValue(seconds float64, cfg *config.CaptureConfig) (time.Duration, error) {
	duration := cfg.DefaultClipDuration
	if seconds != 0 {
		if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds <= 0 {
			return 0, errors.New("duration_seconds must be a positive number")
		}
		if seconds > cfg.MaxClipDuration.Seconds() {
			return 0, fmt.Errorf("duration_seconds must not exceed %.0f", cfg.MaxClipDuration.Seconds())
		}
		duration = time.Duration(seconds * float64(time.Second))
	}
	if duration < time.Second {
		return 0, errors.New("duration_seconds must be at least 1")
	}
	if duration > cfg.MaxClipDuration {
		return 0, fmt.Errorf("duration_seconds must not exceed %.0f", cfg.MaxClipDuration.Seconds())
	}
	return duration, nil
}

// rewindSegment is one DVR segment selected for remuxing. startDTS is the
// segment's own first DTS and calibrates the TS timestamps; endDTS is the
// exclusive boundary of frames to include. Every selected segment shares the
// clip's end boundary so frames on segment edges are not dropped. DVR segment
// durations are the span from first to last frame, so the last frame of an
// interior segment sits exactly on StartDTS+DurationMS.
type rewindSegment struct {
	path     string
	startDTS int64
	endDTS   int64
}

// rewindPlan is the ordered list of segments selected for one rewind clip.
// fromDTS is the requested start; output begins at the last video keyframe at
// or before it. truncated reports that part of the requested range is not
// retained in DVR.
type rewindPlan struct {
	segments  []rewindSegment
	fromDTS   int64
	truncated bool
}

// resolveRewindRange selects the DVR segments that cover window. Segments are
// sorted by wall-clock start for wall ranges and by media DTS for DTS ranges so
// callers do not depend on DVR index ordering.
func resolveRewindRange(segments []core.DVRClipSegment, window clipRange) (rewindPlan, error) {
	valid := make([]core.DVRClipSegment, 0, len(segments))
	for _, seg := range segments {
		if seg.Path == "" || seg.StartDTS < 0 || seg.DurationMS <= 0 {
			continue
		}
		valid = append(valid, seg)
	}
	if len(valid) == 0 {
		return rewindPlan{}, errClipRangeUnavailable
	}
	sort.SliceStable(valid, func(i, j int) bool {
		if window.from.wall {
			if !valid[i].StartTime.Equal(valid[j].StartTime) {
				return valid[i].StartTime.Before(valid[j].StartTime)
			}
		} else if valid[i].StartDTS != valid[j].StartDTS {
			return valid[i].StartDTS < valid[j].StartDTS
		}
		return valid[i].SeqNum < valid[j].SeqNum
	})
	if window.from.wall {
		return resolveWallRange(valid, window)
	}
	return resolveDTSRange(valid, window)
}

func resolveDTSRange(segments []core.DVRClipSegment, window clipRange) (rewindPlan, error) {
	fromDTS, toDTS := window.from.dts, window.to.dts
	var plan rewindPlan
	var lastEnd int64
	for _, seg := range segments {
		segStart := seg.StartDTS
		segEnd := seg.StartDTS + seg.DurationMS
		if segEnd < fromDTS {
			continue
		}
		if segStart >= toDTS {
			break
		}
		if len(plan.segments) == 0 {
			plan.fromDTS = fromDTS
			if segStart > fromDTS {
				plan.fromDTS = segStart
				plan.truncated = true
			}
		}
		plan.segments = append(plan.segments, rewindSegment{path: seg.Path, startDTS: segStart, endDTS: toDTS})
		lastEnd = segEnd
	}
	if len(plan.segments) == 0 {
		return rewindPlan{}, errClipRangeUnavailable
	}
	if lastEnd < toDTS {
		plan.truncated = true
		// Include the last retained frame, which sits on lastEnd.
		plan.segments[len(plan.segments)-1].endDTS = lastEnd + 1
	}
	return plan, nil
}

func resolveWallRange(segments []core.DVRClipSegment, window clipRange) (rewindPlan, error) {
	fromAt, toAt := window.from.at, window.to.at
	var plan rewindPlan
	var selected []core.DVRClipSegment
	var lastSeg *core.DVRClipSegment
	var lastEndWall time.Time
	for i := range segments {
		seg := &segments[i]
		segStartWall := seg.StartTime
		segEndWall := seg.StartTime.Add(time.Duration(seg.DurationMS) * time.Millisecond)
		if segEndWall.Before(fromAt) {
			continue
		}
		if !segStartWall.Before(toAt) {
			break
		}
		if len(selected) == 0 {
			if segStartWall.After(fromAt) {
				plan.fromDTS = seg.StartDTS
				plan.truncated = true
			} else {
				plan.fromDTS = wallToDTS(*seg, fromAt, false)
			}
		}
		selected = append(selected, *seg)
		lastSeg = seg
		lastEndWall = segEndWall
	}
	if lastSeg == nil {
		return rewindPlan{}, errClipRangeUnavailable
	}
	toExclusive := lastSeg.StartDTS + lastSeg.DurationMS + 1
	if lastEndWall.Before(toAt) {
		// The retained window ends before the requested end; keep the last
		// retained frame and report the truncation.
		plan.truncated = true
	} else {
		toExclusive = wallToDTS(*lastSeg, toAt, true)
	}
	for _, seg := range selected {
		if min(seg.StartDTS+seg.DurationMS+1, toExclusive) <= seg.StartDTS {
			continue
		}
		plan.segments = append(plan.segments, rewindSegment{path: seg.Path, startDTS: seg.StartDTS, endDTS: toExclusive})
	}
	if len(plan.segments) == 0 {
		return rewindPlan{}, errClipRangeUnavailable
	}
	return plan, nil
}

// wallToDTS maps a wall-clock time inside seg onto its media DTS. floor rounds
// down (used for range starts, so the preceding keyframe is selected); ceil
// rounds up (used for range ends, so a frame starting before the end stays in).
func wallToDTS(seg core.DVRClipSegment, at time.Time, ceil bool) int64 {
	delta := at.Sub(seg.StartTime)
	if delta <= 0 {
		return seg.StartDTS
	}
	ms := delta.Milliseconds()
	if ceil && delta%time.Millisecond != 0 {
		ms++
	}
	if ms >= seg.DurationMS {
		return seg.StartDTS + seg.DurationMS
	}
	if ms < 0 {
		return seg.StartDTS
	}
	return seg.StartDTS + ms
}

// resolveRewindClip resolves a rewind range against the DVR module's retained
// segments. It is called when the request is accepted (for status codes) and
// again by the clip worker so retention changes in between are observed.
func (m *Module) resolveRewindClip(streamKey string, window clipRange) (rewindPlan, error) {
	module := m.server.ModuleByName("dvr")
	source, ok := module.(core.DVRClipSource)
	if !ok || source == nil {
		return rewindPlan{}, errDVRUnavailable
	}
	segments, found := source.DVRClipSegments(streamKey)
	if !found || len(segments) == 0 {
		return rewindPlan{}, errClipRangeUnavailable
	}
	return resolveRewindRange(segments, window)
}

func (m *Module) writeRewindClip(ctx context.Context, req *clipRequest, cfg config.CaptureConfig) error {
	if req.rewind == nil {
		return errClipRangeUnavailable
	}
	plan, err := m.resolveRewindClip(req.streamKey, *req.rewind)
	if err != nil {
		return err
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

	remux := &rewindRemux{cfg: cfg, file: file, fromDTS: plan.fromDTS}
	truncated := plan.truncated
	for _, seg := range plan.segments {
		if ctx.Err() != nil {
			truncated = true
			break
		}
		if err = remux.readSegment(ctx, seg); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				// Retention removed the segment after the plan was built.
				truncated = true
				continue
			}
			return err
		}
		if remux.stopped {
			break
		}
	}
	if err = remux.finish(); err != nil {
		return err
	}
	if remux.truncated {
		truncated = true
	}
	if err = req.abandoned(); err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return fmt.Errorf("close clip: %w", err)
	}
	closed = true

	info, err := os.Stat(tempPath)
	if err != nil {
		return fmt.Errorf("stat clip: %w", err)
	}
	if remux.audioOmitted != "" {
		m.store.setAudioOmitted(req.artifact.ID, remux.audioOmitted)
	}
	duration := time.Duration(remux.lastDTS-remux.firstDTS) * time.Millisecond
	if duration < 0 {
		duration = 0
	}
	if err := m.store.commitFile(ctx, req.artifact.ID, info.Size(), duration, truncated); err != nil {
		return err
	}
	m.clipsDone.Add(1)
	return nil
}

// tsDTSCalibrator maps MPEG-TS timestamps decoded from one segment back onto
// the stream's media timeline. TS timestamps are 33-bit 90 kHz values; the
// first frame anchors the segment to its indexed StartDTS and later wraps are
// unwrapped as relative advances.
type tsDTSCalibrator struct {
	startDTS int64
	offset   int64
	lastRaw  int64
	init     bool
}

func (c *tsDTSCalibrator) adjust(frame *avframe.AVFrame) *avframe.AVFrame {
	raw := frame.DTS
	if !c.init {
		c.init = true
		c.offset = c.startDTS - raw
		c.lastRaw = raw
	} else if raw < c.lastRaw && c.lastRaw-raw > tsTimestampWrapMS/2 {
		c.offset += tsTimestampWrapMS
	}
	c.lastRaw = raw
	adjusted := *frame
	adjusted.DTS = raw + c.offset
	adjusted.PTS = frame.PTS + (adjusted.DTS - raw)
	return &adjusted
}

// rewindRemux turns DVR TS segments into one fragmented MP4. It aligns the
// output start to the last video keyframe at or before fromDTS so the clip is
// immediately decodable without transcoding.
type rewindRemux struct {
	cfg  config.CaptureConfig
	file *os.File

	muxer          *fmp4.Muxer
	videoCodec     avframe.CodecType
	audioCodec     avframe.CodecType
	effectiveAudio avframe.CodecType
	videoSeq       *avframe.AVFrame
	audioSeq       *avframe.AVFrame

	fromDTS       int64
	started       bool
	pending       []*avframe.AVFrame
	pendingKeyDTS int64

	videoBase   int64
	audioBase   int64
	videoBaseOK bool
	audioBaseOK bool
	firstOK     bool
	firstDTS    int64
	lastDTS     int64
	gop         []*avframe.AVFrame
	frames      int
	written     int64

	truncated    bool
	stopped      bool
	audioOmitted string
}

func (r *rewindRemux) readSegment(ctx context.Context, seg rewindSegment) error {
	file, err := os.Open(seg.path)
	if err != nil {
		return err
	}
	defer file.Close()

	calibrator := tsDTSCalibrator{startDTS: seg.startDTS}
	var callbackErr error
	demuxer := ts.NewDemuxer(func(frame *avframe.AVFrame) {
		if callbackErr != nil || r.stopped {
			return
		}
		adjusted := calibrator.adjust(frame)
		if adjusted.DTS >= seg.endDTS {
			return
		}
		if err := r.consume(adjusted); err != nil {
			callbackErr = err
		}
	})
	buf := make([]byte, 64<<10)
	for {
		if ctx.Err() != nil {
			r.truncated = true
			r.stopped = true
			return nil
		}
		n, readErr := file.Read(buf)
		if n > 0 {
			demuxer.Feed(buf[:n])
		}
		if callbackErr != nil {
			return callbackErr
		}
		if r.stopped {
			return nil
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return fmt.Errorf("read DVR segment: %w", readErr)
		}
	}
	demuxer.Flush()
	return callbackErr
}

// observe records sequence headers and track codecs. It reports true when the
// frame is a sequence header and must not be remuxed as media.
func (r *rewindRemux) observe(frame *avframe.AVFrame) bool {
	if frame.FrameType == avframe.FrameTypeSequenceHeader {
		if frame.MediaType.IsVideo() {
			if r.videoCodec == 0 {
				r.videoCodec = frame.Codec
			}
			if frame.Codec == r.videoCodec {
				r.videoSeq = frame
			}
		} else if frame.MediaType.IsAudio() {
			if r.audioCodec == 0 {
				r.audioCodec = frame.Codec
			}
			if frame.Codec == r.audioCodec {
				r.audioSeq = frame
			}
		}
		return true
	}
	if frame.MediaType.IsVideo() && r.videoCodec == 0 {
		r.videoCodec = frame.Codec
	} else if frame.MediaType.IsAudio() && r.audioCodec == 0 {
		r.audioCodec = frame.Codec
	}
	return false
}

func (r *rewindRemux) consume(frame *avframe.AVFrame) error {
	if r.stopped {
		return nil
	}
	if r.observe(frame) {
		return nil
	}
	if frame.MediaType.IsVideo() {
		return r.consumeVideo(frame)
	}
	if frame.MediaType.IsAudio() {
		return r.consumeAudio(frame)
	}
	return nil
}

func (r *rewindRemux) consumeVideo(frame *avframe.AVFrame) error {
	if r.videoCodec == 0 || frame.Codec != r.videoCodec {
		return nil
	}
	if !r.started {
		if frame.FrameType.IsKeyframe() {
			if frame.DTS <= r.fromDTS {
				r.pending = append(r.pending[:0], frame)
				r.pendingKeyDTS = frame.DTS
				return nil
			}
			if len(r.pending) > 0 {
				if err := r.startOutput(r.pending); err != nil {
					return err
				}
			} else if err := r.startOutput(nil); err != nil {
				return err
			}
			if r.stopped {
				return nil
			}
			return r.appendOutput(frame)
		}
		if len(r.pending) > 0 && frame.DTS >= r.pendingKeyDTS {
			r.pending = append(r.pending, frame)
		}
		return nil
	}
	return r.appendOutput(frame)
}

func (r *rewindRemux) consumeAudio(frame *avframe.AVFrame) error {
	if r.audioCodec == 0 || frame.Codec != r.audioCodec {
		return nil
	}
	if !r.started {
		if r.videoCodec != 0 {
			if len(r.pending) == 0 || frame.DTS < r.pendingKeyDTS {
				return nil
			}
			r.pending = append(r.pending, frame)
			return nil
		}
		if frame.DTS < r.fromDTS {
			return nil
		}
		if err := r.startOutput(nil); err != nil {
			return err
		}
		if r.stopped {
			return nil
		}
		return r.appendOutput(frame)
	}
	return r.appendOutput(frame)
}

// startOutput picks the muxed tracks, writes the init segment, and replays any
// buffered pre-roll frames through appendOutput.
func (r *rewindRemux) startOutput(pending []*avframe.AVFrame) error {
	if r.started {
		return nil
	}
	effectiveAudio := avframe.CodecType(0)
	if r.audioCodec != 0 {
		switch {
		case !clipAudioSupported(r.audioCodec):
			r.audioOmitted = fmt.Sprintf("audio codec %s is not supported in clips", r.audioCodec)
		case r.audioCodec == avframe.CodecAAC && r.audioSeq == nil:
			r.audioOmitted = "stream audio sequence header is missing"
		default:
			effectiveAudio = r.audioCodec
		}
	}
	if r.videoCodec != 0 {
		if r.videoCodec != avframe.CodecH264 && r.videoCodec != avframe.CodecH265 {
			return errUnsupportedVideo
		}
		if r.videoSeq == nil {
			return errors.New("stream video sequence header is missing in DVR segments")
		}
	} else if effectiveAudio == 0 {
		return errNoMedia
	}
	r.effectiveAudio = effectiveAudio
	r.muxer = fmp4.NewMuxer(r.videoCodec, effectiveAudio)
	initSegment := r.muxer.Init(r.videoSeq, r.audioSeq, 0, 0, 0, 0)
	if len(initSegment) == 0 {
		return errors.New("build clip init segment")
	}
	if err := r.writeBytes(initSegment); err != nil {
		return err
	}
	r.started = true
	for _, frame := range pending {
		if err := r.appendOutput(frame); err != nil {
			return err
		}
		if r.stopped {
			return nil
		}
	}
	r.pending = nil
	return nil
}

func (r *rewindRemux) appendOutput(frame *avframe.AVFrame) error {
	if frame == nil || frame.FrameType == avframe.FrameTypeSequenceHeader {
		return nil
	}
	if frame.MediaType.IsVideo() {
		if r.videoCodec == 0 || frame.Codec != r.videoCodec {
			return nil
		}
		if !r.videoBaseOK {
			r.videoBase = frame.DTS
			r.videoBaseOK = true
		}
		if !r.firstOK {
			r.firstDTS = frame.DTS
			r.firstOK = true
		}
		if frame.DTS > r.lastDTS {
			r.lastDTS = frame.DTS
		}
		r.gop = append(r.gop, frame)
		r.frames++
		if frame.FrameType.IsKeyframe() && len(r.gop) > 1 {
			if err := r.flush(r.gop[:len(r.gop)-1]); err != nil {
				if errors.Is(err, errArtifactTooLarge) {
					r.gop = nil
					r.stopped = true
					return nil
				}
				return err
			}
			r.gop = []*avframe.AVFrame{frame}
		}
		return nil
	}
	if !frame.MediaType.IsAudio() {
		return nil
	}
	if r.effectiveAudio == 0 || frame.Codec != r.effectiveAudio {
		return nil
	}
	if !r.audioBaseOK {
		r.audioBase = frame.DTS
		r.audioBaseOK = true
	}
	if !r.firstOK {
		r.firstDTS = frame.DTS
		r.firstOK = true
	}
	if frame.DTS > r.lastDTS {
		r.lastDTS = frame.DTS
	}
	r.gop = append(r.gop, frame)
	r.frames++
	return nil
}

func (r *rewindRemux) writeBytes(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	if _, err := r.file.Write(data); err != nil {
		return fmt.Errorf("write clip segment: %w", err)
	}
	r.written += int64(len(data))
	return nil
}

func (r *rewindRemux) flush(frames []*avframe.AVFrame) error {
	if len(frames) == 0 || r.muxer == nil {
		return nil
	}
	segment := r.muxer.WriteSegmentWithBaseDTS(frames, r.videoBase, r.audioBase)
	if len(segment) == 0 {
		return nil
	}
	if err := r.writeBytes(segment); err != nil {
		return err
	}
	if r.written > r.cfg.MaxArtifactBytes {
		r.truncated = true
		return errArtifactTooLarge
	}
	return nil
}

func (r *rewindRemux) finish() error {
	if !r.started {
		if len(r.pending) == 0 {
			return errNoMedia
		}
		if err := r.startOutput(r.pending); err != nil {
			return err
		}
	}
	if r.stopped {
		return nil
	}
	if err := r.flush(r.gop); err != nil {
		if errors.Is(err, errArtifactTooLarge) {
			r.gop = nil
			return nil
		}
		return err
	}
	r.gop = nil
	if r.frames == 0 {
		return errNoMedia
	}
	return nil
}

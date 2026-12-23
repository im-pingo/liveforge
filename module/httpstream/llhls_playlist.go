package httpstream

import (
	"crypto/sha256"
	"fmt"
	"math"
	"strings"
	"time"
)

// LLHLSPart represents a partial segment.
type LLHLSPart struct {
	Index         int     // part index within parent segment
	Duration      float64 // actual duration in seconds
	Independent   bool    // starts with keyframe (IDR)
	Data          []byte  // muxed bytes
	Discontinuity bool
	initVersion   string
}

// LLHLSSegment represents a completed full segment.
type LLHLSSegment struct {
	MSN           int          // media sequence number
	Duration      float64      // total duration in seconds
	StartDTS      int64        // first media DTS in milliseconds
	EndDTS        int64        // exclusive media DTS boundary in milliseconds
	ProgramTime   time.Time    // wall-clock start, exposed as EXT-X-PROGRAM-DATE-TIME
	Parts         []*LLHLSPart // partial segments
	Discontinuity bool
	// DiscontinuitySequence is the cumulative number of EXT-X-DISCONTINUITY
	// tags that preceded this segment. It never decreases.
	DiscontinuitySequence int
	initVersion           string
}

// LLHLSPlaylist generates m3u8 playlists with LL-HLS tags.
type LLHLSPlaylist struct {
	partTarget    float64 // EXT-X-PART-INF PART-TARGET
	segmentTarget float64 // configured full-segment target duration
	basePath      string  // URL prefix for segments, e.g. "/live/stream1"
	container     string  // "fmp4" or "ts"
	initVersion   string  // content-derived cache key for the current init segment

	// Timeline tags derived from the media timeline and the stream's AI
	// metadata. They are rendered before the media segments.
	aigcLine           string
	dateRangeLine      string
	currentProgramTime time.Time
}

// SetTimelineMetadata configures the EXT-X-DATERANGE tags (AIGC declarations
// and timed AI events or subtitles) and the program time of the in-progress
// segment. The manager calls it under its lock before Generate.
func (p *LLHLSPlaylist) SetTimelineMetadata(aigcLine, dateRangeLine string, currentProgramTime time.Time) {
	p.aigcLine = aigcLine
	p.dateRangeLine = dateRangeLine
	p.currentProgramTime = currentProgramTime
}

// NewLLHLSPlaylist creates a new playlist generator.
func NewLLHLSPlaylist(partTarget, segmentTarget float64, basePath, container string) *LLHLSPlaylist {
	return &LLHLSPlaylist{
		partTarget:    partTarget,
		segmentTarget: segmentTarget,
		basePath:      basePath,
		container:     container,
	}
}

// Generate produces the m3u8 playlist text.
//
// Parameters:
//   - segments: completed segments in the sliding window
//   - currentParts: partial segments of the in-progress segment
//   - currentMSN: MSN of the in-progress segment
//   - skip: if true, emit EXT-X-SKIP for delta updates (client sent _HLS_skip=YES)
func (p *LLHLSPlaylist) Generate(segments []*LLHLSSegment, currentParts []*LLHLSPart, currentMSN int, skip, includeLatestCompletedParts bool) string {
	var sb strings.Builder

	sb.WriteString("#EXTM3U\n")
	sb.WriteString("#EXT-X-VERSION:9\n")

	// Compute EXT-X-TARGETDURATION from actual max segment duration.
	// No artificial floor — this must reflect the real segment durations so
	// clients poll at the correct interval.
	var maxDur float64
	for _, seg := range segments {
		if seg.Duration > maxDur {
			maxDur = seg.Duration
		}
	}
	if maxDur == 0 {
		maxDur = p.segmentTarget
	}
	targetDur := int(math.Ceil(maxDur))
	fmt.Fprintf(&sb, "#EXT-X-TARGETDURATION:%d\n", targetDur)

	// EXT-X-PART-INF
	fmt.Fprintf(&sb, "#EXT-X-PART-INF:PART-TARGET=%.3f\n", p.partTarget)

	// EXT-X-SERVER-CONTROL
	partHoldBack := 3 * p.partTarget
	canSkipUntil := 6 * float64(targetDur)
	fmt.Fprintf(&sb, "#EXT-X-SERVER-CONTROL:CAN-BLOCK-RELOAD=YES,PART-HOLD-BACK=%.3f,CAN-SKIP-UNTIL=%.1f\n",
		partHoldBack, canSkipUntil)

	// EXT-X-MEDIA-SEQUENCE
	seqBase := 0
	if len(segments) > 0 {
		seqBase = segments[0].MSN
	}
	fmt.Fprintf(&sb, "#EXT-X-MEDIA-SEQUENCE:%d\n", seqBase)

	// Delta update: skip old segments
	skipCount := 0
	startIdx := 0
	if skip && len(segments) > 1 {
		skipCount = max(len(segments)-2, 0)
		startIdx = skipCount
		if skipCount > 0 {
			fmt.Fprintf(&sb, "#EXT-X-SKIP:SKIPPED-SEGMENTS=%d\n", skipCount)
		}
	}
	// The sequence number belongs to the first segment present in the emitted
	// playlist and is cumulative, so it must not fall back when a tagged
	// segment is evicted. Delta updates skip leading segments.
	sequenceIndex := startIdx
	if sequenceIndex < 0 || sequenceIndex >= len(segments) {
		sequenceIndex = 0
	}
	if len(segments) > 0 && segments[sequenceIndex].DiscontinuitySequence > 0 {
		fmt.Fprintf(&sb, "#EXT-X-DISCONTINUITY-SEQUENCE:%d\n", segments[sequenceIndex].DiscontinuitySequence)
	}

	sb.WriteString(p.aigcLine)
	sb.WriteString(p.dateRangeLine)

	sb.WriteString("\n")
	initWritten := false
	writtenInitVersion := ""
	writeInitMap := func(version string) {
		if p.container != "fmp4" {
			return
		}
		if version == "" {
			version = p.initVersion
		}
		if initWritten && writtenInitVersion == version {
			return
		}
		initURL := p.basePath + "/init.mp4"
		if version != "" {
			initURL += "?v=" + version
		}
		fmt.Fprintf(&sb, "#EXT-X-MAP:URI=\"%s\"\n", initURL)
		initWritten = true
		writtenInitVersion = version
	}

	// Segment extension
	ext := "m4s"
	if p.container == "ts" {
		ext = "ts"
	}

	// Completed segments
	for i := startIdx; i < len(segments); i++ {
		seg := segments[i]
		wroteDiscontinuity := false
		writeInitMap(seg.initVersion)
		// The initial manifest omits completed parts so Hls.js does not append the
		// same cold-start media as both parts and a full segment. Blocking reloads
		// retain the latest completed parts so a client that already loaded them
		// can correlate the new full segment instead of fetching it again.
		if includeLatestCompletedParts && i == len(segments)-1 {
			for _, part := range seg.Parts {
				p.writePart(&sb, seg.MSN, part, ext)
				wroteDiscontinuity = wroteDiscontinuity || part.Discontinuity
			}
		}
		if seg.Discontinuity && !wroteDiscontinuity {
			sb.WriteString("#EXT-X-DISCONTINUITY\n")
		}
		if !seg.ProgramTime.IsZero() {
			fmt.Fprintf(&sb, "#EXT-X-PROGRAM-DATE-TIME:%s\n", formatHLSProgramDateTime(seg.ProgramTime))
		}
		fmt.Fprintf(&sb, "#EXTINF:%.3f,\n", seg.Duration)
		fmt.Fprintf(&sb, "%s/%d.%s\n", p.basePath, seg.MSN, ext)
	}

	// Current in-progress segment's partial segments
	if len(currentParts) > 0 && !p.currentProgramTime.IsZero() {
		fmt.Fprintf(&sb, "#EXT-X-PROGRAM-DATE-TIME:%s\n", formatHLSProgramDateTime(p.currentProgramTime))
	}
	for _, part := range currentParts {
		writeInitMap(part.initVersion)
		p.writePart(&sb, currentMSN, part, ext)
	}

	// EXT-X-PRELOAD-HINT for next expected partial
	writeInitMap(p.initVersion)
	nextPartIdx := len(currentParts)
	fmt.Fprintf(&sb, "#EXT-X-PRELOAD-HINT:TYPE=PART,URI=\"%s/%d.%d.%s\"\n",
		p.basePath, currentMSN, nextPartIdx, ext)

	return sb.String()
}

func initSegmentVersion(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%x", sum[:8])
}

func (p *LLHLSPlaylist) writePart(sb *strings.Builder, msn int, part *LLHLSPart, ext string) {
	if part.Discontinuity {
		sb.WriteString("#EXT-X-DISCONTINUITY\n")
	}
	sb.WriteString("#EXT-X-PART:")
	fmt.Fprintf(sb, "DURATION=%.5f", part.Duration)
	fmt.Fprintf(sb, ",URI=\"%s/%d.%d.%s\"", p.basePath, msn, part.Index, ext)
	if part.Independent {
		sb.WriteString(",INDEPENDENT=YES")
	}
	sb.WriteString("\n")
}

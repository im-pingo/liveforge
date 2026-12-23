package httpstream

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

const (
	defaultSubtitleMaxCues           = 512
	defaultSubtitleMaxTextBytes      = 2048
	defaultSubtitleMaxCuesPerRequest = 32
	maxSubtitleTracks                = 1024
	maxSubtitleCueDuration           = 10 * time.Minute
	maxSubtitleRequestBytes          = 1 << 20
)

// SubtitleCue is one timed WebVTT cue. Times are in the stream's media DTS
// domain (milliseconds), matching the values an analysis backend receives.
type SubtitleCue struct {
	StartMS int64  `json:"start_ms"`
	EndMS   int64  `json:"end_ms"`
	Text    string `json:"text"`
}

// subtitleSegment is the timing window of one HLS media segment.
type subtitleSegment struct {
	SeqNum        int
	Duration      float64
	StartMS       int64
	EndMS         int64
	Discontinuity bool
}

type subtitleTrack struct {
	mu   sync.RWMutex
	cues []SubtitleCue
}

// subtitleRegistry bounds cue memory per stream and the number of tracked
// streams. Cues are reset when a new publisher generation starts and removed
// when a stream is destroyed.
type subtitleRegistry struct {
	mu     sync.Mutex
	tracks map[string]*subtitleTrack
	order  []string
}

func newSubtitleRegistry() *subtitleRegistry {
	return &subtitleRegistry{tracks: make(map[string]*subtitleTrack)}
}

func (r *subtitleRegistry) track(streamKey string) *subtitleTrack {
	r.mu.Lock()
	defer r.mu.Unlock()
	if track, ok := r.tracks[streamKey]; ok {
		return track
	}
	if len(r.tracks) >= maxSubtitleTracks {
		oldest := r.order[0]
		delete(r.tracks, oldest)
		r.order = r.order[1:]
	}
	track := &subtitleTrack{}
	r.tracks[streamKey] = track
	r.order = append(r.order, streamKey)
	return track
}

func (r *subtitleRegistry) add(streamKey string, cues []SubtitleCue, maxCues int) int {
	track := r.track(streamKey)
	track.mu.Lock()
	defer track.mu.Unlock()
	track.cues = append(track.cues, cues...)
	sort.SliceStable(track.cues, func(i, j int) bool {
		if track.cues[i].StartMS == track.cues[j].StartMS {
			return track.cues[i].EndMS < track.cues[j].EndMS
		}
		return track.cues[i].StartMS < track.cues[j].StartMS
	})
	if maxCues <= 0 {
		maxCues = defaultSubtitleMaxCues
	}
	if len(track.cues) > maxCues {
		track.cues = append([]SubtitleCue(nil), track.cues[len(track.cues)-maxCues:]...)
	}
	return len(track.cues)
}

func (r *subtitleRegistry) snapshot(streamKey string) []SubtitleCue {
	r.mu.Lock()
	track, ok := r.tracks[streamKey]
	r.mu.Unlock()
	if !ok {
		return nil
	}
	track.mu.RLock()
	defer track.mu.RUnlock()
	return append([]SubtitleCue(nil), track.cues...)
}

func (r *subtitleRegistry) clear(streamKey string) {
	r.mu.Lock()
	delete(r.tracks, streamKey)
	r.order = removeSubtitleKey(r.order, streamKey)
	r.mu.Unlock()
}

func removeSubtitleKey(keys []string, target string) []string {
	for i, key := range keys {
		if key == target {
			return append(keys[:i], keys[i+1:]...)
		}
	}
	return keys
}

// validateSubtitleCues bounds and normalizes a posted cue batch.
func validateSubtitleCues(cues []SubtitleCue, cfg config.HLSSubtitleConfig) ([]SubtitleCue, error) {
	limit := cfg.MaxCuesPerRequest
	if limit <= 0 {
		limit = defaultSubtitleMaxCuesPerRequest
	}
	if len(cues) == 0 {
		return nil, errors.New("cues must not be empty")
	}
	if len(cues) > limit {
		return nil, fmt.Errorf("cues must contain at most %d entries", limit)
	}
	maxText := cfg.MaxTextBytes
	if maxText <= 0 {
		maxText = defaultSubtitleMaxTextBytes
	}
	out := make([]SubtitleCue, 0, len(cues))
	for i, cue := range cues {
		if cue.StartMS < 0 {
			return nil, fmt.Errorf("cues[%d].start_ms must not be negative", i)
		}
		if cue.EndMS <= cue.StartMS {
			return nil, fmt.Errorf("cues[%d].end_ms must be greater than start_ms", i)
		}
		if cue.EndMS-cue.StartMS > maxSubtitleCueDuration.Milliseconds() {
			return nil, fmt.Errorf("cues[%d] must not span more than %s", i, maxSubtitleCueDuration)
		}
		if !utf8.ValidString(cue.Text) {
			return nil, fmt.Errorf("cues[%d].text must be valid UTF-8", i)
		}
		text := normalizeCueText(cue.Text)
		if text == "" {
			return nil, fmt.Errorf("cues[%d].text must not be blank", i)
		}
		if len(text) > maxText {
			return nil, fmt.Errorf("cues[%d].text must not exceed %d bytes", i, maxText)
		}
		out = append(out, SubtitleCue{StartMS: cue.StartMS, EndMS: cue.EndMS, Text: text})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].StartMS == out[j].StartMS {
			return out[i].EndMS < out[j].EndMS
		}
		return out[i].StartMS < out[j].StartMS
	})
	return out, nil
}

func normalizeCueText(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r < 0x20 || r == 0x7F:
			continue
		default:
			b.WriteRune(r)
		}
	}
	text = strings.TrimSpace(b.String())
	// A blank line terminates a WebVTT cue; collapse runs so cue text cannot
	// inject a second cue block.
	for strings.Contains(text, "\n\n") {
		text = strings.ReplaceAll(text, "\n\n", "\n")
	}
	return text
}

// buildWebVTT renders cues overlapping [startMS, endMS) as one WebVTT segment.
// Cue times are rebased to the segment start.
func buildWebVTT(cues []SubtitleCue, startMS, endMS int64) []byte {
	var b strings.Builder
	b.WriteString("WEBVTT\n\n")
	if endMS <= startMS {
		return []byte(b.String())
	}
	for _, cue := range cues {
		from := cue.StartMS
		if from < startMS {
			from = startMS
		}
		to := cue.EndMS
		if to > endMS {
			to = endMS
		}
		if to <= from {
			continue
		}
		fmt.Fprintf(&b, "%s --> %s\n", formatVTTTimestamp(from-startMS), formatVTTTimestamp(to-startMS))
		b.WriteString(escapeVTTCueText(cue.Text))
		b.WriteString("\n\n")
	}
	return []byte(b.String())
}

func formatVTTTimestamp(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	hours := ms / 3_600_000
	ms %= 3_600_000
	minutes := ms / 60_000
	ms %= 60_000
	seconds := ms / 1_000
	millis := ms % 1_000
	return fmt.Sprintf("%02d:%02d:%02d.%03d", hours, minutes, seconds, millis)
}

func escapeVTTCueText(text string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(text)
}

// buildHLSMasterPlaylist advertises the source media-playlist variant, the
// optional WebVTT rendition, the optional burned-in variant, and any AIGC
// session data for the stream.
func buildHLSMasterPlaylist(streamKey string, bandwidthKbps int64, subtitles, burned bool, aigc *core.AIGCState) string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n")
	b.WriteString(buildAIGCSessionData(aigc))
	if subtitles {
		b.WriteString(`#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="subs",NAME="Subtitles",DEFAULT=YES,AUTOSELECT=YES,FORCED=NO,LANGUAGE="und",URI="subtitles.m3u8"` + "\n")
	}
	bandwidth := bandwidthKbps * 1000
	if bandwidth <= 0 {
		bandwidth = 1
	}
	if subtitles {
		fmt.Fprintf(&b, "#EXT-X-STREAM-INF:BANDWIDTH=%d,SUBTITLES=\"subs\"\n", bandwidth)
	} else {
		fmt.Fprintf(&b, "#EXT-X-STREAM-INF:BANDWIDTH=%d\n", bandwidth)
	}
	fmt.Fprintf(&b, "../%s.m3u8\n", url.PathEscape(path.Base(streamKey)))
	if burned {
		fmt.Fprintf(&b, "#EXT-X-STREAM-INF:BANDWIDTH=%d\nburned.m3u8\n", bandwidth)
	}
	return b.String()
}

// buildSubtitleMediaPlaylist mirrors the media segment window. Subtitle
// segments use the same sequence numbers so clients pair them by position.
func buildSubtitleMediaPlaylist(segments []subtitleSegment) string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n")
	maxDuration := 1.0
	for _, seg := range segments {
		if seg.Duration > maxDuration {
			maxDuration = seg.Duration
		}
	}
	fmt.Fprintf(&b, "#EXT-X-TARGETDURATION:%d\n", int(math.Ceil(maxDuration)))
	sequence := 0
	if len(segments) > 0 {
		sequence = segments[0].SeqNum
	}
	fmt.Fprintf(&b, "#EXT-X-MEDIA-SEQUENCE:%d\n", sequence)
	for _, seg := range segments {
		if seg.Discontinuity {
			b.WriteString("#EXT-X-DISCONTINUITY\n")
		}
		fmt.Fprintf(&b, "#EXTINF:%.3f,\nsubtitles/%d.vtt\n", seg.Duration, seg.SeqNum)
	}
	return b.String()
}

// parseSubtitlePath recognizes /{app}/{key}/master.m3u8,
// /{app}/{key}/subtitles.m3u8, and /{app}/{key}/subtitles/{seq}.vtt while
// preserving nested keys.
func parseSubtitlePath(urlPath string) (app, key, action string, seq int, ok bool) {
	cleaned := path.Clean(urlPath)
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "" || cleaned == "." {
		return "", "", "", 0, false
	}
	parts := strings.Split(cleaned, "/")
	if len(parts) < 2 {
		return "", "", "", 0, false
	}
	last := parts[len(parts)-1]
	keyParts := parts[:len(parts)-1]
	switch {
	case last == "master.m3u8":
		action = "master"
	case last == "subtitles.m3u8":
		action = "playlist"
	case last == "burned.m3u8":
		action = "burned_playlist"
	case strings.HasSuffix(last, ".ts"):
		if len(parts) < 3 || parts[len(parts)-2] != "burned" {
			return "", "", "", 0, false
		}
		value, err := strconv.Atoi(strings.TrimSuffix(last, ".ts"))
		if err != nil || value < 0 {
			return "", "", "", 0, false
		}
		action = "burned_segment"
		seq = value
		keyParts = parts[:len(parts)-2]
	case strings.HasSuffix(last, ".vtt"):
		if len(parts) < 3 || parts[len(parts)-2] != "subtitles" {
			return "", "", "", 0, false
		}
		value, err := strconv.Atoi(strings.TrimSuffix(last, ".vtt"))
		if err != nil || value < 0 {
			return "", "", "", 0, false
		}
		action = "segment"
		seq = value
		keyParts = parts[:len(parts)-2]
	default:
		return "", "", "", 0, false
	}
	if len(keyParts) == 0 {
		return "", "", "", 0, false
	}
	for _, part := range keyParts {
		if part == "" {
			return "", "", "", 0, false
		}
	}
	if len(keyParts) == 1 {
		return "", keyParts[0], action, seq, true
	}
	return keyParts[0], strings.Join(keyParts[1:], "/"), action, seq, true
}

func (m *Module) subtitleConfig() config.HLSSubtitleConfig {
	if m.server == nil {
		return config.HLSSubtitleConfig{}
	}
	return m.server.Config().HTTP.Subtitles
}

func (m *Module) subtitleStream(w http.ResponseWriter, r *http.Request, requirePublishing bool) (string, bool) {
	streamKey := strings.TrimPrefix(r.PathValue("stream_key"), "/")
	streamKey = strings.TrimSpace(streamKey)
	if streamKey == "" {
		writeSubtitleJSON(w, http.StatusBadRequest, map[string]string{"error": "missing stream key"})
		return "", false
	}
	stream, found := m.server.StreamHub().Find(streamKey)
	if !found {
		writeSubtitleJSON(w, http.StatusNotFound, map[string]string{"error": "stream not found"})
		return "", false
	}
	if requirePublishing && stream.State() != core.StreamStatePublishing {
		writeSubtitleJSON(w, http.StatusConflict, map[string]string{"error": "stream is not publishing"})
		return "", false
	}
	return streamKey, true
}

func (m *Module) handleSubtitleIngest(w http.ResponseWriter, r *http.Request) {
	cfg := m.subtitleConfig()
	if !cfg.Enabled {
		writeSubtitleJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "subtitles are disabled"})
		return
	}
	streamKey, ok := m.subtitleStream(w, r, true)
	if !ok {
		return
	}
	limit := int64(cfg.MaxCuesPerRequest) * int64(cfg.MaxTextBytes+64)
	if limit < 64<<10 {
		limit = 64 << 10
	}
	if limit > maxSubtitleRequestBytes {
		limit = maxSubtitleRequestBytes
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decoder.DisallowUnknownFields()
	var request struct {
		Cues []SubtitleCue `json:"cues"`
	}
	if err := decoder.Decode(&request); err != nil {
		writeSubtitleJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid subtitle request body"})
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeSubtitleJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid subtitle request body"})
		return
	}
	cues, err := validateSubtitleCues(request.Cues, cfg)
	if err != nil {
		writeSubtitleJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	total := m.subtitles.add(streamKey, cues, cfg.MaxCues)
	writeSubtitleJSON(w, http.StatusOK, map[string]any{"accepted": len(cues), "total": total})
}

func (m *Module) handleSubtitleClear(w http.ResponseWriter, r *http.Request) {
	cfg := m.subtitleConfig()
	if !cfg.Enabled {
		writeSubtitleJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "subtitles are disabled"})
		return
	}
	streamKey, ok := m.subtitleStream(w, r, false)
	if !ok {
		return
	}
	m.subtitles.clear(streamKey)
	writeSubtitleJSON(w, http.StatusOK, map[string]any{"cleared": true})
}

func (m *Module) handleSubtitleList(w http.ResponseWriter, r *http.Request) {
	cfg := m.subtitleConfig()
	if !cfg.Enabled {
		writeSubtitleJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "subtitles are disabled"})
		return
	}
	streamKey, ok := m.subtitleStream(w, r, false)
	if !ok {
		return
	}
	cues := m.subtitles.snapshot(streamKey)
	if cues == nil {
		cues = []SubtitleCue{}
	}
	writeSubtitleJSON(w, http.StatusOK, map[string]any{"stream_key": streamKey, "cues": cues})
}

// serveHLSMaster serves a single-variant master playlist. The media playlist
// remains at the existing /{app}/{key}.m3u8 path.
func (m *Module) serveHLSMaster(w http.ResponseWriter, _ *http.Request, streamKey string) {
	stream, found := m.server.StreamHub().Find(streamKey)
	if !found || stream.State() != core.StreamStatePublishing {
		writeHTTPError(w, "stream not found or not publishing", http.StatusNotFound)
		return
	}
	cfg := m.subtitleConfig()
	burned := false
	if _, enabled := m.burnInConfig(); enabled {
		burned = streamHasVideo(stream)
	}
	body := buildHLSMasterPlaylist(streamKey, stream.Stats().BitrateKbps, cfg.Enabled, burned, stream.AIGCState())
	m.setCORSHeaders(w)
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	_ = writeHTTPResponse(w, []byte(body), httpStreamWriteTimeout)
}

// serveSubtitlePlaylist serves the WebVTT media playlist. It mirrors the HLS
// or LL-HLS segment window so clients can align renditions by sequence number.
func (m *Module) serveSubtitlePlaylist(w http.ResponseWriter, _ *http.Request, streamKey string) {
	if !m.subtitleConfig().Enabled {
		writeHTTPError(w, "subtitles are disabled", http.StatusNotFound)
		return
	}
	stream, found := m.server.StreamHub().Find(streamKey)
	if !found || stream.State() != core.StreamStatePublishing {
		writeHTTPError(w, "stream not found or not publishing", http.StatusNotFound)
		return
	}
	segments := m.subtitleSegments(streamKey, stream)
	if len(segments) == 0 {
		writeHTTPError(w, "initial subtitle segment not ready", http.StatusServiceUnavailable)
		return
	}
	body := buildSubtitleMediaPlaylist(segments)
	m.setCORSHeaders(w)
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	_ = writeHTTPResponse(w, []byte(body), httpStreamWriteTimeout)
}

func (m *Module) serveSubtitleSegment(w http.ResponseWriter, _ *http.Request, streamKey string, seq int) {
	if !m.subtitleConfig().Enabled {
		writeHTTPError(w, "subtitles are disabled", http.StatusNotFound)
		return
	}
	stream, found := m.server.StreamHub().Find(streamKey)
	if !found || stream.State() != core.StreamStatePublishing {
		writeHTTPError(w, "stream not found or not publishing", http.StatusNotFound)
		return
	}
	var segment *subtitleSegment
	for _, candidate := range m.subtitleSegments(streamKey, stream) {
		if candidate.SeqNum == seq {
			copied := candidate
			segment = &copied
			break
		}
	}
	if segment == nil {
		writeHTTPError(w, "subtitle segment not found", http.StatusNotFound)
		return
	}
	body := buildWebVTT(m.subtitles.snapshot(streamKey), segment.StartMS, segment.EndMS)
	m.setCORSHeaders(w)
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=5")
	_ = writeHTTPResponse(w, body, httpStreamWriteTimeout)
}

func (m *Module) subtitleSegments(streamKey string, stream *core.Stream) []subtitleSegment {
	if m.server.Config().HTTP.LLHLS.Enabled {
		if manager := m.getOrCreateLLHLS(streamKey, stream); manager != nil {
			return manager.SubtitleSegments()
		}
		return nil
	}
	if manager := m.getOrCreateHLS(streamKey, stream); manager != nil {
		return manager.SubtitleSegments()
	}
	return nil
}

func writeSubtitleJSON(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}

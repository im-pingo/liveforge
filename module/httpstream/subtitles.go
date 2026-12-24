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
	defaultSubtitleMaxLanguages      = 8
	maxSubtitleLanguages             = 64
	maxSubtitleTracks                = 1024
	maxSubtitleCueDuration           = 10 * time.Minute
	maxSubtitleRequestBytes          = 1 << 20
	subtitleLanguageUnd              = "und"
)

// errSubtitleLanguageLimit reports that a stream already tracks the maximum
// number of subtitle languages.
var errSubtitleLanguageLimit = errors.New("subtitle language limit reached")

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
	ProgramTime   time.Time
	Discontinuity bool
}

type subtitleTrack struct {
	mu        sync.RWMutex
	languages map[string][]SubtitleCue
}

// subtitleRegistry bounds cue memory per stream and the number of tracked
// streams. Cues are grouped by canonical BCP-47 language tag and reset when a
// new publisher generation starts; they are removed when a stream is destroyed.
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
	track := &subtitleTrack{languages: make(map[string][]SubtitleCue)}
	r.tracks[streamKey] = track
	r.order = append(r.order, streamKey)
	return track
}

// add appends cues to the stream's legacy untagged ("und") track.
func (r *subtitleRegistry) add(streamKey string, cues []SubtitleCue, maxCues int) int {
	total, _ := r.addLanguage(streamKey, subtitleLanguageUnd, cues, maxCues, 0)
	return total
}

// addLanguage appends cues to one language track. A new language is rejected
// with errSubtitleLanguageLimit when maxLanguages tracks already exist; an
// existing language keeps accepting cues at the limit.
func (r *subtitleRegistry) addLanguage(streamKey, language string, cues []SubtitleCue, maxCues, maxLanguages int) (int, error) {
	lang, err := normalizeSubtitleLanguage(language)
	if err != nil {
		return 0, err
	}
	track := r.track(streamKey)
	track.mu.Lock()
	defer track.mu.Unlock()
	if track.languages == nil {
		track.languages = make(map[string][]SubtitleCue)
	}
	existing, ok := track.languages[lang]
	if !ok && maxLanguages > 0 && len(track.languages) >= maxLanguages {
		return 0, errSubtitleLanguageLimit
	}
	existing = append(existing, cues...)
	sort.SliceStable(existing, func(i, j int) bool {
		if existing[i].StartMS == existing[j].StartMS {
			return existing[i].EndMS < existing[j].EndMS
		}
		return existing[i].StartMS < existing[j].StartMS
	})
	if maxCues <= 0 {
		maxCues = defaultSubtitleMaxCues
	}
	if len(existing) > maxCues {
		existing = append([]SubtitleCue(nil), existing[len(existing)-maxCues:]...)
	}
	track.languages[lang] = existing
	return len(existing), nil
}

// languages returns the stream's tracked language tags in lexical order.
func (r *subtitleRegistry) languages(streamKey string) []string {
	r.mu.Lock()
	track, ok := r.tracks[streamKey]
	r.mu.Unlock()
	if !ok {
		return nil
	}
	track.mu.RLock()
	defer track.mu.RUnlock()
	if len(track.languages) == 0 {
		return nil
	}
	out := make([]string, 0, len(track.languages))
	for lang := range track.languages {
		out = append(out, lang)
	}
	sort.Strings(out)
	return out
}

// defaultLanguage picks the rendition advertised as DEFAULT=YES: the "und"
// track when present, otherwise the lexically first language.
func (r *subtitleRegistry) defaultLanguage(streamKey string) string {
	languages := r.languages(streamKey)
	if len(languages) == 0 {
		return ""
	}
	for _, lang := range languages {
		if lang == subtitleLanguageUnd {
			return lang
		}
	}
	return languages[0]
}

// snapshotLanguage returns a copy of one language track's cues.
func (r *subtitleRegistry) snapshotLanguage(streamKey, language string) []SubtitleCue {
	lang, err := normalizeSubtitleLanguage(language)
	if err != nil {
		return nil
	}
	r.mu.Lock()
	track, ok := r.tracks[streamKey]
	r.mu.Unlock()
	if !ok {
		return nil
	}
	track.mu.RLock()
	defer track.mu.RUnlock()
	cues, ok := track.languages[lang]
	if !ok || len(cues) == 0 {
		return nil
	}
	return append([]SubtitleCue(nil), cues...)
}

// snapshotDefault returns the cues of the stream's default language track.
func (r *subtitleRegistry) snapshotDefault(streamKey string) []SubtitleCue {
	lang := r.defaultLanguage(streamKey)
	if lang == "" {
		return nil
	}
	return r.snapshotLanguage(streamKey, lang)
}

// snapshot returns the legacy untagged track.
func (r *subtitleRegistry) snapshot(streamKey string) []SubtitleCue {
	return r.snapshotLanguage(streamKey, subtitleLanguageUnd)
}

// clearLanguage removes one language track and drops the stream entry when no
// language remains.
func (r *subtitleRegistry) clearLanguage(streamKey, language string) {
	lang, err := normalizeSubtitleLanguage(language)
	if err != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	track, ok := r.tracks[streamKey]
	if !ok {
		return
	}
	track.mu.Lock()
	delete(track.languages, lang)
	empty := len(track.languages) == 0
	track.mu.Unlock()
	if empty {
		delete(r.tracks, streamKey)
		r.order = removeSubtitleKey(r.order, streamKey)
	}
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

// normalizeSubtitleLanguage canonicalizes a BCP-47-like tag: language is
// lowercase, 4-letter scripts are title-cased, 2-letter regions are
// uppercase, and numeric region codes are kept as-is. An empty tag maps to
// "und".
func normalizeSubtitleLanguage(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return subtitleLanguageUnd, nil
	}
	if len(trimmed) > 35 {
		return "", fmt.Errorf("invalid language tag %q", raw)
	}
	parts := strings.Split(trimmed, "-")
	if len(parts) == 0 || len(parts) > 8 {
		return "", fmt.Errorf("invalid language tag %q", raw)
	}
	out := make([]string, 0, len(parts))
	for i, part := range parts {
		if part == "" || len(part) > 8 || !isASCIIAlnum(part) {
			return "", fmt.Errorf("invalid language tag %q", raw)
		}
		if i == 0 {
			if len(part) < 2 || !isASCIIAlpha(part) {
				return "", fmt.Errorf("invalid language tag %q", raw)
			}
			out = append(out, strings.ToLower(part))
			continue
		}
		switch {
		case len(part) == 4 && isASCIIAlpha(part):
			out = append(out, strings.ToUpper(part[:1])+strings.ToLower(part[1:]))
		case len(part) == 2 && isASCIIAlpha(part):
			out = append(out, strings.ToUpper(part))
		default:
			out = append(out, strings.ToLower(part))
		}
	}
	return strings.Join(out, "-"), nil
}

func isASCIIAlpha(value string) bool {
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
			return false
		}
	}
	return len(value) > 0
}

func isASCIIAlnum(value string) bool {
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return false
		}
	}
	return len(value) > 0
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

// hlsAudioRendition is one EXT-X-MEDIA TYPE=AUDIO entry advertised in the HLS
// master playlist.
type hlsAudioRendition struct {
	Name     string
	Language string
	URI      string
	Default  bool
}

// hlsMasterOptions collects the variants advertised by the HLS master
// playlist: the source media playlist, subtitle renditions, the optional
// burned-in variant, dubbed audio renditions, and AIGC session data.
type hlsMasterOptions struct {
	StreamKey         string
	BandwidthKbps     int64
	Subtitles         bool
	SubtitleLanguages []string
	SubtitleDefault   string
	Burned            bool
	Audio             []hlsAudioRendition
	AIGC              *core.AIGCState
}

// buildHLSMasterPlaylist advertises the source media-playlist variant, the
// WebVTT renditions, the optional burned-in variant, the optional dubbed audio
// group, and any AIGC session data for the stream.
func buildHLSMasterPlaylist(opts hlsMasterOptions) string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n")
	b.WriteString(buildAIGCSessionData(opts.AIGC))
	languages := opts.SubtitleLanguages
	if opts.Subtitles && len(languages) == 0 {
		languages = []string{subtitleLanguageUnd}
	}
	defaultLanguage := opts.SubtitleDefault
	if defaultLanguage == "" && len(languages) > 0 {
		defaultLanguage = languages[0]
		for _, lang := range languages {
			if lang == subtitleLanguageUnd {
				defaultLanguage = lang
				break
			}
		}
	}
	if opts.Subtitles {
		for _, lang := range languages {
			name := lang
			uri := "subtitles/" + url.PathEscape(lang) + ".m3u8"
			if lang == subtitleLanguageUnd {
				name = "Subtitles"
				uri = "subtitles.m3u8"
			}
			defaultValue := "NO"
			if lang == defaultLanguage {
				defaultValue = "YES"
			}
			fmt.Fprintf(&b, `#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="subs",NAME="%s",DEFAULT=%s,AUTOSELECT=YES,FORCED=NO,LANGUAGE="%s",URI="%s"`+"\n",
				sanitizeHLSQuoted(name), defaultValue, sanitizeHLSQuoted(lang), sanitizeHLSQuoted(uri))
		}
	}
	for _, rendition := range opts.Audio {
		defaultValue := "NO"
		if rendition.Default {
			defaultValue = "YES"
		}
		fmt.Fprintf(&b, `#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio",NAME="%s",DEFAULT=%s,AUTOSELECT=YES,LANGUAGE="%s",URI="%s"`+"\n",
			sanitizeHLSQuoted(rendition.Name), defaultValue, sanitizeHLSQuoted(rendition.Language), sanitizeHLSQuoted(rendition.URI))
	}
	bandwidth := opts.BandwidthKbps * 1000
	if bandwidth <= 0 {
		bandwidth = 1
	}
	attrs := fmt.Sprintf("#EXT-X-STREAM-INF:BANDWIDTH=%d", bandwidth)
	if opts.Subtitles {
		attrs += `,SUBTITLES="subs"`
	}
	if len(opts.Audio) > 0 {
		attrs += `,AUDIO="audio"`
	}
	b.WriteString(attrs + "\n")
	fmt.Fprintf(&b, "../%s.m3u8\n", url.PathEscape(path.Base(opts.StreamKey)))
	if opts.Burned {
		fmt.Fprintf(&b, "#EXT-X-STREAM-INF:BANDWIDTH=%d\nburned.m3u8\n", bandwidth)
	}
	return b.String()
}

// buildSubtitleMediaPlaylist mirrors the media segment window for one
// language. Subtitle segments use the same sequence numbers so clients pair
// them by position. The legacy "und" track keeps the unprefixed paths.
func buildSubtitleMediaPlaylist(segments []subtitleSegment, language string) string {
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
	prefix := "subtitles"
	if language != "" && language != subtitleLanguageUnd {
		prefix = "subtitles/" + url.PathEscape(language)
	}
	for _, seg := range segments {
		if seg.Discontinuity {
			b.WriteString("#EXT-X-DISCONTINUITY\n")
		}
		if !seg.ProgramTime.IsZero() {
			fmt.Fprintf(&b, "#EXT-X-PROGRAM-DATE-TIME:%s\n", formatHLSProgramDateTime(seg.ProgramTime))
		}
		fmt.Fprintf(&b, "#EXTINF:%.3f,\n%s/%d.vtt\n", seg.Duration, prefix, seg.SeqNum)
	}
	return b.String()
}

// subtitleRoute is the parsed form of a subtitle, burned-in, or dub path below
// /{app}/{key}/.
type subtitleRoute struct {
	App      string
	Key      string
	Language string
	Action   string
	Seq      int
	Ext      string
}

// parseSubtitlePath recognizes the master playlist, per-language subtitle
// playlists and segments, the legacy untagged subtitle paths, the burned-in
// variant, and dubbed audio playlists, init segments, and media segments while
// preserving nested stream keys. Dub language tags must already be canonical.
func parseSubtitlePath(urlPath string) (subtitleRoute, bool) {
	cleaned := path.Clean(urlPath)
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "" || cleaned == "." {
		return subtitleRoute{}, false
	}
	parts := strings.Split(cleaned, "/")
	n := len(parts)
	last := parts[n-1]
	route := subtitleRoute{}
	switch {
	case last == "master.m3u8":
		route.Action = "master"
		parts = parts[:n-1]
	case last == "subtitles.m3u8":
		route.Action = "playlist"
		route.Language = subtitleLanguageUnd
		parts = parts[:n-1]
	case last == "burned.m3u8":
		route.Action = "burned_playlist"
		parts = parts[:n-1]
	case strings.HasSuffix(last, ".m3u8") && n >= 2 && parts[n-2] == "subtitles":
		lang, ok := parseSubtitleLanguageSegment(strings.TrimSuffix(last, ".m3u8"), false)
		if !ok {
			return subtitleRoute{}, false
		}
		route.Action = "playlist"
		route.Language = lang
		parts = parts[:n-2]
	case strings.HasSuffix(last, ".m3u8") && n >= 2 && parts[n-2] == "dub":
		lang, ok := parseSubtitleLanguageSegment(strings.TrimSuffix(last, ".m3u8"), true)
		if !ok {
			return subtitleRoute{}, false
		}
		route.Action = "dub_playlist"
		route.Language = lang
		parts = parts[:n-2]
	case last == "init.mp4" && n >= 3 && parts[n-3] == "dub":
		lang, ok := parseSubtitleLanguageSegment(parts[n-2], true)
		if !ok {
			return subtitleRoute{}, false
		}
		route.Action = "dub_init"
		route.Language = lang
		parts = parts[:n-3]
	case strings.HasSuffix(last, ".vtt"):
		seq, ok := parseSubtitleSeq(strings.TrimSuffix(last, ".vtt"))
		if !ok {
			return subtitleRoute{}, false
		}
		switch {
		case n >= 2 && parts[n-2] == "subtitles":
			route.Action = "segment"
			route.Language = subtitleLanguageUnd
			route.Seq = seq
			parts = parts[:n-2]
		case n >= 3 && parts[n-3] == "subtitles":
			lang, ok := parseSubtitleLanguageSegment(parts[n-2], false)
			if !ok {
				return subtitleRoute{}, false
			}
			route.Action = "segment"
			route.Language = lang
			route.Seq = seq
			parts = parts[:n-3]
		default:
			return subtitleRoute{}, false
		}
	case strings.HasSuffix(last, ".ts"):
		seq, ok := parseSubtitleSeq(strings.TrimSuffix(last, ".ts"))
		if !ok {
			return subtitleRoute{}, false
		}
		switch {
		case n >= 2 && parts[n-2] == "burned":
			route.Action = "burned_segment"
			route.Seq = seq
			route.Ext = "ts"
			parts = parts[:n-2]
		case n >= 3 && parts[n-3] == "dub":
			lang, ok := parseSubtitleLanguageSegment(parts[n-2], true)
			if !ok {
				return subtitleRoute{}, false
			}
			route.Action = "dub_segment"
			route.Language = lang
			route.Seq = seq
			route.Ext = "ts"
			parts = parts[:n-3]
		default:
			return subtitleRoute{}, false
		}
	case strings.HasSuffix(last, ".m4s"):
		seq, ok := parseSubtitleSeq(strings.TrimSuffix(last, ".m4s"))
		if !ok || n < 3 || parts[n-3] != "dub" {
			return subtitleRoute{}, false
		}
		lang, ok := parseSubtitleLanguageSegment(parts[n-2], true)
		if !ok {
			return subtitleRoute{}, false
		}
		route.Action = "dub_segment"
		route.Language = lang
		route.Seq = seq
		route.Ext = "m4s"
		parts = parts[:n-3]
	default:
		return subtitleRoute{}, false
	}
	if len(parts) == 0 {
		return subtitleRoute{}, false
	}
	for _, part := range parts {
		if part == "" {
			return subtitleRoute{}, false
		}
	}
	if len(parts) == 1 {
		route.Key = parts[0]
		return route, true
	}
	route.App = parts[0]
	route.Key = strings.Join(parts[1:], "/")
	return route, true
}

func parseSubtitleLanguageSegment(raw string, dub bool) (string, bool) {
	if raw == "" {
		return "", false
	}
	lang, err := normalizeSubtitleLanguage(raw)
	if err != nil {
		return "", false
	}
	if dub && (lang == subtitleLanguageUnd || lang != raw) {
		return "", false
	}
	return lang, true
}

func parseSubtitleSeq(raw string) (int, bool) {
	if raw == "" {
		return 0, false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, false
		}
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 {
		return 0, false
	}
	return value, true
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
		Language string        `json:"language"`
		Cues     []SubtitleCue `json:"cues"`
	}
	if err := decoder.Decode(&request); err != nil {
		writeSubtitleJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid subtitle request body"})
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeSubtitleJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid subtitle request body"})
		return
	}
	language, err := normalizeSubtitleLanguage(request.Language)
	if err != nil {
		writeSubtitleJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	cues, err := validateSubtitleCues(request.Cues, cfg)
	if err != nil {
		writeSubtitleJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	maxLanguages := cfg.MaxLanguages
	if maxLanguages <= 0 {
		maxLanguages = defaultSubtitleMaxLanguages
	}
	total, err := m.subtitles.addLanguage(streamKey, language, cues, cfg.MaxCues, maxLanguages)
	if err != nil {
		if errors.Is(err, errSubtitleLanguageLimit) {
			writeSubtitleJSON(w, http.StatusUnprocessableEntity, map[string]string{
				"error": fmt.Sprintf("stream supports at most %d subtitle languages", maxLanguages),
			})
			return
		}
		writeSubtitleJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeSubtitleJSON(w, http.StatusOK, map[string]any{"language": language, "accepted": len(cues), "total": total})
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
	requested := strings.TrimSpace(r.URL.Query().Get("language"))
	if requested != "" {
		language, err := normalizeSubtitleLanguage(requested)
		if err != nil {
			writeSubtitleJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		m.subtitles.clearLanguage(streamKey, language)
		writeSubtitleJSON(w, http.StatusOK, map[string]any{"cleared": true, "language": language})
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
	languages := m.subtitles.languages(streamKey)
	if languages == nil {
		languages = []string{}
	}
	language := m.subtitles.defaultLanguage(streamKey)
	if requested := strings.TrimSpace(r.URL.Query().Get("language")); requested != "" {
		normalized, err := normalizeSubtitleLanguage(requested)
		if err != nil {
			writeSubtitleJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		language = normalized
	}
	if language == "" {
		language = subtitleLanguageUnd
	}
	cues := m.subtitles.snapshotLanguage(streamKey, language)
	if cues == nil {
		cues = []SubtitleCue{}
	}
	writeSubtitleJSON(w, http.StatusOK, map[string]any{
		"stream_key": streamKey,
		"language":   language,
		"languages":  languages,
		"cues":       cues,
	})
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
	languages := m.subtitles.languages(streamKey)
	defaultLanguage := m.subtitles.defaultLanguage(streamKey)
	if len(languages) == 0 {
		languages = []string{subtitleLanguageUnd}
		defaultLanguage = subtitleLanguageUnd
	}
	body := buildHLSMasterPlaylist(hlsMasterOptions{
		StreamKey:         streamKey,
		BandwidthKbps:     stream.Stats().BitrateKbps,
		Subtitles:         cfg.Enabled,
		SubtitleLanguages: languages,
		SubtitleDefault:   defaultLanguage,
		Burned:            burned,
		Audio:             m.dubAudioRenditions(streamKey),
		AIGC:              stream.AIGCState(),
	})
	m.setCORSHeaders(w)
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	_ = writeHTTPResponse(w, []byte(body), httpStreamWriteTimeout)
}

// serveSubtitlePlaylist serves the WebVTT media playlist for one language. It
// mirrors the HLS or LL-HLS segment window so clients can align renditions by
// sequence number.
func (m *Module) serveSubtitlePlaylist(w http.ResponseWriter, _ *http.Request, streamKey, language string) {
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
	if language == "" {
		language = subtitleLanguageUnd
	}
	body := buildSubtitleMediaPlaylist(segments, language)
	m.setCORSHeaders(w)
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	_ = writeHTTPResponse(w, []byte(body), httpStreamWriteTimeout)
}

func (m *Module) serveSubtitleSegment(w http.ResponseWriter, _ *http.Request, streamKey, language string, seq int) {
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
	if language == "" {
		language = subtitleLanguageUnd
	}
	body := buildWebVTT(m.subtitles.snapshotLanguage(streamKey, language), segment.StartMS, segment.EndMS)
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

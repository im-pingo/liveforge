package httpstream

import (
	"fmt"
	"math"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

const defaultDubMaxRenditions = 8

func (m *Module) dubConfig() config.HLSDubConfig {
	if m.server == nil {
		return config.HLSDubConfig{}
	}
	return m.server.Config().HTTP.Dubs
}

// dubStreamKey builds the companion stream key
// "<streamKey><suffix><language>".
func dubStreamKey(streamKey, suffix, language string) string {
	return streamKey + suffix + language
}

// dubLanguages lists publishing companion streams for the primary stream,
// sorted by language tag and bounded by max_renditions. Companion tags must be
// canonical, non-"und" BCP-47 tags.
func (m *Module) dubLanguages(streamKey string) []string {
	cfg := m.dubConfig()
	if !cfg.Enabled || cfg.Suffix == "" || m.server == nil {
		return nil
	}
	limit := cfg.MaxRenditions
	if limit <= 0 {
		limit = defaultDubMaxRenditions
	}
	prefix := streamKey + cfg.Suffix
	hub := m.server.StreamHub()
	var languages []string
	for _, key := range hub.Keys() {
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		raw := strings.TrimPrefix(key, prefix)
		lang, err := normalizeSubtitleLanguage(raw)
		if err != nil || lang == subtitleLanguageUnd || lang != raw {
			continue
		}
		stream, found := hub.Find(key)
		if !found || stream.State() != core.StreamStatePublishing {
			continue
		}
		languages = append(languages, lang)
	}
	sort.Strings(languages)
	if len(languages) > limit {
		languages = languages[:limit]
	}
	return languages
}

// dubAudioRenditions builds the master playlist's AUDIO group: the original
// muxed programme followed by one rendition per publishing dub companion.
// Without companions it returns nil so the master advertises no audio group.
func (m *Module) dubAudioRenditions(streamKey string) []hlsAudioRendition {
	languages := m.dubLanguages(streamKey)
	if len(languages) == 0 {
		return nil
	}
	renditions := make([]hlsAudioRendition, 0, len(languages)+1)
	renditions = append(renditions, hlsAudioRendition{
		Name:     "Original",
		Language: subtitleLanguageUnd,
		URI:      "../" + url.PathEscape(path.Base(streamKey)) + ".m3u8",
		Default:  true,
	})
	for _, lang := range languages {
		renditions = append(renditions, hlsAudioRendition{
			Name:     lang,
			Language: lang,
			URI:      "dub/" + lang + ".m3u8",
		})
	}
	return renditions
}

// dubContainer reports the packaging of companion segments: fMP4 when LL-HLS
// is enabled with its fmp4 container, otherwise MPEG-TS.
func (m *Module) dubContainer() string {
	if m.server != nil {
		cfg := m.server.Config().HTTP.LLHLS
		if cfg.Enabled && strings.ToLower(strings.TrimSpace(cfg.Container)) != "ts" {
			return "fmp4"
		}
	}
	return "ts"
}

// dubCompanion resolves a publishing primary stream and its publishing dub
// companion for a canonical, non-"und" language tag.
func (m *Module) dubCompanion(streamKey, language string) (string, *core.Stream, *core.Stream, bool) {
	cfg := m.dubConfig()
	if !cfg.Enabled || cfg.Suffix == "" || m.server == nil {
		return "", nil, nil, false
	}
	hub := m.server.StreamHub()
	primary, found := hub.Find(streamKey)
	if !found || primary.State() != core.StreamStatePublishing {
		return "", nil, nil, false
	}
	trimmed := strings.TrimSpace(language)
	lang, err := normalizeSubtitleLanguage(trimmed)
	if err != nil || lang == subtitleLanguageUnd || lang != trimmed {
		return "", nil, nil, false
	}
	companionKey := dubStreamKey(streamKey, cfg.Suffix, lang)
	companion, found := hub.Find(companionKey)
	if !found || companion.State() != core.StreamStatePublishing {
		return "", nil, nil, false
	}
	return companionKey, primary, companion, true
}

// dubPlaybackAnchor derives the companion playlist's program-time anchor from
// the primary stream's first HLS segment so dub timestamps line up with the
// video timeline even when the companion started later.
func (m *Module) dubPlaybackAnchor(streamKey string, primary *core.Stream) *hlsPlaybackAnchor {
	segments := m.subtitleSegments(streamKey, primary)
	if len(segments) == 0 || segments[0].ProgramTime.IsZero() {
		return nil
	}
	return &hlsPlaybackAnchor{startDTS: segments[0].StartMS, programTime: segments[0].ProgramTime}
}

// buildDubMediaPlaylist mirrors a companion stream's completed segments as an
// audio rendition playlist. Segment URIs live under dub/<language>/; fMP4
// playlists carry an EXT-X-MAP init segment. EXT-X-PROGRAM-DATE-TIME prefers
// the primary stream's anchor and falls back to the companion's own program
// time.
func buildDubMediaPlaylist(segments []subtitleSegment, language, container string, anchor *hlsPlaybackAnchor) string {
	var b strings.Builder
	fmp4 := container == "fmp4"
	version := 3
	if fmp4 {
		version = 7
	}
	fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-VERSION:%d\n", version)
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
	if fmp4 {
		fmt.Fprintf(&b, "#EXT-X-MAP:URI=\"dub/%s/init.mp4\"\n", language)
	}
	ext := "ts"
	if fmp4 {
		ext = "m4s"
	}
	for _, seg := range segments {
		if seg.Discontinuity {
			b.WriteString("#EXT-X-DISCONTINUITY\n")
		}
		var programTime time.Time
		if anchor != nil && !anchor.programTime.IsZero() {
			programTime = anchor.timeAt(seg.StartMS)
		} else {
			programTime = seg.ProgramTime
		}
		if !programTime.IsZero() {
			fmt.Fprintf(&b, "#EXT-X-PROGRAM-DATE-TIME:%s\n", formatHLSProgramDateTime(programTime))
		}
		fmt.Fprintf(&b, "#EXTINF:%.3f,\ndub/%s/%d.%s\n", seg.Duration, language, seg.SeqNum, ext)
	}
	return b.String()
}

// serveDubPlaylist serves the audio rendition playlist for one dub language.
func (m *Module) serveDubPlaylist(w http.ResponseWriter, _ *http.Request, streamKey, language string) {
	companionKey, primary, companion, ok := m.dubCompanion(streamKey, language)
	if !ok {
		writeHTTPError(w, "dub rendition not found or not publishing", http.StatusNotFound)
		return
	}
	segments := m.subtitleSegments(companionKey, companion)
	if len(segments) == 0 {
		writeHTTPError(w, "initial dub segment not ready", http.StatusServiceUnavailable)
		return
	}
	body := buildDubMediaPlaylist(segments, language, m.dubContainer(), m.dubPlaybackAnchor(streamKey, primary))
	m.setCORSHeaders(w)
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	_ = writeHTTPResponse(w, []byte(body), httpStreamWriteTimeout)
}

// serveDubInit serves the fMP4 initialization segment of an LL-HLS dub
// companion.
func (m *Module) serveDubInit(w http.ResponseWriter, _ *http.Request, streamKey, language string) {
	if !m.server.Config().HTTP.LLHLS.Enabled || m.dubContainer() != "fmp4" {
		writeHTTPError(w, "dub init segment not found", http.StatusNotFound)
		return
	}
	companionKey, _, companion, ok := m.dubCompanion(streamKey, language)
	if !ok {
		writeHTTPError(w, "dub rendition not found or not publishing", http.StatusNotFound)
		return
	}
	manager := m.getOrCreateLLHLS(companionKey, companion)
	if manager == nil || manager.SegmentCount() == 0 {
		writeHTTPError(w, "dub init segment not found", http.StatusNotFound)
		return
	}
	data, ok := manager.GetInitSegment()
	if !ok || len(data) == 0 {
		writeHTTPError(w, "dub init segment not found", http.StatusNotFound)
		return
	}
	m.setCORSHeaders(w)
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	_ = writeHTTPResponse(w, data, httpStreamWriteTimeout)
}

// serveDubSegment serves one full media segment of a dub companion. The
// extension must match the configured container: .m4s for fMP4 LL-HLS and
// .ts for MPEG-TS.
func (m *Module) serveDubSegment(w http.ResponseWriter, _ *http.Request, streamKey, language string, seq int, ext string) {
	companionKey, _, companion, ok := m.dubCompanion(streamKey, language)
	if !ok {
		writeHTTPError(w, "dub rendition not found or not publishing", http.StatusNotFound)
		return
	}
	container := m.dubContainer()
	expectedExt := "ts"
	if container == "fmp4" {
		expectedExt = "m4s"
	}
	if ext != expectedExt {
		writeHTTPError(w, "dub segment not found", http.StatusNotFound)
		return
	}
	var data []byte
	var found bool
	cacheControl := "public, max-age=10"
	if m.server.Config().HTTP.LLHLS.Enabled {
		if manager := m.getOrCreateLLHLS(companionKey, companion); manager != nil {
			data, found = manager.GetFullSegment(seq)
		}
		if container == "fmp4" {
			cacheControl = "public, max-age=60"
		}
	} else if manager := m.getOrCreateHLS(companionKey, companion); manager != nil {
		data, found = manager.GetSegment(seq)
	}
	if !found {
		writeHTTPError(w, "dub segment not found", http.StatusNotFound)
		return
	}
	contentType := "video/mp2t"
	if container == "fmp4" {
		contentType = "video/mp4"
	}
	m.setCORSHeaders(w)
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", cacheControl)
	_ = writeHTTPResponse(w, data, httpStreamWriteTimeout)
}

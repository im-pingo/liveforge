package httpstream

import (
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"sort"
	"strings"
	"time"
)

const (
	metadataDateRangeClass = "com.liveforge.metadata"
	subtitleDateRangeClass = "com.liveforge.subtitle"
	// maxDateRangeDataBytes bounds the event JSON embedded in a playlist as a
	// hexadecimal client attribute. Larger payloads stay available through the
	// metadata API.
	maxDateRangeDataBytes = 256
)

// hlsDateRangeAttr is one EXT-X-DATERANGE client attribute. Hex attributes
// render as 0x-encoded bytes so arbitrary JSON survives the quoted-string
// restrictions of the playlist syntax.
type hlsDateRangeAttr struct {
	Name string
	Text string
	Hex  []byte
}

// hlsDateRange is a timed AI event or subtitle cue in the stream's media DTS
// domain. Live HLS playlists anchor it to the playback timeline with
// EXT-X-DATERANGE.
type hlsDateRange struct {
	ID         string
	Class      string
	StartMS    int64
	DurationMS int64
	Attrs      []hlsDateRangeAttr
}

// hlsPlaybackAnchor maps media DTS milliseconds to wall-clock playback time
// using the EXT-X-PROGRAM-DATE-TIME of the first segment in the window.
type hlsPlaybackAnchor struct {
	startDTS    int64
	programTime time.Time
}

func (a hlsPlaybackAnchor) timeAt(dtsMS int64) time.Time {
	return a.programTime.Add(time.Duration(dtsMS-a.startDTS) * time.Millisecond)
}

// formatHLSDateRange renders one EXT-X-DATERANGE tag. DURATION and END-DATE are
// derived from the same millisecond duration so they stay consistent.
func formatHLSDateRange(ev hlsDateRange, start time.Time) string {
	if ev.ID == "" || start.IsZero() {
		return ""
	}
	parts := []string{
		fmt.Sprintf(`ID="%s"`, sanitizeHLSQuoted(ev.ID)),
		fmt.Sprintf(`CLASS="%s"`, sanitizeHLSQuoted(ev.Class)),
		fmt.Sprintf(`START-DATE="%s"`, formatHLSProgramDateTime(start)),
	}
	if ev.DurationMS > 0 {
		end := start.Add(time.Duration(ev.DurationMS) * time.Millisecond)
		parts = append(parts,
			fmt.Sprintf(`END-DATE="%s"`, formatHLSProgramDateTime(end)),
			fmt.Sprintf(`DURATION=%.3f`, float64(ev.DurationMS)/1000.0),
		)
	}
	for _, attr := range ev.Attrs {
		if attr.Name == "" {
			continue
		}
		if len(attr.Hex) > 0 {
			parts = append(parts, fmt.Sprintf(`%s=0x%s`, attr.Name, hex.EncodeToString(attr.Hex)))
			continue
		}
		parts = append(parts, fmt.Sprintf(`%s="%s"`, attr.Name, sanitizeHLSQuoted(attr.Text)))
	}
	return "#EXT-X-DATERANGE:" + strings.Join(parts, ",") + "\n"
}

// formatHLSDateRanges renders the date ranges returned by source that overlap
// the playlist window, ordered by start time.
func formatHLSDateRanges(anchor hlsPlaybackAnchor, ranges []hlsDateRange) string {
	if len(ranges) == 0 {
		return ""
	}
	ordered := append([]hlsDateRange(nil), ranges...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].StartMS == ordered[j].StartMS {
			return ordered[i].ID < ordered[j].ID
		}
		return ordered[i].StartMS < ordered[j].StartMS
	})
	var b strings.Builder
	for _, ev := range ordered {
		b.WriteString(formatHLSDateRange(ev, anchor.timeAt(ev.StartMS)))
	}
	return b.String()
}

// hlsDateRanges returns the timed metadata events and subtitle cues of a
// stream that overlap [startMS, endMS) in media DTS. It tolerates modules
// constructed without NewModule (tests and embedders).
func (m *Module) hlsDateRanges(streamKey string, startMS, endMS int64) []hlsDateRange {
	if endMS <= startMS {
		return nil
	}
	var out []hlsDateRange
	if m.metadata != nil {
		for _, ev := range m.metadata.snapshot(streamKey) {
			if !dateRangeOverlaps(ev.TimeMS, ev.DurationMS, startMS, endMS) {
				continue
			}
			attrs := []hlsDateRangeAttr{
				{Name: "X-LIVEFORGE-SCHEME", Text: ev.SchemeIDURI},
				{Name: "X-LIVEFORGE-VALUE", Text: ev.Value},
				{Name: "X-LIVEFORGE-TIME-MS", Text: fmt.Sprintf("%d", ev.TimeMS)},
			}
			if ev.DurationMS > 0 {
				attrs = append(attrs, hlsDateRangeAttr{Name: "X-LIVEFORGE-DURATION-MS", Text: fmt.Sprintf("%d", ev.DurationMS)})
			}
			if len(ev.Data) > 0 && len(ev.Data) <= maxDateRangeDataBytes {
				attrs = append(attrs, hlsDateRangeAttr{Name: "X-LIVEFORGE-DATA", Hex: []byte(ev.Data)})
			}
			out = append(out, hlsDateRange{
				ID:         fmt.Sprintf("liveforge-metadata-%d", ev.ID),
				Class:      metadataDateRangeClass,
				StartMS:    ev.TimeMS,
				DurationMS: ev.DurationMS,
				Attrs:      attrs,
			})
		}
	}
	if m.subtitles != nil {
		for _, language := range m.subtitles.languages(streamKey) {
			for _, cue := range m.subtitles.snapshotLanguage(streamKey, language) {
				if cue.EndMS <= cue.StartMS || !dateRangeOverlaps(cue.StartMS, cue.EndMS-cue.StartMS, startMS, endMS) {
					continue
				}
				out = append(out, hlsDateRange{
					ID:         subtitleDateRangeID(language, cue),
					Class:      subtitleDateRangeClass,
					StartMS:    cue.StartMS,
					DurationMS: cue.EndMS - cue.StartMS,
					Attrs: []hlsDateRangeAttr{
						{Name: "X-LIVEFORGE-TEXT", Text: cue.Text},
						{Name: "X-LIVEFORGE-START-MS", Text: fmt.Sprintf("%d", cue.StartMS)},
						{Name: "X-LIVEFORGE-END-MS", Text: fmt.Sprintf("%d", cue.EndMS)},
						{Name: "X-LIVEFORGE-LANGUAGE", Text: language},
					},
				})
			}
		}
	}
	return out
}

func dateRangeOverlaps(startMS, durationMS, windowStartMS, windowEndMS int64) bool {
	if durationMS > 0 {
		return startMS < windowEndMS && startMS+durationMS > windowStartMS
	}
	return startMS >= windowStartMS && startMS < windowEndMS
}

// subtitleDateRangeID derives a stable ID from the language and cue content so
// playlist reloads update the same date range instead of duplicating it and
// identical cues in different languages stay distinct.
func subtitleDateRangeID(language string, cue SubtitleCue) string {
	h := fnv.New64a()
	_, _ = fmt.Fprintf(h, "%s:%d:%d:", language, cue.StartMS, cue.EndMS)
	_, _ = h.Write([]byte(cue.Text))
	return fmt.Sprintf("liveforge-subtitle-%d-%x", cue.StartMS, h.Sum64())
}

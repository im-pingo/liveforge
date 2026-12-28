package httpstream

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/muxer/fmp4"
)

const (
	aigcDateRangeClass = "com.liveforge.aigc"
	aigcEmsgScheme     = "urn:liveforge:aigc:2026"
	aigcSessionPrefix  = "com.liveforge.aigc"
	hlsDateTimeLayout  = "2006-01-02T15:04:05.000Z07:00"
)

func formatHLSProgramDateTime(t time.Time) string {
	return t.UTC().Format(hlsDateTimeLayout)
}

// aigcEffectiveMetadata picks the label advertised as the stream's AIGC
// declaration. A declaration wins over an inbound publisher label; when only
// an inbound label exists it is advertised with source "inbound".
func aigcEffectiveMetadata(state *core.AIGCState) (*core.AIGCMetadata, string) {
	if state == nil {
		return nil, ""
	}
	if state.Declared != nil {
		return state.Declared, "declared"
	}
	if state.Inbound != nil {
		return state.Inbound, "inbound"
	}
	return nil, ""
}

// sanitizeHLSQuoted makes a value safe for an HLS quoted-string attribute.
// Quotes, backslashes, control characters and line breaks are removed.
func sanitizeHLSQuoted(value string) string {
	var b strings.Builder
	for _, r := range value {
		switch {
		case r == '"' || r == '\\' || r < 0x20 || r == 0x7f:
			continue
		default:
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	if len(out) > 256 {
		out = out[:256]
	}
	return out
}

func aigcDateRangeLine(idPrefix string, meta *core.AIGCMetadata, source, declaredBy string, at time.Time) string {
	if meta == nil {
		return ""
	}
	if at.IsZero() {
		return ""
	}
	label := meta.Label
	if label == "" {
		label = core.AIGCDefaultLabel
	}
	parts := []string{
		fmt.Sprintf(`ID="%s-%d"`, idPrefix, at.UnixMilli()),
		fmt.Sprintf(`CLASS="%s"`, aigcDateRangeClass),
		fmt.Sprintf(`START-DATE="%s"`, formatHLSProgramDateTime(at)),
		fmt.Sprintf(`X-LIVEFORGE-AIGC-SOURCE="%s"`, sanitizeHLSQuoted(source)),
		fmt.Sprintf(`X-LIVEFORGE-AIGC-LABEL="%s"`, sanitizeHLSQuoted(label)),
	}
	if generator := sanitizeHLSQuoted(meta.Generator); generator != "" {
		parts = append(parts, fmt.Sprintf(`X-LIVEFORGE-AIGC-GENERATOR="%s"`, generator))
	}
	if provider := sanitizeHLSQuoted(meta.Provider); provider != "" {
		parts = append(parts, fmt.Sprintf(`X-LIVEFORGE-AIGC-PROVIDER="%s"`, provider))
	}
	if contentID := sanitizeHLSQuoted(meta.ContentID); contentID != "" {
		parts = append(parts, fmt.Sprintf(`X-LIVEFORGE-AIGC-CONTENT-ID="%s"`, contentID))
	}
	if by := sanitizeHLSQuoted(declaredBy); by != "" {
		parts = append(parts, fmt.Sprintf(`X-LIVEFORGE-AIGC-DECLARED-BY="%s"`, by))
	}
	return "#EXT-X-DATERANGE:" + strings.Join(parts, ",") + "\n"
}

// formatAIGCDateRanges renders open-ended EXT-X-DATERANGE tags for the stream's
// declared and inbound labels. Each label gets a stable ID anchored at the time
// it was recorded.
func formatAIGCDateRanges(state *core.AIGCState) string {
	if state == nil {
		return ""
	}
	var b strings.Builder
	if state.Declared != nil {
		b.WriteString(aigcDateRangeLine("liveforge-aigc-declared", state.Declared, "declared", state.DeclaredBy, state.DeclaredAt))
	}
	if state.Inbound != nil {
		b.WriteString(aigcDateRangeLine("liveforge-aigc-inbound", state.Inbound, "inbound", "", state.InboundAt))
	}
	return b.String()
}

// buildAIGCSessionData renders EXT-X-SESSION-DATA tags for the HLS master
// playlist describing the stream's AIGC label.
func buildAIGCSessionData(state *core.AIGCState) string {
	meta, source := aigcEffectiveMetadata(state)
	if meta == nil {
		return ""
	}
	label := meta.Label
	if label == "" {
		label = core.AIGCDefaultLabel
	}
	var b strings.Builder
	write := func(id, value string) {
		if value == "" {
			return
		}
		fmt.Fprintf(&b, "#EXT-X-SESSION-DATA:DATA-ID=%q,VALUE=%q\n", aigcSessionPrefix+"."+id, value)
	}
	write("label", sanitizeHLSQuoted(label))
	write("source", source)
	write("generator", sanitizeHLSQuoted(meta.Generator))
	write("provider", sanitizeHLSQuoted(meta.Provider))
	write("content-id", sanitizeHLSQuoted(meta.ContentID))
	return b.String()
}

type aigcEmsgPayload struct {
	Version   int    `json:"v"`
	Label     string `json:"label,omitempty"`
	Generator string `json:"generator,omitempty"`
	Provider  string `json:"provider,omitempty"`
	ContentID string `json:"content_id,omitempty"`
	Source    string `json:"source"`
}

// aigcEmsgBetween synthesizes emsg boxes for an AIGC label whose anchor media
// DTS falls inside [startMS, endMS). The declared label is anchored at the
// keyframe DTS where SEI injection happened; an inbound label is anchored at
// the keyframe DTS where it was first parsed.
func aigcEmsgBetween(state *core.AIGCState, startMS, endMS int64) []fmp4.Emsg {
	if state == nil || endMS <= startMS {
		return nil
	}
	var out []fmp4.Emsg
	if state.Declared != nil && state.Injected > 0 && state.LastInjectedDTS >= startMS && state.LastInjectedDTS < endMS {
		if ev, ok := buildAIGCEmsg(state.Declared, "declared", state.LastInjectedDTS, state.DeclaredAt); ok {
			out = append(out, ev)
		}
	}
	if state.Inbound != nil && state.InboundDTS >= startMS && state.InboundDTS < endMS &&
		(state.Declared == nil || state.InboundDTS != state.LastInjectedDTS) {
		if ev, ok := buildAIGCEmsg(state.Inbound, "inbound", state.InboundDTS, state.InboundAt); ok {
			out = append(out, ev)
		}
	}
	return out
}

func buildAIGCEmsg(meta *core.AIGCMetadata, source string, dts int64, at time.Time) (fmp4.Emsg, bool) {
	if meta == nil {
		return fmp4.Emsg{}, false
	}
	label := meta.Label
	if label == "" {
		label = core.AIGCDefaultLabel
	}
	data, err := json.Marshal(aigcEmsgPayload{
		Version:   1,
		Label:     label,
		Generator: meta.Generator,
		Provider:  meta.Provider,
		ContentID: meta.ContentID,
		Source:    source,
	})
	if err != nil {
		return fmp4.Emsg{}, false
	}
	id := uint32(at.Unix()) // #nosec G115 -- Unix seconds fit until 2106; a wrapped id is still a valid emsg id
	if id == 0 {
		id = 1
	}
	return fmp4.Emsg{
		SchemeIDURI: aigcEmsgScheme,
		Value:       label,
		TimeMS:      dts,
		ID:          id,
		Data:        data,
	}, true
}

// aigcBurnInCue returns a full-window subtitle cue with the AIGC label when
// the stream carries one. Reusing the subtitle overlay gives the explicit
// label on the burned-in HLS rendition without changing the ffmpeg pipeline.
func (m *Module) aigcBurnInCue(streamKey string, startMS, endMS int64) (SubtitleCue, bool) {
	if m.server == nil || endMS <= startMS {
		return SubtitleCue{}, false
	}
	stream, ok := m.server.StreamHub().Find(streamKey)
	if !ok {
		return SubtitleCue{}, false
	}
	state := stream.AIGCState()
	if state == nil {
		return SubtitleCue{}, false
	}
	meta, _ := aigcEffectiveMetadata(state)
	if meta == nil {
		return SubtitleCue{}, false
	}
	label := strings.TrimSpace(meta.Label)
	if label == "" {
		label = core.AIGCDefaultLabel
	}
	details := make([]string, 0, 3)
	for _, value := range []string{meta.Provider, meta.Generator, meta.ContentID} {
		if value = strings.TrimSpace(value); value != "" {
			details = append(details, value)
		}
	}
	text := `{\an7}` + label
	if len(details) > 0 {
		text += " | " + strings.Join(details, " / ")
	}
	return SubtitleCue{StartMS: startMS, EndMS: endMS, Text: text}, true
}

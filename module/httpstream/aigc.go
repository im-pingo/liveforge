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
	aigcDateRangeClass    = "com.liveforge.aigc"
	aigcEmsgScheme        = "urn:liveforge:aigc:2026"
	aigcEmsgSchemeGB45438 = "urn:liveforge:aigc:gb45438:2025"
	aigcSessionPrefix     = "com.liveforge.aigc"
	hlsDateTimeLayout     = "2006-01-02T15:04:05.000Z07:00"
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

// aigcFormatFor returns the normalized export format for the effective label
// source: the declaration format for "declared" and the inbound format for
// "inbound". States without an explicit format use liveforge.
func aigcFormatFor(state *core.AIGCState, source string) string {
	if state == nil {
		return core.AIGCFormatLiveForge
	}
	if source == "inbound" {
		return core.NormalizeAIGCFormat(state.InboundFormat)
	}
	return core.NormalizeAIGCFormat(state.Format)
}

// aigcDisplayLabel returns the label advertised in manifests and overlays. In
// gb45438 mode it is the derived GB 45438 Label (honoring a Label override);
// otherwise it is the declaration label, defaulting to AIGC.
func aigcDisplayLabel(meta *core.AIGCMetadata, format string) string {
	if meta == nil {
		return ""
	}
	if format == core.AIGCFormatGB45438 {
		return meta.GB45438Metadata().Label
	}
	if strings.TrimSpace(meta.Label) == "" {
		return core.AIGCDefaultLabel
	}
	return meta.Label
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

func aigcDateRangeLine(idPrefix string, meta *core.AIGCMetadata, source, declaredBy, format string, at time.Time) string {
	if meta == nil {
		return ""
	}
	if at.IsZero() {
		return ""
	}
	format = core.NormalizeAIGCFormat(format)
	parts := []string{
		fmt.Sprintf(`ID="%s-%d"`, idPrefix, at.UnixMilli()),
		fmt.Sprintf(`CLASS="%s"`, aigcDateRangeClass),
		fmt.Sprintf(`START-DATE="%s"`, formatHLSProgramDateTime(at)),
		fmt.Sprintf(`X-LIVEFORGE-AIGC-FORMAT="%s"`, format),
		fmt.Sprintf(`X-LIVEFORGE-AIGC-SOURCE="%s"`, sanitizeHLSQuoted(source)),
		fmt.Sprintf(`X-LIVEFORGE-AIGC-LABEL="%s"`, sanitizeHLSQuoted(aigcDisplayLabel(meta, format))),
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
	if template := sanitizeHLSQuoted(meta.Template); template != "" {
		parts = append(parts, fmt.Sprintf(`X-LIVEFORGE-AIGC-TEMPLATE="%s"`, template))
	}
	if disclosure := sanitizeHLSQuoted(meta.Disclosure); disclosure != "" {
		parts = append(parts, fmt.Sprintf(`X-LIVEFORGE-AIGC-DISCLOSURE="%s"`, disclosure))
	}
	if by := sanitizeHLSQuoted(declaredBy); by != "" {
		parts = append(parts, fmt.Sprintf(`X-LIVEFORGE-AIGC-DECLARED-BY="%s"`, by))
	}
	if format == core.AIGCFormatGB45438 {
		gb := meta.GB45438Metadata()
		parts = append(parts,
			fmt.Sprintf(`X-LIVEFORGE-AIGC-CONTENT-PRODUCER="%s"`, sanitizeHLSQuoted(gb.ContentProducer)),
			fmt.Sprintf(`X-LIVEFORGE-AIGC-PRODUCE-ID="%s"`, sanitizeHLSQuoted(gb.ProduceID)),
			fmt.Sprintf(`X-LIVEFORGE-AIGC-RESERVED-CODE-1="%s"`, sanitizeHLSQuoted(gb.ReservedCode1)),
			fmt.Sprintf(`X-LIVEFORGE-AIGC-CONTENT-PROPAGATOR="%s"`, sanitizeHLSQuoted(gb.ContentPropagator)),
			fmt.Sprintf(`X-LIVEFORGE-AIGC-PROPAGATE-ID="%s"`, sanitizeHLSQuoted(gb.PropagateID)),
			fmt.Sprintf(`X-LIVEFORGE-AIGC-RESERVED-CODE-2="%s"`, sanitizeHLSQuoted(gb.ReservedCode2)),
		)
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
		b.WriteString(aigcDateRangeLine("liveforge-aigc-declared", state.Declared, "declared", state.DeclaredBy, state.Format, state.DeclaredAt))
	}
	if state.Inbound != nil {
		b.WriteString(aigcDateRangeLine("liveforge-aigc-inbound", state.Inbound, "inbound", "", state.InboundFormat, state.InboundAt))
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
	format := aigcFormatFor(state, source)
	var b strings.Builder
	write := func(id, value string) {
		if value == "" {
			return
		}
		fmt.Fprintf(&b, "#EXT-X-SESSION-DATA:DATA-ID=%q,VALUE=%q\n", aigcSessionPrefix+"."+id, value)
	}
	write("label", sanitizeHLSQuoted(aigcDisplayLabel(meta, format)))
	write("source", source)
	write("format", format)
	write("generator", sanitizeHLSQuoted(meta.Generator))
	write("provider", sanitizeHLSQuoted(meta.Provider))
	write("content-id", sanitizeHLSQuoted(meta.ContentID))
	write("template", sanitizeHLSQuoted(meta.Template))
	write("disclosure", sanitizeHLSQuoted(meta.Disclosure))
	if format == core.AIGCFormatGB45438 {
		gb := meta.GB45438Metadata()
		write("gb45438.Label", sanitizeHLSQuoted(gb.Label))
		write("gb45438.ContentProducer", sanitizeHLSQuoted(gb.ContentProducer))
		write("gb45438.ProduceID", sanitizeHLSQuoted(gb.ProduceID))
		write("gb45438.ReservedCode1", sanitizeHLSQuoted(gb.ReservedCode1))
		write("gb45438.ContentPropagator", sanitizeHLSQuoted(gb.ContentPropagator))
		write("gb45438.PropagateID", sanitizeHLSQuoted(gb.PropagateID))
		write("gb45438.ReservedCode2", sanitizeHLSQuoted(gb.ReservedCode2))
	}
	return b.String()
}

type aigcEmsgPayload struct {
	Version    int    `json:"v"`
	Label      string `json:"label,omitempty"`
	Generator  string `json:"generator,omitempty"`
	Provider   string `json:"provider,omitempty"`
	ContentID  string `json:"content_id,omitempty"`
	Template   string `json:"template,omitempty"`
	Disclosure string `json:"disclosure,omitempty"`
	Source     string `json:"source"`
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
		if ev, ok := buildAIGCEmsg(state.Declared, state.Format, "declared", state.LastInjectedDTS, state.DeclaredAt); ok {
			out = append(out, ev)
		}
	}
	if state.Inbound != nil && state.InboundDTS >= startMS && state.InboundDTS < endMS &&
		(state.Declared == nil || state.InboundDTS != state.LastInjectedDTS) {
		if ev, ok := buildAIGCEmsg(state.Inbound, state.InboundFormat, "inbound", state.InboundDTS, state.InboundAt); ok {
			out = append(out, ev)
		}
	}
	return out
}

func buildAIGCEmsg(meta *core.AIGCMetadata, format, source string, dts int64, at time.Time) (fmp4.Emsg, bool) {
	if meta == nil {
		return fmp4.Emsg{}, false
	}
	format = core.NormalizeAIGCFormat(format)
	label := aigcDisplayLabel(meta, format)
	scheme := aigcEmsgScheme
	var data []byte
	var err error
	if format == core.AIGCFormatGB45438 {
		scheme = aigcEmsgSchemeGB45438
		data, err = json.Marshal(core.AIGCGB45438Document{AIGC: meta.GB45438Metadata()})
	} else {
		data, err = json.Marshal(aigcEmsgPayload{
			Version:    1,
			Label:      label,
			Generator:  meta.Generator,
			Provider:   meta.Provider,
			ContentID:  meta.ContentID,
			Template:   meta.Template,
			Disclosure: meta.Disclosure,
			Source:     source,
		})
	}
	if err != nil {
		return fmp4.Emsg{}, false
	}
	id := uint32(at.Unix()) // #nosec G115 -- Unix seconds fit until 2106; a wrapped id is still a valid emsg id
	if id == 0 {
		id = 1
	}
	return fmp4.Emsg{
		SchemeIDURI: scheme,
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
	meta, source := aigcEffectiveMetadata(state)
	if meta == nil {
		return SubtitleCue{}, false
	}
	format := aigcFormatFor(state, source)
	label := strings.TrimSpace(aigcDisplayLabel(meta, format))
	if label == "" {
		label = core.AIGCDefaultLabel
	}
	details := make([]string, 0, 3)
	if format == core.AIGCFormatGB45438 {
		gb := meta.GB45438Metadata()
		for _, value := range []string{gb.ContentProducer, gb.ProduceID} {
			if value = strings.TrimSpace(value); value != "" {
				details = append(details, value)
			}
		}
	} else {
		for _, value := range []string{meta.Provider, meta.Generator, meta.ContentID} {
			if value = strings.TrimSpace(value); value != "" {
				details = append(details, value)
			}
		}
	}
	text := `{\an7}` + label
	if len(details) > 0 {
		text += " | " + strings.Join(details, " / ")
	}
	if disclosure := strings.TrimSpace(meta.Disclosure); disclosure != "" {
		text += "\n" + disclosure
	}
	return SubtitleCue{StartMS: startMS, EndMS: endMS, Text: text}, true
}

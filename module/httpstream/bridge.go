package httpstream

import (
	"encoding/json"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/im-pingo/liveforge/core"
)

const (
	transcriptBridgeConsumer  = "httpstream-transcript-bridge"
	analysisBridgeConsumer    = "httpstream-analysis-bridge"
	transcriptSegmentsExtra   = "transcript_segments"
	analysisEventsExtra       = "events"
	analysisBridgeSchemeURI   = "urn:liveforge:analysis"
	analysisBridgeEventPrefix = ""
)

// matchStreamPattern reports whether a stream key matches the configured
// glob pattern. Empty and "*" patterns match every stream.
func matchStreamPattern(pattern, streamKey string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" || pattern == "*" {
		return true
	}
	matched, err := path.Match(pattern, streamKey)
	return err == nil && matched
}

// bridgeRedactor returns the privacy module's text redactor when loaded.
func (m *Module) bridgeRedactor() core.TextRedactor {
	if m.server == nil {
		return nil
	}
	module := m.server.ModuleByName("privacy")
	if module == nil {
		return nil
	}
	redactor, _ := module.(core.TextRedactor)
	return redactor
}

func redactText(redactor core.TextRedactor, text string) string {
	if redactor == nil || text == "" {
		return text
	}
	cleaned, _ := redactor.Redact(text)
	return cleaned
}

// onTranscriptBridge copies finalized transcript segments into per-language
// subtitle tracks when the opt-in bridge is enabled. It runs asynchronously
// after the transcript module has accepted the segments.
func (m *Module) onTranscriptBridge(ctx *core.EventContext) error {
	if ctx == nil || m.server == nil || m.subtitles == nil {
		return nil
	}
	cfg := m.server.Config().HTTP.Subtitles
	if !cfg.Enabled || !cfg.Bridge.Enabled || !matchStreamPattern(cfg.Bridge.StreamPattern, ctx.StreamKey) {
		return nil
	}
	segments, ok := ctx.Extra[transcriptSegmentsExtra].([]core.TranscriptSegment)
	if !ok || len(segments) == 0 {
		return nil
	}
	maxText := cfg.MaxTextBytes
	if maxText <= 0 {
		maxText = defaultSubtitleMaxTextBytes
	}
	redactor := m.bridgeRedactor()
	var order []string
	grouped := make(map[string][]SubtitleCue)
	for _, segment := range segments {
		if segment.StartMS < 0 || segment.EndMS <= segment.StartMS ||
			segment.EndMS-segment.StartMS > maxSubtitleCueDuration.Milliseconds() {
			continue
		}
		text := normalizeCueText(segment.Text)
		if text == "" {
			continue
		}
		text = truncateUTF8Bytes(text, maxText)
		text = redactText(redactor, text)
		if text == "" {
			continue
		}
		language, err := normalizeSubtitleLanguage(segment.Language)
		if err != nil {
			language = subtitleLanguageUnd
		}
		if _, seen := grouped[language]; !seen {
			order = append(order, language)
		}
		grouped[language] = append(grouped[language], SubtitleCue{
			StartMS: segment.StartMS,
			EndMS:   segment.EndMS,
			Text:    text,
		})
	}
	if len(order) == 0 {
		return nil
	}
	maxLanguages := cfg.MaxLanguages
	if maxLanguages <= 0 {
		maxLanguages = defaultSubtitleMaxLanguages
	}
	for _, language := range order {
		total, err := m.subtitles.addLanguage(ctx.StreamKey, language, grouped[language], cfg.MaxCues, maxLanguages)
		if err != nil {
			// A language-track cap is a soft limit: existing languages keep
			// accepting cues and extra languages are ignored.
			continue
		}
		_ = total
	}
	return nil
}

// onAnalysisBridge turns opted-in analysis events into timed metadata events
// carried in HLS DATERANGE and fMP4 emsg boxes.
func (m *Module) onAnalysisBridge(ctx *core.EventContext) error {
	if ctx == nil || m.server == nil || m.metadata == nil {
		return nil
	}
	cfg := m.server.Config().HTTP.Metadata
	if !cfg.Enabled || !cfg.Bridge.Enabled || !matchStreamPattern(cfg.Bridge.StreamPattern, ctx.StreamKey) {
		return nil
	}
	events, ok := ctx.Extra[analysisEventsExtra].([]core.AnalysisEvent)
	if !ok || len(events) == 0 {
		return nil
	}
	allowed := make(map[string]struct{}, len(cfg.Bridge.EventTypes))
	for _, eventType := range cfg.Bridge.EventTypes {
		normalized := strings.ToLower(strings.TrimSpace(eventType))
		if normalized != "" {
			allowed[normalized] = struct{}{}
		}
	}
	maxBytes := cfg.MaxEventBytes
	if maxBytes <= 0 {
		maxBytes = defaultMetadataMaxEventBytes
	}
	redactor := m.bridgeRedactor()
	now := time.Now()
	timed := make([]TimedMetadataEvent, 0, len(events))
	for _, event := range events {
		eventType := normalizeCueText(strings.ToLower(strings.TrimSpace(event.Type)))
		if eventType == "" || event.StartMS < 0 {
			continue
		}
		if len(allowed) > 0 {
			if _, ok := allowed[eventType]; !ok {
				continue
			}
		}
		value := truncateUTF8Bytes(eventType, maxMetadataValueBytes)
		if value == "" {
			continue
		}
		var duration int64
		if event.EndMS > event.StartMS {
			duration = event.EndMS - event.StartMS
			if maxDuration := maxMetadataEventDuration.Milliseconds(); duration > maxDuration {
				duration = maxDuration
			}
		}
		data, fitted := buildAnalysisMetadataData(event, eventType, value, redactor, maxBytes)
		if !fitted {
			continue
		}
		timed = append(timed, TimedMetadataEvent{
			TimeMS:      event.StartMS,
			DurationMS:  duration,
			SchemeIDURI: analysisBridgeSchemeURI,
			Value:       value,
			Data:        data,
		})
	}
	if len(timed) == 0 {
		return nil
	}
	added, _ := m.metadata.add(ctx.StreamKey, timed, cfg.MaxEvents, now)
	m.emitMetadataEvent(ctx.StreamKey, added)
	return nil
}

// buildAnalysisMetadataData encodes one analysis event as the metadata Data
// JSON object, redacting text, labels, and nested data strings, then fitting
// the payload within maxBytes by dropping data, then labels, then shrinking
// text. It reports false when the event cannot fit at all.
func buildAnalysisMetadataData(event core.AnalysisEvent, eventType, value string, redactor core.TextRedactor, maxBytes int) (json.RawMessage, bool) {
	payload := map[string]any{"type": eventType}
	if text := redactText(redactor, normalizeCueText(event.Text)); text != "" {
		payload["text"] = text
	}
	if event.Confidence != 0 {
		payload["confidence"] = event.Confidence
	}
	if len(event.Labels) > 0 {
		labels := make([]string, 0, len(event.Labels))
		for _, label := range event.Labels {
			labels = append(labels, redactText(redactor, label))
		}
		payload["labels"] = labels
	}
	if len(event.Data) > 0 {
		payload["data"] = redactValue(redactor, event.Data)
	}
	encoded, ok := marshalWithin(payload, maxBytes)
	if ok {
		return encoded, true
	}
	delete(payload, "data")
	if encoded, ok = marshalWithin(payload, maxBytes); ok {
		return encoded, true
	}
	delete(payload, "labels")
	if encoded, ok = marshalWithin(payload, maxBytes); ok {
		return encoded, true
	}
	text, _ := payload["text"].(string)
	if text == "" {
		return nil, false
	}
	// Shrink the text field to the largest prefix that fits.
	shrink := text
	if len(shrink) > maxBytes {
		shrink = truncateUTF8Bytes(shrink, maxBytes)
	}
	for shrink != "" {
		payload["text"] = shrink
		if encoded, ok = marshalWithin(payload, maxBytes); ok {
			return encoded, true
		}
		// Cut at least one rune, then halve remaining to converge quickly.
		next := shrink[:len(shrink)/2]
		for next != "" && !utf8.ValidString(next) {
			next = next[:len(next)-1]
		}
		if next == shrink {
			next = ""
		}
		shrink = next
	}
	delete(payload, "text")
	if encoded, ok = marshalWithin(payload, maxBytes); ok {
		return encoded, true
	}
	return nil, false
}

func marshalWithin(payload map[string]any, maxBytes int) (json.RawMessage, bool) {
	encoded, err := json.Marshal(payload)
	if err != nil || len(encoded) > maxBytes {
		return nil, false
	}
	return encoded, true
}

// redactValue recursively copies a metadata data value, redacting strings
// without mutating the caller's maps or slices.
func redactValue(redactor core.TextRedactor, value any) any {
	if redactor == nil {
		return value
	}
	switch typed := value.(type) {
	case string:
		return redactText(redactor, typed)
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = redactValue(redactor, item)
		}
		return out
	case map[string]string:
		out := make(map[string]string, len(typed))
		for key, item := range typed {
			out[key] = redactText(redactor, item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = redactValue(redactor, item)
		}
		return out
	case []string:
		out := make([]string, len(typed))
		for i, item := range typed {
			out[i] = redactText(redactor, item)
		}
		return out
	default:
		return value
	}
}

// truncateUTF8Bytes cuts text to at most limit bytes on a rune boundary.
func truncateUTF8Bytes(text string, limit int) string {
	if limit <= 0 || len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && (text[cut]&0xC0) == 0x80 {
		cut--
	}
	return text[:cut]
}

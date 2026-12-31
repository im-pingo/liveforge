package highlight

import (
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

const (
	triggerAnalysis   = "analysis"
	triggerModeration = "moderation"
	triggerAlarm      = "alarm"

	analysisEventsExtra = "events"

	maxTextBytes      = 512
	maxErrorBytes     = 512
	maxLabelBytes     = 128
	maxEventTypeBytes = 64
)

// triggerMatch is the bounded description of the event that requested a
// highlight. StartMS and EndMS are the event's media DTS window when known.
type triggerMatch struct {
	eventType  string
	label      string
	text       string
	confidence float64
	startMS    int64
	endMS      int64
}

// onAnalysis matches analysis events by type, label, and confidence. When the
// event has no span of its own the job window attached to the analysis result
// is used.
func (m *Module) onAnalysis(ctx *core.EventContext) error {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled || ctx == nil || !triggerEnabled(cfg.Events, triggerAnalysis) {
		return nil
	}
	if !m.acceptStream(cfg, ctx.StreamKey) {
		return nil
	}
	events, ok := ctx.Extra[analysisEventsExtra].([]core.AnalysisEvent)
	if !ok || len(events) == 0 {
		return nil
	}
	var (
		match *triggerMatch
	)
	for i := range events {
		event := events[i]
		if !matchAnalysisEvent(cfg, event) {
			continue
		}
		if match != nil && event.Confidence <= match.confidence {
			continue
		}
		match = &triggerMatch{
			eventType:  event.Type,
			label:      firstLabel(event.Labels),
			text:       event.Text,
			confidence: event.Confidence,
			startMS:    event.StartMS,
			endMS:      event.EndMS,
		}
	}
	if match == nil {
		return nil
	}
	if match.endMS <= match.startMS {
		if window, ok := analysisWindow(ctx.Extra["window"]); ok {
			match.startMS, match.endMS = window.StartMS, window.EndMS
		}
	}
	m.trigger(cfg, ctx.StreamKey, triggerAnalysis, *match)
	return nil
}

// onModeration matches moderation hits by the underlying analysis event type,
// label, and confidence. Hits that carry a media window request a rewind clip.
// Manual operator actions are skipped.
func (m *Module) onModeration(ctx *core.EventContext) error {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled || ctx == nil || !triggerEnabled(cfg.Events, triggerModeration) {
		return nil
	}
	if !m.acceptStream(cfg, ctx.StreamKey) {
		return nil
	}
	extra := ctx.Extra
	if manual, _ := extra["manual"].(bool); manual {
		// Operator actions re-emit an existing hit, which already produced
		// its highlight when the rule fired.
		return nil
	}
	eventType := stringValue(extra, "event_type")
	label := stringValue(extra, "label")
	confidence := floatValue(extra, "confidence")
	if len(cfg.AnalysisTypes) > 0 && !containsFold(cfg.AnalysisTypes, eventType) {
		return nil
	}
	if len(cfg.Labels) > 0 && !containsFold(cfg.Labels, label) {
		return nil
	}
	if confidence < cfg.MinConfidence {
		return nil
	}
	m.trigger(cfg, ctx.StreamKey, triggerModeration, triggerMatch{
		eventType:  eventType,
		label:      label,
		text:       stringValue(extra, "text"),
		confidence: confidence,
		startMS:    intValue(extra, "window_start_ms"),
		endMS:      intValue(extra, "window_end_ms"),
	})
	return nil
}

// onAlarm matches enriched alarms by alarm type against the label allow list.
// Alarms carry no media window, so they request a live clip.
func (m *Module) onAlarm(ctx *core.EventContext) error {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled || ctx == nil || !triggerEnabled(cfg.Events, triggerAlarm) {
		return nil
	}
	if !m.acceptStream(cfg, ctx.StreamKey) {
		return nil
	}
	alarmType := stringValue(ctx.Extra, "type")
	if len(cfg.Labels) > 0 && !containsFold(cfg.Labels, alarmType) {
		return nil
	}
	text := alarmType
	if device := stringValue(ctx.Extra, "device_id"); device != "" {
		text = strings.TrimSpace(text + " " + device)
	}
	m.trigger(cfg, ctx.StreamKey, triggerAlarm, triggerMatch{
		eventType: alarmType,
		label:     alarmType,
		text:      text,
	})
	return nil
}

// trigger applies cooldown and queue bounds, stores a pending highlight, and
// enqueues the clip request. The cooldown slot is reserved before the record
// is stored and released again when the job is not queued.
func (m *Module) trigger(cfg *config.HighlightConfig, streamKey, trigger string, match triggerMatch) {
	if m.store == nil || m.jobs == nil || m.closing.Load() {
		return
	}
	// m.now keeps the monotonic clock reading for cooldown comparisons.
	now := m.now()
	if cfg.Cooldown > 0 && !m.reserveCooldown(streamKey, now, cfg.Cooldown) {
		m.skipped.Add(1)
		return
	}

	job := highlightJob{streamKey: streamKey, duration: cfg.Duration}
	if cfg.Rewind {
		if fromMS, toMS, ok := clipWindow(match.startMS, match.endMS, cfg.PreRoll, cfg.PostRoll, cfg.MaxClip); ok {
			job.rewind = true
			job.fromMS = fromMS
			job.toMS = toMS
			job.notBefore = now.Add(m.rewindSettle(cfg))
		}
	}

	record, err := m.store.create(Highlight{
		StreamKey:     streamKey,
		Trigger:       trigger,
		EventType:     truncateUTF8(match.eventType, maxEventTypeBytes),
		Label:         truncateUTF8(match.label, maxLabelBytes),
		Text:          truncateUTF8(normalizeText(match.text), maxTextBytes),
		Confidence:    match.confidence,
		WindowStartMS: job.fromMS,
		WindowEndMS:   job.toMS,
	})
	if err != nil {
		m.releaseCooldown(streamKey, now)
		m.failed.Add(1)
		m.setLastError(err.Error())
		return
	}
	job.id = record.ID
	if queued, reason := m.enqueue(job); !queued {
		m.releaseCooldown(streamKey, now)
		if !errors.Is(reason, errDisabled) {
			m.dropped.Add(1)
			m.setLastError(reason.Error())
		}
		m.finish(record.ID, core.CaptureArtifact{}, reason)
		return
	}
	m.triggered.Add(1)
}

// enqueue admits one job unless the queue is full or the module is closing.
// The lifecycle lock orders admission against Close, so no job is queued
// after Close has drained the queue.
func (m *Module) enqueue(job highlightJob) (bool, error) {
	m.lifecycleMu.RLock()
	defer m.lifecycleMu.RUnlock()
	if m.closing.Load() {
		return false, errDisabled
	}
	select {
	case m.jobs <- job:
		return true, nil
	default:
		return false, errQueueFull
	}
}

func (m *Module) acceptStream(cfg *config.HighlightConfig, streamKey string) bool {
	streamKey = strings.TrimSpace(streamKey)
	if streamKey == "" {
		return false
	}
	if !matchPattern(cfg.StreamPattern, streamKey) {
		m.skipped.Add(1)
		return false
	}
	return true
}

func triggerEnabled(events []string, name string) bool {
	if len(events) == 0 {
		return true
	}
	return containsFold(events, name)
}

func matchAnalysisEvent(cfg *config.HighlightConfig, event core.AnalysisEvent) bool {
	if len(cfg.AnalysisTypes) > 0 && !containsFold(cfg.AnalysisTypes, event.Type) {
		return false
	}
	if len(cfg.Labels) > 0 && !anyLabelFold(cfg.Labels, event.Labels) {
		return false
	}
	if event.Confidence < cfg.MinConfidence {
		return false
	}
	return true
}

func containsFold(values []string, target string) bool {
	target = strings.TrimSpace(target)
	if target == "" {
		return false
	}
	for _, value := range values {
		if strings.EqualFold(strings.TrimSpace(value), target) {
			return true
		}
	}
	return false
}

func anyLabelFold(want, labels []string) bool {
	for _, label := range labels {
		if containsFold(want, label) {
			return true
		}
	}
	return false
}

func firstLabel(labels []string) string {
	for _, label := range labels {
		if trimmed := strings.TrimSpace(label); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func analysisWindow(value any) (core.AnalysisWindow, bool) {
	switch window := value.(type) {
	case core.AnalysisWindow:
		return window, window.EndMS > window.StartMS
	case *core.AnalysisWindow:
		if window != nil {
			return *window, window.EndMS > window.StartMS
		}
	}
	return core.AnalysisWindow{}, false
}

func stringValue(extra map[string]any, key string) string {
	if extra == nil {
		return ""
	}
	switch value := extra[key].(type) {
	case string:
		return value
	case []byte:
		return string(value)
	}
	return ""
}

func floatValue(extra map[string]any, key string) float64 {
	if extra == nil {
		return 0
	}
	switch value := extra[key].(type) {
	case float64:
		return value
	case float32:
		return float64(value)
	case int:
		return float64(value)
	case int64:
		return float64(value)
	}
	return 0
}

func intValue(extra map[string]any, key string) int64 {
	if extra == nil {
		return 0
	}
	switch value := extra[key].(type) {
	case int64:
		return value
	case int:
		return int64(value)
	case float64:
		return int64(value)
	case float32:
		return int64(value)
	}
	return 0
}

func normalizeText(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return strings.TrimSpace(text)
}

func truncateUTF8(text string, limit int) string {
	if limit <= 0 || len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/im-pingo/liveforge/core"
)

const (
	timelineCapacity      = 256
	timelineMaxExtraBytes = 8 << 10
	timelineDefaultLimit  = 100
	timelineMaxLimit      = 500
)

// timelineEventNames maps the AI and operations event types kept in the
// unified timeline to the same names used by webhook notifications.
var timelineEventNames = map[core.EventType]string{
	core.EventAnalysisResult: "on_analysis",
	core.EventModeration:     "on_moderation",
	core.EventAlarm:          "on_alarm",
	core.EventAlarmEnriched:  "on_alarm_enriched",
	core.EventAIGC:           "on_aigc",
	core.EventCapture:        "on_capture",
	core.EventTranscript:     "on_transcript",
	core.EventHighlight:      "on_highlight",
}

// timelineEventOrder lists the accepted event names in a stable order so
// validation errors and documentation stay deterministic.
var timelineEventOrder = []string{"on_analysis", "on_moderation", "on_alarm", "on_alarm_enriched", "on_aigc", "on_capture", "on_transcript", "on_highlight"}

// timelineEvent is one bounded entry in the unified event timeline.
type timelineEvent struct {
	Seq       uint64          `json:"seq"`
	Time      time.Time       `json:"time"`
	Event     string          `json:"event"`
	StreamKey string          `json:"stream_key,omitempty"`
	Protocol  string          `json:"protocol,omitempty"`
	Extra     json.RawMessage `json:"extra,omitempty"`
	Truncated bool            `json:"truncated,omitempty"`
}

// eventTimeline keeps the most recent AI and operations events in a fixed
// ring so the console can render one chronological view without unbounded
// history.
type eventTimeline struct {
	mu       sync.Mutex
	events   []timelineEvent
	next     int
	count    int
	seq      uint64
	maxBytes int
}

func newEventTimeline(capacity, maxBytes int) *eventTimeline {
	if capacity <= 0 {
		return nil
	}
	return &eventTimeline{events: make([]timelineEvent, capacity), maxBytes: maxBytes}
}

// add records one event. The payload is redacted by the caller and dropped
// (keeping the metadata) when it does not fit in maxBytes.
func (t *eventTimeline) add(name, streamKey, protocol string, extra map[string]any, at time.Time) {
	if t == nil {
		return
	}
	var payload json.RawMessage
	truncated := false
	if len(extra) > 0 {
		encoded, err := json.Marshal(extra)
		switch {
		case err != nil:
			truncated = true
		case len(encoded) > t.maxBytes:
			truncated = true
		default:
			payload = encoded
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.seq++
	t.events[t.next] = timelineEvent{
		Seq:       t.seq,
		Time:      at.UTC(),
		Event:     name,
		StreamKey: streamKey,
		Protocol:  protocol,
		Extra:     payload,
		Truncated: truncated,
	}
	t.next = (t.next + 1) % len(t.events)
	if t.count < len(t.events) {
		t.count++
	}
}

// recent returns up to limit matching events, newest first.
func (t *eventTimeline) recent(streamKey, event string, limit int) []timelineEvent {
	if t == nil || limit <= 0 {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]timelineEvent, 0, min(limit, t.count))
	for offset := 0; offset < t.count && len(out) < limit; offset++ {
		index := (t.next - 1 - offset + len(t.events)) % len(t.events)
		item := t.events[index]
		if streamKey != "" && item.StreamKey != streamKey {
			continue
		}
		if event != "" && item.Event != event {
			continue
		}
		out = append(out, item)
	}
	return out
}

type timelineQuery struct {
	streamKey string
	event     string
	limit     int
}

func parseTimelineQuery(r *http.Request) (timelineQuery, error) {
	query := timelineQuery{limit: timelineDefaultLimit}
	values := r.URL.Query()
	query.streamKey = values.Get("stream_key")
	query.event = values.Get("event")
	if raw := values.Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > timelineMaxLimit {
			return query, fmt.Errorf("limit must be between 1 and %d", timelineMaxLimit)
		}
		query.limit = parsed
	}
	if query.event != "" && !knownTimelineEvent(query.event) {
		return query, fmt.Errorf("event must be one of %s", strings.Join(timelineEventOrder, ", "))
	}
	return query, nil
}

func knownTimelineEvent(name string) bool {
	for _, known := range timelineEventOrder {
		if known == name {
			return true
		}
	}
	return false
}

// handleEventTimeline serves GET /api/v1/events/timeline: a bounded unified
// view of recent analysis, moderation, alarm, AIGC, capture, and transcript
// events, newest first.
func (h *Handlers) handleEventTimeline(w http.ResponseWriter, r *http.Request) {
	query, err := parseTimelineQuery(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	events := h.timeline.recent(query.streamKey, query.event, query.limit)
	if events == nil {
		events = []timelineEvent{}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"events": events, "count": len(events), "limit": query.limit})
}

// registerTimelineHooks subscribes the timeline to the AI and operations
// event types. Hooks are async observers; they never reject a producer.
func (h *Handlers) registerTimelineHooks() {
	if h.timeline == nil || h.server == nil {
		return
	}
	bus := h.server.GetEventBus()
	if bus == nil {
		return
	}
	for event, name := range timelineEventNames {
		event, name := event, name
		bus.Register(core.HookRegistration{
			Event:    event,
			Mode:     core.HookAsync,
			Priority: 95,
			Consumer: "api-timeline",
			Handler: func(ctx *core.EventContext) error {
				if ctx == nil {
					return nil
				}
				var extra map[string]any
				if len(ctx.Extra) > 0 {
					extra, _ = redactTimelineValue(h.textRedactor(), ctx.Extra).(map[string]any)
				}
				h.timeline.add(name, ctx.StreamKey, ctx.Protocol, extra, time.Now())
				return nil
			},
		})
	}
}

// textRedactor resolves the privacy module lazily; it may register after the
// API handlers.
func (h *Handlers) textRedactor() core.TextRedactor {
	h.redactorOnce.Do(func() {
		if redactor, ok := h.server.ModuleByName("privacy").(core.TextRedactor); ok {
			h.redactor = redactor
		}
	})
	return h.redactor
}

// redactTimelineValue copies an event payload value, redacting every string
// with the privacy module's redactor. It never mutates the caller's maps or
// slices, which are shared with other event consumers.
func redactTimelineValue(redactor core.TextRedactor, value any) any {
	switch typed := value.(type) {
	case string:
		return redactTimelineText(redactor, typed)
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = redactTimelineValue(redactor, item)
		}
		return out
	case map[string]string:
		out := make(map[string]string, len(typed))
		for key, item := range typed {
			out[key] = redactTimelineText(redactor, item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = redactTimelineValue(redactor, item)
		}
		return out
	case []string:
		out := make([]string, len(typed))
		for i, item := range typed {
			out[i] = redactTimelineText(redactor, item)
		}
		return out
	case []core.AnalysisEvent:
		out := make([]core.AnalysisEvent, len(typed))
		for i, event := range typed {
			out[i] = event
			out[i].Text = redactTimelineText(redactor, event.Text)
			if len(event.Labels) > 0 {
				out[i].Labels = redactTimelineValue(redactor, event.Labels).([]string)
			}
			if len(event.Data) > 0 {
				out[i].Data = redactTimelineValue(redactor, event.Data).(map[string]any)
			}
		}
		return out
	default:
		return value
	}
}

func redactTimelineText(redactor core.TextRedactor, text string) string {
	if redactor == nil || text == "" || !utf8.ValidString(text) {
		return text
	}
	cleaned, _ := redactor.Redact(text)
	return cleaned
}

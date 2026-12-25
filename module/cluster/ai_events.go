package cluster

import (
	"encoding/json"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/im-pingo/liveforge/core"
)

// aiEventNames maps the AI event types recorded for aggregation to their
// webhook names, so aggregated events use the same vocabulary as notify.
var aiEventNames = map[core.EventType]string{
	core.EventAnalysisResult: "on_analysis",
	core.EventModeration:     "on_moderation",
	core.EventAlarm:          "on_alarm",
	core.EventAlarmEnriched:  "on_alarm_enriched",
	core.EventAIGC:           "on_aigc",
}

// aiEventRing keeps the most recent AI events in a fixed-size ring so memory
// stays bounded regardless of event volume.
type aiEventRing struct {
	mu       sync.Mutex
	events   []core.AIEvent
	next     int
	count    int
	seq      uint64
	maxBytes int
}

func newAIEventRing(capacity, maxBytes int) *aiEventRing {
	if capacity <= 0 {
		return nil
	}
	return &aiEventRing{events: make([]core.AIEvent, capacity), maxBytes: maxBytes}
}

// add records one event. The payload is redacted by the caller and dropped
// (keeping the metadata) when it does not fit in maxBytes.
func (r *aiEventRing) add(node, name, streamKey string, at time.Time, extra map[string]any) {
	if r == nil {
		return
	}
	var payload json.RawMessage
	truncated := false
	if len(extra) > 0 {
		encoded, err := json.Marshal(extra)
		switch {
		case err != nil:
			truncated = true
		case len(encoded) > r.maxBytes:
			truncated = true
		default:
			payload = encoded
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	r.events[r.next] = core.AIEvent{
		Node:      node,
		Seq:       r.seq,
		Event:     name,
		StreamKey: streamKey,
		Time:      at.UTC(),
		Extra:     payload,
		Truncated: truncated,
	}
	r.next = (r.next + 1) % len(r.events)
	if r.count < len(r.events) {
		r.count++
	}
}

// recent returns up to limit matching events, newest first.
func (r *aiEventRing) recent(query core.ClusterAIEventQuery) []core.AIEvent {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	limit := query.Limit
	if limit <= 0 || limit > r.count {
		limit = r.count
	}
	out := make([]core.AIEvent, 0, limit)
	for i := 0; i < r.count && len(out) < limit; i++ {
		index := (r.next - 1 - i + len(r.events)) % len(r.events)
		event := r.events[index]
		if query.StreamKey != "" && event.StreamKey != query.StreamKey {
			continue
		}
		if query.Event != "" && event.Event != query.Event {
			continue
		}
		out = append(out, event)
	}
	return out
}

// redactEventValue copies an event payload value, redacting every string with
// the privacy module's redactor. It never mutates the caller's maps or slices,
// which are shared with other event consumers.
func redactEventValue(redactor core.TextRedactor, value any) any {
	switch typed := value.(type) {
	case string:
		return redactEventText(redactor, typed)
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = redactEventValue(redactor, item)
		}
		return out
	case map[string]string:
		out := make(map[string]string, len(typed))
		for key, item := range typed {
			out[key] = redactEventText(redactor, item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = redactEventValue(redactor, item)
		}
		return out
	case []string:
		out := make([]string, len(typed))
		for i, item := range typed {
			out[i] = redactEventText(redactor, item)
		}
		return out
	case []core.AnalysisEvent:
		out := make([]core.AnalysisEvent, len(typed))
		for i, event := range typed {
			out[i] = event
			out[i].Text = redactEventText(redactor, event.Text)
			if len(event.Labels) > 0 {
				out[i].Labels = redactEventValue(redactor, event.Labels).([]string)
			}
			if len(event.Data) > 0 {
				out[i].Data = redactEventValue(redactor, event.Data).(map[string]any)
			}
		}
		return out
	default:
		return value
	}
}

func redactEventText(redactor core.TextRedactor, text string) string {
	if redactor == nil || text == "" || !utf8.ValidString(text) {
		return text
	}
	cleaned, _ := redactor.Redact(text)
	return cleaned
}

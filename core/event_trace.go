package core

import (
	"strconv"

	"github.com/im-pingo/liveforge/pkg/tracing"
)

// eventTraceNames maps event types to the stable, low-cardinality names used
// by trace attributes. Notification webhook names are intentionally not
// reused because their on_* spelling is a public configuration contract.
var eventTraceNames = map[EventType]string{
	EventStreamCreate:    "stream_create",
	EventStreamDestroy:   "stream_destroy",
	EventPublish:         "publish",
	EventPublishStop:     "publish_stop",
	EventRepublish:       "republish",
	EventSubscribe:       "subscribe",
	EventSubscribeStop:   "subscribe_stop",
	EventPublishAlive:    "publish_alive",
	EventSubscribeAlive:  "subscribe_alive",
	EventStreamAlive:     "stream_alive",
	EventVideoKeyframe:   "video_keyframe",
	EventAudioHeader:     "audio_header",
	EventForwardStart:    "forward_start",
	EventForwardStop:     "forward_stop",
	EventOriginPullStart: "origin_pull_start",
	EventOriginPullStop:  "origin_pull_stop",
	EventSubscriberSkip:  "subscriber_skip",
	EventAnalysisResult:  "analysis",
	EventAlarm:           "alarm",
	EventModeration:      "moderation",
	EventMetadata:        "metadata",
	EventCallDTMF:        "call_dtmf",
	EventAIGC:            "aigc",
	EventAlarmEnriched:   "alarm_enriched",
	EventCapture:         "capture",
	EventTranscript:      "transcript",
	EventHighlight:       "highlight",
	EventChatMessage:     "chat_message",
}

// eventTraceName returns the stable trace name for an event type.
func eventTraceName(event EventType) string {
	if name, ok := eventTraceNames[event]; ok {
		return name
	}
	return "event_" + strconv.FormatUint(uint64(event), 10)
}

// eventTraceAttrs builds span attributes for one event dispatch. Empty values
// are omitted to keep spans small.
func eventTraceAttrs(event EventType, ctx *EventContext) []tracing.Attribute {
	attrs := []tracing.Attribute{tracing.String("event.name", eventTraceName(event))}
	if ctx == nil {
		return attrs
	}
	if ctx.StreamKey != "" {
		attrs = append(attrs, tracing.String("event.stream_key", ctx.StreamKey))
	}
	if ctx.Protocol != "" {
		attrs = append(attrs, tracing.String("event.protocol", ctx.Protocol))
	}
	if ctx.PublisherID != "" {
		attrs = append(attrs, tracing.String("event.publisher_id", ctx.PublisherID))
	}
	if ctx.SubscriberID != "" {
		attrs = append(attrs, tracing.String("event.subscriber_id", ctx.SubscriberID))
	}
	return attrs
}

package core

// MetadataEventsExtraKey is the EventContext.Extra key carrying the
// []MetadataEvent payload of an EventMetadata dispatch.
const MetadataEventsExtraKey = "metadata_events"

// MetadataEvent is one timed metadata event emitted for in-band delivery to
// subscribers. Times are in the stream's media DTS domain (milliseconds), the
// same domain as analyze dts_ms and subtitle cues.
type MetadataEvent struct {
	TimeMS      int64
	DurationMS  int64
	SchemeIDURI string
	Value       string
	ID          uint32
	Data        []byte
}

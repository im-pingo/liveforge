package core

import (
	"net"

	configruntime "github.com/im-pingo/liveforge/config/runtime"
)

// EventType identifies a lifecycle or media event.
type EventType uint16

const (
	EventStreamCreate EventType = iota + 1
	EventStreamDestroy
	EventPublish
	EventPublishStop
	EventRepublish
	EventSubscribe
	EventSubscribeStop
	EventPublishAlive
	EventSubscribeAlive
	EventStreamAlive
	EventVideoKeyframe
	EventAudioHeader
	EventForwardStart
	EventForwardStop
	EventOriginPullStart
	EventOriginPullStop
	EventSubscriberSkip
	// EventAnalysisResult carries bounded results from an external analysis
	// backend. It is not a stream lifecycle event.
	EventAnalysisResult
	// EventAlarm carries a GB28181 device alarm notification.
	EventAlarm
	// EventModeration carries a moderation hit derived from analysis results.
	EventModeration
	// EventMetadata carries externally produced timed metadata accepted for
	// in-band delivery (fMP4 emsg or WebRTC DataChannel).
	EventMetadata
	// EventCallDTMF carries an in-dialog DTMF digit from a SIP call.
	EventCallDTMF
	// EventAIGC carries an AIGC label change: a stream declaration set or
	// cleared through the API or publish parameters, or an implicit label parsed
	// from a publisher's SEI.
	EventAIGC
	// EventAlarmEnriched carries a GB28181 alarm enriched with capture
	// artifacts and recent analysis context.
	EventAlarmEnriched
	// EventCapture fires when a snapshot or clip artifact becomes ready.
	// Extra["capture_id"] and Extra["kind"] identify the artifact.
	EventCapture
	// EventTranscript fires when transcript segments are appended to a stream.
	// Extra["segments"] carries the accepted segment count.
	EventTranscript
	// EventHighlight fires when an automatically triggered highlight clip
	// reaches a terminal state. Extra["highlight_id"], Extra["capture_id"],
	// Extra["trigger"], and Extra["state"] describe the highlight.
	EventHighlight
	// EventChatMessage fires when a viewer chat message passes rate limits,
	// blocked words, and moderation and is broadcast. Extra["message_id"],
	// Extra["name"], and Extra["text"] describe the message.
	EventChatMessage
)

// HookMode determines whether a hook runs synchronously or asynchronously.
type HookMode uint8

const (
	HookSync HookMode = iota + 1
	HookAsync
)

// EventContext carries event data passed to hook handlers.
type EventContext struct {
	StreamKey           string
	StreamInstanceID    uint64
	PublisherGeneration uint64
	PublisherID         string
	SubscriberID        string
	Protocol            string
	RemoteAddr          string
	Params              map[string]string // URL query params (e.g. "token" -> "xxx")
	Extra               map[string]any
}

// EventHandler is a function that handles an event.
type EventHandler func(ctx *EventContext) error

// HookRegistration describes a handler bound to an event.
type HookRegistration struct {
	Event    EventType
	Mode     HookMode
	Priority int // lower = higher priority, executed first
	// Consumer pairs lifecycle start/stop hooks that belong to one observer.
	// Distinct consumers receive independent ordered dispatch lanes.
	Consumer string
	Handler  EventHandler
}

// Module is the interface all server modules must implement.
type Module interface {
	Name() string
	Init(s *Server) error
	Hooks() []HookRegistration
	Close() error
}

// EndpointProvider is implemented by listener-backed modules that can report
// their bound address after initialization. API discovery uses this value so
// ephemeral ports and runtime listener allocation are represented accurately.
type EndpointProvider interface {
	Addr() net.Addr
}

// Reloadable is an optional interface modules can implement to support
// config hot-reload via SIGHUP. Only modules whose config has actually
// changed need to do anything in OnReload.
type Reloadable interface {
	OnReload(s *Server) error
}

// ReloadPreparer lets a module validate and construct candidate policy state
// before any reloadable module is mutated. The returned commit must not fail.
type ReloadPreparer interface {
	PrepareReload(s *Server) (commit func(), err error)
}

// ConfigApplied is notified after every reloadable module accepted a runtime
// snapshot and the server committed it.
type ConfigApplied interface {
	OnConfigApplied(snapshot *configruntime.ConfigSnapshot)
}

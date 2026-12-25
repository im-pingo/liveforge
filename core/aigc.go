package core

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/im-pingo/liveforge/pkg/sei"
)

// AIGCSEIUUID identifies a LiveForge AIGC implicit label carried in an
// H.264/H.265 SEI user_data_unregistered message. The bytes are ASCII
// "liveforgeAIGC" followed by a three-byte serial.
var AIGCSEIUUID = [16]byte{
	0x6c, 0x69, 0x76, 0x65, 0x66, 0x6f, 0x72,
	0x67, 0x65, 0x41, 0x49, 0x47, 0x43, 0x00, 0x00, 0x01,
}

const (
	// AIGCDefaultLabel is the implicit label used when a declaration does not
	// provide an explicit label text.
	AIGCDefaultLabel = "AIGC"
	// AIGCDeclaredByAPI and AIGCDeclaredByPublish are the declaration sources.
	AIGCDeclaredByAPI     = "api"
	AIGCDeclaredByPublish = "publish"

	maxAIGCFieldBytes   = 256
	maxAIGCSEIDataBytes = 2048
	defaultAIGCInterval = 2 * time.Second
)

// AIGCMetadata is the AIGC label payload. It is serialized into the implicit
// SEI label and exposed through stream responses.
type AIGCMetadata struct {
	Label     string `json:"label,omitempty"`
	Generator string `json:"generator,omitempty"`
	Provider  string `json:"provider,omitempty"`
	ContentID string `json:"content_id,omitempty"`
}

type aigcSEIEnvelope struct {
	Version int `json:"v"`
	AIGCMetadata
}

func (m AIGCMetadata) normalized() AIGCMetadata {
	m.Label = boundedAIGCString(m.Label)
	m.Generator = boundedAIGCString(m.Generator)
	m.Provider = boundedAIGCString(m.Provider)
	m.ContentID = boundedAIGCString(m.ContentID)
	if m.Label == "" {
		m.Label = AIGCDefaultLabel
	}
	return m
}

func boundedAIGCString(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > maxAIGCFieldBytes {
		value = value[:maxAIGCFieldBytes]
	}
	return value
}

// AIGCState is the observable AIGC label state of one stream. Declared is the
// operator or publisher declaration that drives implicit SEI injection;
// Inbound is the implicit label parsed from the publisher's own SEI.
type AIGCState struct {
	Declared        *AIGCMetadata `json:"declared,omitempty"`
	DeclaredBy      string        `json:"declared_by,omitempty"`
	DeclaredAt      time.Time     `json:"declared_at,omitempty"`
	Implicit        bool          `json:"implicit"`
	Injected        uint64        `json:"injected"`
	LastInjectedDTS int64         `json:"last_injected_dts_ms,omitempty"`
	Inbound         *AIGCMetadata `json:"inbound,omitempty"`
	InboundAt       time.Time     `json:"inbound_at,omitempty"`
	InboundDTS      int64         `json:"inbound_dts_ms,omitempty"`

	injectInterval time.Duration
}

func (s *AIGCState) clone() *AIGCState {
	if s == nil {
		return nil
	}
	out := *s
	if s.Declared != nil {
		declared := *s.Declared
		out.Declared = &declared
	}
	if s.Inbound != nil {
		inbound := *s.Inbound
		out.Inbound = &inbound
	}
	return &out
}

func (s *AIGCState) empty() bool {
	return s == nil || (s.Declared == nil && s.Inbound == nil && s.Injected == 0)
}

// SetAIGC declares or clears the stream-level AIGC label. A non-nil metadata
// value activates implicit SEI injection on subsequent video keyframes; nil
// clears the declaration while preserving the inbound label. source is "api"
// or "publish". The returned state is a copy; callers must not mutate it.
func (s *Stream) SetAIGC(meta *AIGCMetadata, source string, injectInterval time.Duration) *AIGCState {
	s.aigcMu.Lock()
	defer s.aigcMu.Unlock()
	if s.aigc == nil {
		s.aigc = &AIGCState{}
	}
	if injectInterval == 0 {
		injectInterval = defaultAIGCInterval
	}
	// A negative interval keeps the declaration visible through the API and
	// HLS metadata while disabling SEI injection.
	s.aigc.injectInterval = injectInterval
	if meta == nil {
		s.aigc.Declared = nil
		s.aigc.DeclaredBy = ""
		s.aigc.DeclaredAt = time.Time{}
		s.aigc.Implicit = false
		s.aigc.Injected = 0
		s.aigc.LastInjectedDTS = 0
	} else {
		normalized := meta.normalized()
		s.aigc.Declared = &normalized
		s.aigc.DeclaredBy = source
		s.aigc.DeclaredAt = time.Now().UTC()
		s.aigc.Implicit = true
		s.aigc.Injected = 0
		s.aigc.LastInjectedDTS = 0
	}
	if s.aigc.empty() {
		s.aigc = nil
		return nil
	}
	return s.aigc.clone()
}

// ClearAIGC drops the whole AIGC state, including an inbound label. Modules
// call it when a publisher generation ends so a new publisher never inherits
// the previous stream's label.
func (s *Stream) ClearAIGC() {
	s.aigcMu.Lock()
	s.aigc = nil
	s.aigcMu.Unlock()
}

// ClearAIGCForPublisher clears the stream's AIGC state only when generation
// is still the stream's current publisher generation. A newer publisher that
// already started keeps its own state.
func (s *Stream) ClearAIGCForPublisher(generation uint64) {
	if generation == 0 {
		s.ClearAIGC()
		return
	}
	s.mu.RLock()
	current := s.publisherGeneration
	s.mu.RUnlock()
	if current != generation {
		return
	}
	s.ClearAIGC()
}

// AIGCState returns a copy of the stream's AIGC label state, or nil when the
// stream has neither a declaration nor an inbound label.
func (s *Stream) AIGCState() *AIGCState {
	s.aigcMu.Lock()
	defer s.aigcMu.Unlock()
	if s.aigc.empty() {
		return nil
	}
	return s.aigc.clone()
}

// applyAIGCLocked injects the declared implicit SEI label into video keyframes
// and parses inbound implicit labels from the publisher. The caller holds
// writeMu. It returns either the original frame or a copy carrying SEI data.
func (s *Stream) applyAIGCLocked(frame *avframe.AVFrame) *avframe.AVFrame {
	if frame == nil || !frame.MediaType.IsVideo() || frame.FrameType == avframe.FrameTypeSequenceHeader {
		return frame
	}
	if frame.Codec != avframe.CodecH264 && frame.Codec != avframe.CodecH265 {
		return frame
	}
	h265 := frame.Codec == avframe.CodecH265
	keyframe := frame.FrameType.IsKeyframe()

	// Parse the inbound implicit label from the publisher's own payload before
	// any injection so a label we inject is never mistaken for the publisher's.
	if keyframe {
		if data, ok := sei.FindUserDataSEI(frame.Payload, h265, AIGCSEIUUID); ok {
			var parsed AIGCMetadata
			if err := json.Unmarshal(data, &parsed); err == nil {
				s.recordInboundAIGC(parsed.normalized(), frame.DTS)
			}
		}
	}
	if !keyframe {
		return frame
	}

	s.aigcMu.Lock()
	var declared *AIGCMetadata
	var interval time.Duration
	if s.aigc != nil && s.aigc.Declared != nil && s.aigc.injectInterval >= 0 {
		d := *s.aigc.Declared
		declared = &d
		interval = s.aigc.injectInterval
		if interval == 0 {
			interval = defaultAIGCInterval
		}
	}
	s.aigcMu.Unlock()

	if declared == nil || !s.aigcDueLocked(frame.DTS, interval) {
		return frame
	}
	if _, exists := sei.FindUserDataSEI(frame.Payload, h265, AIGCSEIUUID); exists {
		return frame
	}
	envelope := aigcSEIEnvelope{Version: 1, AIGCMetadata: *declared}
	data, err := json.Marshal(envelope)
	if err != nil || len(data) > maxAIGCSEIDataBytes {
		return frame
	}
	payload := sei.AppendUserDataSEI(frame.Payload, h265, AIGCSEIUUID, data)
	cloned := *frame
	cloned.Payload = payload
	s.aigcMu.Lock()
	if s.aigc != nil {
		s.aigc.Injected++
		s.aigc.LastInjectedDTS = frame.DTS
		s.aigc.Implicit = true
	}
	s.aigcMu.Unlock()
	return &cloned
}

func (s *Stream) aigcDueLocked(dts int64, interval time.Duration) bool {
	s.aigcMu.Lock()
	defer s.aigcMu.Unlock()
	if s.aigc == nil || s.aigc.Declared == nil {
		return false
	}
	if s.aigc.Injected == 0 {
		return true
	}
	intervalMS := interval.Milliseconds()
	if intervalMS <= 0 {
		intervalMS = defaultAIGCInterval.Milliseconds()
	}
	// A negative delta means the publisher generation restarted its DTS.
	return dts <= s.aigc.LastInjectedDTS || dts-s.aigc.LastInjectedDTS >= intervalMS
}

func (s *Stream) recordInboundAIGC(meta AIGCMetadata, dts int64) {
	s.aigcMu.Lock()
	if s.aigc == nil {
		s.aigc = &AIGCState{}
	}
	if s.aigc.Inbound != nil && *s.aigc.Inbound == meta {
		s.aigcMu.Unlock()
		return
	}
	copyMeta := meta
	s.aigc.Inbound = &copyMeta
	s.aigc.InboundAt = time.Now().UTC()
	s.aigc.InboundDTS = dts
	state := s.aigc.clone()
	s.aigcMu.Unlock()

	if s.eventBus == nil {
		return
	}
	_ = s.eventBus.EmitAsync(EventAIGC, &EventContext{
		StreamKey:           s.key,
		StreamInstanceID:    s.instanceID,
		PublisherGeneration: s.activeGenerationForAIGC(),
		Protocol:            "aigc",
		Extra: map[string]any{
			EventAIGCStateExtraKey: state,
			AIGCChangeExtraKey:     "inbound",
		},
	})
}

func (s *Stream) activeGenerationForAIGC() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.publisherGeneration
}

// EventAIGCStateExtraKey is the EventContext.Extra key carrying an *AIGCState.
const EventAIGCStateExtraKey = "aigc_state"

// AIGCChangeExtraKey names the state transition that produced EventAIGC.
const AIGCChangeExtraKey = "aigc_change"

// EmitAIGCChange publishes an AIGC declaration change. Modules call it after
// SetAIGC so webhooks and other consumers observe API or publish-parameter
// declarations the same way they observe inbound SEI labels.
func (s *Stream) EmitAIGCChange(source string) {
	if s.eventBus == nil {
		return
	}
	_ = s.eventBus.EmitAsync(EventAIGC, &EventContext{
		StreamKey:           s.key,
		StreamInstanceID:    s.instanceID,
		PublisherGeneration: s.activeGenerationForAIGC(),
		Protocol:            "aigc",
		Extra: map[string]any{
			EventAIGCStateExtraKey: s.AIGCState(),
			AIGCChangeExtraKey:     source,
		},
	})
}

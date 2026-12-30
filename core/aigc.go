package core

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/config"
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

// C2PASEIUUID identifies a C2PA manifest store carried in an H.264/H.265 SEI
// user_data_unregistered message. The bytes are ASCII "c2pa" followed by the
// standard JUMBF UUID tail. LiveForge detects the manifest presence only.
var C2PASEIUUID = [16]byte{
	0x63, 0x32, 0x70, 0x61, 0x00, 0x11, 0x00, 0x10,
	0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71,
}

const (
	// AIGCDefaultLabel is the implicit label used when a declaration does not
	// provide an explicit label text.
	AIGCDefaultLabel = "AIGC"
	// AIGCDeclaredByAPI and AIGCDeclaredByPublish are the declaration sources.
	AIGCDeclaredByAPI     = "api"
	AIGCDeclaredByPublish = "publish"
	// AIGC output formats.
	AIGCFormatLiveForge = config.AIGCFormatLiveForge
	AIGCFormatGB45438   = config.AIGCFormatGB45438

	maxAIGCFieldBytes   = 256
	maxAIGCSEIDataBytes = 2048
	defaultAIGCInterval = 2 * time.Second
)

// AIGCGB45438Override carries optional GB 45438 field overrides attached to a
// declaration. Empty fields fall back to the value derived from the
// declaration metadata.
type AIGCGB45438Override struct {
	Label             string `json:"Label,omitempty"`
	ContentProducer   string `json:"ContentProducer,omitempty"`
	ProduceID         string `json:"ProduceID,omitempty"`
	ReservedCode1     string `json:"ReservedCode1,omitempty"`
	ContentPropagator string `json:"ContentPropagator,omitempty"`
	PropagateID       string `json:"PropagateID,omitempty"`
	ReservedCode2     string `json:"ReservedCode2,omitempty"`
}

// AIGCGB45438Metadata is the seven-field AIGC metadata object shaped after
// GB 45438-2025 Appendix E. Every field is emitted, including empty ones.
type AIGCGB45438Metadata struct {
	Label             string `json:"Label"`
	ContentProducer   string `json:"ContentProducer"`
	ProduceID         string `json:"ProduceID"`
	ReservedCode1     string `json:"ReservedCode1"`
	ContentPropagator string `json:"ContentPropagator"`
	PropagateID       string `json:"PropagateID"`
	ReservedCode2     string `json:"ReservedCode2"`
}

// AIGCGB45438Document is the GB 45438 metadata layout: a JSON object with a
// single AIGC member holding the seven fields.
type AIGCGB45438Document struct {
	AIGC AIGCGB45438Metadata `json:"AIGC"`
}

// AIGCMetadata is the AIGC label payload. It is serialized into the implicit
// SEI label and exposed through stream responses. Template names a regulatory
// preset, Disclosure is the explicit disclosure text, and GB45438 overrides
// fields of the GB 45438 export.
type AIGCMetadata struct {
	Label      string              `json:"label,omitempty"`
	Generator  string              `json:"generator,omitempty"`
	Provider   string              `json:"provider,omitempty"`
	ContentID  string              `json:"content_id,omitempty"`
	Template   string              `json:"template,omitempty"`
	Disclosure string              `json:"disclosure,omitempty"`
	GB45438    AIGCGB45438Override `json:"gb45438,omitzero"`
}

type aigcSEIEnvelope struct {
	Version int `json:"v"`
	AIGCMetadata
}

// NormalizeAIGCFormat maps a configured format name to a supported format.
// Unknown and empty values select the native liveforge format.
func NormalizeAIGCFormat(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case AIGCFormatGB45438:
		return AIGCFormatGB45438
	default:
		return AIGCFormatLiveForge
	}
}

// GB45438Metadata derives the seven-field GB 45438 metadata for a declaration.
// Explicit GB45438 overrides win field by field; otherwise Label comes from
// the declaration label (default AIGC), ContentProducer from Provider (falling
// back to Generator), ProduceID from ContentID, and the propagation and
// reserved fields stay empty.
func (m AIGCMetadata) GB45438Metadata() AIGCGB45438Metadata {
	label := boundedAIGCString(m.GB45438.Label)
	if label == "" {
		label = boundedAIGCString(m.Label)
	}
	if label == "" {
		label = AIGCDefaultLabel
	}
	producer := boundedAIGCString(m.GB45438.ContentProducer)
	if producer == "" {
		producer = boundedAIGCString(m.Provider)
	}
	if producer == "" {
		producer = boundedAIGCString(m.Generator)
	}
	produceID := boundedAIGCString(m.GB45438.ProduceID)
	if produceID == "" {
		produceID = boundedAIGCString(m.ContentID)
	}
	return AIGCGB45438Metadata{
		Label:             label,
		ContentProducer:   producer,
		ProduceID:         produceID,
		ReservedCode1:     boundedAIGCString(m.GB45438.ReservedCode1),
		ContentPropagator: boundedAIGCString(m.GB45438.ContentPropagator),
		PropagateID:       boundedAIGCString(m.GB45438.PropagateID),
		ReservedCode2:     boundedAIGCString(m.GB45438.ReservedCode2),
	}
}

func (g AIGCGB45438Metadata) override() AIGCGB45438Override {
	return AIGCGB45438Override{
		Label:             g.Label,
		ContentProducer:   g.ContentProducer,
		ProduceID:         g.ProduceID,
		ReservedCode1:     g.ReservedCode1,
		ContentPropagator: g.ContentPropagator,
		PropagateID:       g.PropagateID,
		ReservedCode2:     g.ReservedCode2,
	}
}

// metadata converts parsed GB 45438 metadata into declaration metadata so the
// inbound state exposes it through the same fields. The original seven fields
// are kept as overrides so the export round-trips exactly.
func (g AIGCGB45438Metadata) metadata() AIGCMetadata {
	return AIGCMetadata{
		Label:     g.Label,
		Provider:  g.ContentProducer,
		ContentID: g.ProduceID,
		GB45438:   g.override(),
	}
}

func (m AIGCMetadata) normalized() AIGCMetadata {
	m.Label = boundedAIGCString(m.Label)
	m.Generator = boundedAIGCString(m.Generator)
	m.Provider = boundedAIGCString(m.Provider)
	m.ContentID = boundedAIGCString(m.ContentID)
	m.Template = boundedAIGCString(m.Template)
	m.Disclosure = boundedAIGCString(m.Disclosure)
	m.GB45438 = AIGCGB45438Override{
		Label:             boundedAIGCString(m.GB45438.Label),
		ContentProducer:   boundedAIGCString(m.GB45438.ContentProducer),
		ProduceID:         boundedAIGCString(m.GB45438.ProduceID),
		ReservedCode1:     boundedAIGCString(m.GB45438.ReservedCode1),
		ContentPropagator: boundedAIGCString(m.GB45438.ContentPropagator),
		PropagateID:       boundedAIGCString(m.GB45438.PropagateID),
		ReservedCode2:     boundedAIGCString(m.GB45438.ReservedCode2),
	}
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
// Inbound is the AIGC metadata parsed from the publisher's own SEI and
// InboundC2PA records a C2PA manifest store seen in keyframe SEI.
type AIGCState struct {
	Declared        *AIGCMetadata `json:"declared,omitempty"`
	DeclaredBy      string        `json:"declared_by,omitempty"`
	DeclaredAt      time.Time     `json:"declared_at,omitempty"`
	Format          string        `json:"format,omitempty"`
	Implicit        bool          `json:"implicit"`
	Injected        uint64        `json:"injected"`
	LastInjectedDTS int64         `json:"last_injected_dts_ms,omitempty"`
	Inbound         *AIGCMetadata `json:"inbound,omitempty"`
	InboundAt       time.Time     `json:"inbound_at,omitempty"`
	InboundDTS      int64         `json:"inbound_dts_ms,omitempty"`
	InboundFormat   string        `json:"inbound_format,omitempty"`
	InboundC2PA     bool          `json:"inbound_c2pa,omitempty"`
	InboundC2PAAt   time.Time     `json:"inbound_c2pa_at,omitempty"`
	InboundC2PADTS  int64         `json:"inbound_c2pa_dts_ms,omitempty"`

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
	return s == nil || (s.Declared == nil && s.Inbound == nil && s.Injected == 0 && !s.InboundC2PA)
}

// GB45438Document returns the GB 45438 export document for the state's
// effective label when that label uses the gb45438 format; otherwise it
// returns nil. A declaration takes precedence over an inbound label.
func (s *AIGCState) GB45438Document() *AIGCGB45438Document {
	if s == nil {
		return nil
	}
	if s.Declared != nil {
		if NormalizeAIGCFormat(s.Format) != AIGCFormatGB45438 {
			return nil
		}
		return &AIGCGB45438Document{AIGC: s.Declared.GB45438Metadata()}
	}
	if s.Inbound != nil && NormalizeAIGCFormat(s.InboundFormat) == AIGCFormatGB45438 {
		return &AIGCGB45438Document{AIGC: s.Inbound.GB45438Metadata()}
	}
	return nil
}

// SetAIGC declares or clears the stream-level AIGC label using the native
// liveforge export format. A non-nil metadata value activates implicit SEI
// injection on subsequent video keyframes; nil clears the declaration while
// preserving the inbound label. source is "api" or "publish". The returned
// state is a copy; callers must not mutate it.
func (s *Stream) SetAIGC(meta *AIGCMetadata, source string, injectInterval time.Duration) *AIGCState {
	return s.SetAIGCWithFormat(meta, source, injectInterval, AIGCFormatLiveForge)
}

// SetAIGCWithFormat declares or clears the stream-level AIGC label, choosing
// the export format (liveforge or gb45438) used for SEI injection and manifest
// metadata. A negative interval keeps the declaration visible through the API
// and HLS metadata while disabling SEI injection.
func (s *Stream) SetAIGCWithFormat(meta *AIGCMetadata, source string, injectInterval time.Duration, format string) *AIGCState {
	s.aigcMu.Lock()
	defer s.aigcMu.Unlock()
	if s.aigc == nil {
		s.aigc = &AIGCState{}
	}
	if injectInterval == 0 {
		injectInterval = defaultAIGCInterval
	}
	s.aigc.injectInterval = injectInterval
	if meta == nil {
		s.aigc.Declared = nil
		s.aigc.DeclaredBy = ""
		s.aigc.DeclaredAt = time.Time{}
		s.aigc.Format = ""
		s.aigc.Implicit = false
		s.aigc.Injected = 0
		s.aigc.LastInjectedDTS = 0
	} else {
		normalized := meta.normalized()
		s.aigc.Declared = &normalized
		s.aigc.DeclaredBy = source
		s.aigc.DeclaredAt = time.Now().UTC()
		s.aigc.Format = NormalizeAIGCFormat(format)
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

// ClearAIGC drops the whole AIGC state, including an inbound label and C2PA
// detection. Modules call it when a publisher generation ends so a new
// publisher never inherits the previous stream's label.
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
// stream has neither a declaration, an inbound label, nor a C2PA manifest.
func (s *Stream) AIGCState() *AIGCState {
	s.aigcMu.Lock()
	defer s.aigcMu.Unlock()
	if s.aigc.empty() {
		return nil
	}
	return s.aigc.clone()
}

// applyAIGCLocked injects the declared implicit SEI label into video keyframes
// and parses inbound labels and manifests from the publisher. The caller holds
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

	// Parse the inbound implicit label and manifests from the publisher's own
	// payload before any injection so a label we inject is never mistaken for
	// the publisher's.
	if keyframe {
		s.observeInboundAIGC(frame.Payload, h265, frame.DTS)
	}
	if !keyframe {
		return frame
	}

	s.aigcMu.Lock()
	var declared *AIGCMetadata
	var interval time.Duration
	format := AIGCFormatLiveForge
	if s.aigc != nil && s.aigc.Declared != nil && s.aigc.injectInterval >= 0 {
		d := *s.aigc.Declared
		declared = &d
		interval = s.aigc.injectInterval
		if interval == 0 {
			interval = defaultAIGCInterval
		}
		format = NormalizeAIGCFormat(s.aigc.Format)
	}
	s.aigcMu.Unlock()

	if declared == nil || !s.aigcDueLocked(frame.DTS, interval) {
		return frame
	}
	if _, exists := sei.FindUserDataSEI(frame.Payload, h265, AIGCSEIUUID); exists {
		return frame
	}
	var data []byte
	var err error
	if format == AIGCFormatGB45438 {
		data, err = json.Marshal(AIGCGB45438Document{AIGC: declared.GB45438Metadata()})
	} else {
		data, err = json.Marshal(aigcSEIEnvelope{Version: 1, AIGCMetadata: *declared})
	}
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

// observeInboundAIGC parses the publisher's AIGC metadata from a keyframe: a
// LiveForge envelope or GB 45438 document under the LiveForge UUID, a
// GB 45438 document under any other user_data_unregistered UUID, and the
// presence of a C2PA manifest store.
func (s *Stream) observeInboundAIGC(payload []byte, h265 bool, dts int64) {
	_, c2pa := sei.FindUserDataSEI(payload, h265, C2PASEIUUID)
	var meta *AIGCMetadata
	format := ""
	if data, ok := sei.FindUserDataSEI(payload, h265, AIGCSEIUUID); ok {
		if parsed, parsedFormat, ok := parseAIGCSEIData(data); ok {
			normalized := parsed.normalized()
			meta = &normalized
			format = parsedFormat
		}
	}
	if meta == nil {
		for _, msg := range sei.FindUserDataSEIs(payload, h265) {
			if msg.UUID == AIGCSEIUUID || msg.UUID == C2PASEIUUID {
				continue
			}
			if parsed, ok := parseAIGCGB45438Data(msg.Data); ok {
				normalized := parsed.normalized()
				meta = &normalized
				format = AIGCFormatGB45438
				break
			}
		}
	}
	if meta != nil {
		s.recordInboundAIGC(*meta, format, dts)
	}
	if c2pa {
		s.recordInboundC2PA(dts)
	}
}

// parseAIGCSEIData parses a user_data_unregistered payload carried under the
// LiveForge UUID. It accepts the LiveForge JSON envelope and the GB 45438
// document.
func parseAIGCSEIData(data []byte) (AIGCMetadata, string, bool) {
	var doc struct {
		Version int `json:"v"`
		AIGCMetadata
		AIGC *AIGCGB45438Metadata `json:"AIGC"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return AIGCMetadata{}, "", false
	}
	if doc.AIGC != nil {
		return doc.AIGC.metadata(), AIGCFormatGB45438, true
	}
	return doc.AIGCMetadata, AIGCFormatLiveForge, true
}

// parseAIGCGB45438Data parses a user_data_unregistered payload as a GB 45438
// document. It requires an AIGC object with at least one non-empty field.
func parseAIGCGB45438Data(data []byte) (AIGCMetadata, bool) {
	var doc struct {
		AIGC *AIGCGB45438Metadata `json:"AIGC"`
	}
	if err := json.Unmarshal(data, &doc); err != nil || doc.AIGC == nil {
		return AIGCMetadata{}, false
	}
	if *doc.AIGC == (AIGCGB45438Metadata{}) {
		return AIGCMetadata{}, false
	}
	return doc.AIGC.metadata(), true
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

func (s *Stream) recordInboundAIGC(meta AIGCMetadata, format string, dts int64) {
	s.aigcMu.Lock()
	if s.aigc == nil {
		s.aigc = &AIGCState{}
	}
	if s.aigc.Inbound != nil && *s.aigc.Inbound == meta && s.aigc.InboundFormat == format {
		s.aigcMu.Unlock()
		return
	}
	copyMeta := meta
	s.aigc.Inbound = &copyMeta
	s.aigc.InboundAt = time.Now().UTC()
	s.aigc.InboundDTS = dts
	s.aigc.InboundFormat = format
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

// recordInboundC2PA notes the first C2PA manifest store seen in keyframe SEI
// and emits EventAIGC with the c2pa change. Repeated sightings are suppressed.
func (s *Stream) recordInboundC2PA(dts int64) {
	s.aigcMu.Lock()
	if s.aigc == nil {
		s.aigc = &AIGCState{}
	}
	if s.aigc.InboundC2PA {
		s.aigcMu.Unlock()
		return
	}
	s.aigc.InboundC2PA = true
	s.aigc.InboundC2PAAt = time.Now().UTC()
	s.aigc.InboundC2PADTS = dts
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
			AIGCChangeExtraKey:     AIGCChangeC2PA,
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

// AIGCChangeC2PA is the aigc_change value emitted when an inbound C2PA
// manifest store is first detected.
const AIGCChangeC2PA = "c2pa"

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

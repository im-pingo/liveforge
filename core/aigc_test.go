package core

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/im-pingo/liveforge/pkg/sei"
)

func newAIGCTestStream(t *testing.T, bus *EventBus) *Stream {
	t.Helper()
	cfg := config.StreamConfig{GOPCache: true, GOPCacheNum: 1, RingBufferSize: 64}
	return NewStream("live/aigc", cfg, config.LimitsConfig{}, bus)
}

func aigcTestVideoFrame(codec avframe.CodecType, frameType avframe.FrameType, dts int64) *avframe.AVFrame {
	payload := []byte{0, 0, 0, 2, 0x65, 0x88}
	if codec == avframe.CodecH265 {
		payload = []byte{0, 0, 0, 2, 0x26, 0x01}
	}
	return avframe.NewAVFrame(avframe.MediaTypeVideo, codec, frameType, dts, dts, append([]byte(nil), payload...))
}

func decodedAIGCLabel(t *testing.T, payload []byte, h265 bool) AIGCMetadata {
	t.Helper()
	data, ok := sei.FindUserDataSEI(payload, h265, AIGCSEIUUID)
	if !ok {
		t.Fatalf("no AIGC SEI found in payload")
	}
	var envelope aigcSEIEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatalf("unmarshal AIGC SEI: %v", err)
	}
	if envelope.Version != 1 {
		t.Fatalf("AIGC SEI version = %d, want 1", envelope.Version)
	}
	return envelope.AIGCMetadata
}

func TestSetAIGCNormalizesAndClears(t *testing.T) {
	s := newAIGCTestStream(t, nil)
	if got := s.AIGCState(); got != nil {
		t.Fatalf("initial AIGC state = %+v, want nil", got)
	}

	state := s.SetAIGC(&AIGCMetadata{
		Label:     "  ",
		Generator: "  " + strings.Repeat("g", 300),
		Provider:  " acme ",
		ContentID: " c-1 ",
	}, AIGCDeclaredByAPI, time.Second)
	if state == nil || state.Declared == nil {
		t.Fatalf("declared AIGC state = %+v, want declaration", state)
	}
	if state.Declared.Label != AIGCDefaultLabel {
		t.Fatalf("label = %q, want default %q", state.Declared.Label, AIGCDefaultLabel)
	}
	if len(state.Declared.Generator) != maxAIGCFieldBytes {
		t.Fatalf("generator length = %d, want %d", len(state.Declared.Generator), maxAIGCFieldBytes)
	}
	if state.Declared.Provider != "acme" || state.Declared.ContentID != "c-1" {
		t.Fatalf("provider/content id = %q/%q, want trimmed values", state.Declared.Provider, state.Declared.ContentID)
	}
	if state.DeclaredBy != AIGCDeclaredByAPI || !state.Implicit || state.DeclaredAt.IsZero() {
		t.Fatalf("state metadata = %+v, want api declaration marked implicit", state)
	}

	// Returned state must be a copy.
	state.Declared.Label = "mutated"
	if got := s.AIGCState(); got == nil || got.Declared.Label != AIGCDefaultLabel {
		t.Fatalf("AIGCState returned internal state: %+v", got)
	}

	if got := s.SetAIGC(nil, AIGCDeclaredByAPI, 0); got != nil {
		t.Fatalf("state after clear = %+v, want nil", got)
	}
	if got := s.AIGCState(); got != nil {
		t.Fatalf("AIGCState after clear = %+v, want nil", got)
	}
}

func TestAIGCInjectsSEIOnKeyframesAtInterval(t *testing.T) {
	for _, codec := range []avframe.CodecType{avframe.CodecH264, avframe.CodecH265} {
		t.Run(codec.String(), func(t *testing.T) {
			s := newAIGCTestStream(t, nil)
			s.SetAIGC(&AIGCMetadata{Label: "AI生成", Generator: "liveforge-test", ContentID: "stream-1"}, AIGCDeclaredByAPI, 2*time.Second)

			seq := avframe.NewAVFrame(avframe.MediaTypeVideo, codec, avframe.FrameTypeSequenceHeader, 0, 0, []byte{1, 2, 3})
			if !s.WriteFrame(seq) {
				t.Fatal("sequence header rejected")
			}
			if _, ok := sei.FindUserDataSEI(seq.Payload, codec == avframe.CodecH265, AIGCSEIUUID); ok {
				t.Fatal("sequence header must not carry AIGC SEI")
			}

			inter := aigcTestVideoFrame(codec, avframe.FrameTypeInterframe, 500)
			if !s.WriteFrame(inter) {
				t.Fatal("interframe rejected")
			}
			if _, ok := sei.FindUserDataSEI(inter.Payload, codec == avframe.CodecH265, AIGCSEIUUID); ok {
				t.Fatal("interframe must not carry AIGC SEI")
			}

			key0 := aigcTestVideoFrame(codec, avframe.FrameTypeKeyframe, 0)
			originalPayload := append([]byte(nil), key0.Payload...)
			if !s.WriteFrame(key0) {
				t.Fatal("keyframe rejected")
			}
			if string(key0.Payload) != string(originalPayload) {
				t.Fatal("caller frame payload was mutated in place")
			}
			state := s.AIGCState()
			if state.Injected != 1 || state.LastInjectedDTS != 0 {
				t.Fatalf("after first keyframe injected=%d last=%d, want 1/0", state.Injected, state.LastInjectedDTS)
			}
			// The stored keyframe (ring buffer) carries the injected SEI.
			reader := s.RingBuffer().NewReaderAt(0)
			var stored *avframe.AVFrame
			for {
				res := reader.TryReadResult()
				if !res.OK || res.Value == nil {
					break
				}
				if res.Value.MediaType.IsVideo() && res.Value.FrameType.IsKeyframe() && res.Value.DTS == 0 {
					stored = res.Value
					break
				}
			}
			if stored == nil {
				t.Fatal("injected keyframe not found in ring buffer")
			}
			label := decodedAIGCLabel(t, stored.Payload, codec == avframe.CodecH265)
			if label.Label != "AI生成" || label.Generator != "liveforge-test" || label.ContentID != "stream-1" {
				t.Fatalf("injected label = %+v", label)
			}
			reader.Close()

			// Keyframe before the interval elapses must not be re-injected.
			key1 := aigcTestVideoFrame(codec, avframe.FrameTypeKeyframe, 1000)
			s.WriteFrame(key1)
			if got := s.AIGCState().Injected; got != 1 {
				t.Fatalf("injected within interval = %d, want 1", got)
			}

			// Keyframe at the interval boundary is injected again.
			key2 := aigcTestVideoFrame(codec, avframe.FrameTypeKeyframe, 2000)
			s.WriteFrame(key2)
			if got := s.AIGCState(); got.Injected != 2 || got.LastInjectedDTS != 2000 {
				t.Fatalf("after boundary keyframe = %+v, want injected 2 at 2000", got)
			}

			// A DTS reset (new publisher generation) triggers immediate injection.
			keyReset := aigcTestVideoFrame(codec, avframe.FrameTypeKeyframe, 0)
			s.WriteFrame(keyReset)
			if got := s.AIGCState(); got.Injected != 3 || got.LastInjectedDTS != 0 {
				t.Fatalf("after DTS reset = %+v, want injected 3 at 0", got)
			}
		})
	}
}

func TestAIGCDoesNotTouchUnsupportedCodecsOrAudio(t *testing.T) {
	s := newAIGCTestStream(t, nil)
	s.SetAIGC(&AIGCMetadata{Generator: "gen"}, AIGCDeclaredByAPI, time.Second)

	av1 := avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecAV1, avframe.FrameTypeKeyframe, 0, 0, []byte{0x12, 0x00})
	s.WriteFrame(av1)
	if s.AIGCState().Injected != 0 {
		t.Fatalf("AV1 frame was labeled: %+v", s.AIGCState())
	}
	audio := avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecOpus, avframe.FrameTypeKeyframe, 0, 0, []byte{0xf8, 0xff, 0xfe})
	s.WriteFrame(audio)
	if s.AIGCState().Injected != 0 {
		t.Fatalf("audio frame was labeled: %+v", s.AIGCState())
	}
}

func TestAIGCAcceptsPublishParamsStyleMetadataOnlyWhenDeclared(t *testing.T) {
	s := newAIGCTestStream(t, nil)
	// Undeclared, unlabeled keyframe stays untouched and emits no state.
	key := aigcTestVideoFrame(avframe.CodecH264, avframe.FrameTypeKeyframe, 0)
	s.WriteFrame(key)
	if s.AIGCState() != nil {
		t.Fatalf("unexpected AIGC state: %+v", s.AIGCState())
	}
	if _, ok := sei.FindUserDataSEI(key.Payload, false, AIGCSEIUUID); ok {
		t.Fatal("undeclared stream must not be labeled")
	}
}

func TestAIGCParsesInboundSEIAndEmitsEvent(t *testing.T) {
	bus := NewEventBus()
	events := make(chan *EventContext, 4)
	bus.Register(HookRegistration{
		Event:    EventAIGC,
		Mode:     HookAsync,
		Consumer: "aigc-test",
		Handler: func(ctx *EventContext) error {
			events <- ctx
			return nil
		},
	})
	s := newAIGCTestStream(t, bus)

	inboundData, err := json.Marshal(aigcSEIEnvelope{
		Version: 1,
		AIGCMetadata: AIGCMetadata{
			Label:     "AI合成",
			Generator: "vendor-model-1",
			Provider:  "vendor",
			ContentID: "abc",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	payload := sei.AppendUserDataSEI([]byte{0, 0, 0, 2, 0x65, 0x88}, false, AIGCSEIUUID, inboundData)
	key := avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 0, 0, payload)
	s.WriteFrame(key)

	state := s.AIGCState()
	if state == nil || state.Inbound == nil {
		t.Fatalf("inbound state = %+v, want inbound label", state)
	}
	if state.Inbound.Label != "AI合成" || state.Inbound.Generator != "vendor-model-1" || state.Inbound.Provider != "vendor" || state.Inbound.ContentID != "abc" {
		t.Fatalf("inbound label = %+v", state.Inbound)
	}
	if state.Injected != 0 {
		t.Fatalf("inbound parsing must not count as injection: %+v", state)
	}

	select {
	case ctx := <-events:
		if ctx.StreamKey != "live/aigc" {
			t.Fatalf("event stream key = %q", ctx.StreamKey)
		}
		if change, _ := ctx.Extra[AIGCChangeExtraKey].(string); change != "inbound" {
			t.Fatalf("event change = %v, want inbound", ctx.Extra[AIGCChangeExtraKey])
		}
		got, ok := ctx.Extra[EventAIGCStateExtraKey].(*AIGCState)
		if !ok || got == nil || got.Inbound == nil || got.Inbound.ContentID != "abc" {
			t.Fatalf("event state = %#v", ctx.Extra[EventAIGCStateExtraKey])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("EventAIGC was not emitted for inbound label")
	}

	// Repeating the same label on later keyframes emits nothing new.
	s.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 1000, 1000, append([]byte(nil), payload...)))
	select {
	case ctx := <-events:
		t.Fatalf("unexpected duplicate EventAIGC: %+v", ctx)
	case <-time.After(100 * time.Millisecond):
	}

	// A changed label updates the state and emits a new event.
	changedData, _ := json.Marshal(aigcSEIEnvelope{Version: 1, AIGCMetadata: AIGCMetadata{Label: "AI合成", Generator: "vendor-model-2"}})
	changedPayload := sei.AppendUserDataSEI([]byte{0, 0, 0, 2, 0x65, 0x88}, false, AIGCSEIUUID, changedData)
	s.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 2000, 2000, changedPayload))
	select {
	case <-events:
	case <-time.After(2 * time.Second):
		t.Fatal("EventAIGC was not emitted for changed inbound label")
	}
	if got := s.AIGCState().Inbound; got == nil || got.Generator != "vendor-model-2" {
		t.Fatalf("inbound after change = %+v", got)
	}
}

func TestAIGCDeclarationIsNotReportedAsInbound(t *testing.T) {
	bus := NewEventBus()
	events := make(chan *EventContext, 4)
	bus.Register(HookRegistration{
		Event:    EventAIGC,
		Mode:     HookAsync,
		Consumer: "aigc-test",
		Handler: func(ctx *EventContext) error {
			events <- ctx
			return nil
		},
	})
	s := newAIGCTestStream(t, bus)
	s.SetAIGC(&AIGCMetadata{Generator: "liveforge-test"}, AIGCDeclaredByAPI, time.Second)

	s.WriteFrame(aigcTestVideoFrame(avframe.CodecH264, avframe.FrameTypeKeyframe, 0))
	s.WriteFrame(aigcTestVideoFrame(avframe.CodecH264, avframe.FrameTypeKeyframe, 1000))

	state := s.AIGCState()
	if state.Injected != 2 {
		t.Fatalf("injected = %d, want 2", state.Injected)
	}
	if state.Inbound != nil {
		t.Fatalf("declared label was reported as inbound: %+v", state.Inbound)
	}
	select {
	case ctx := <-events:
		t.Fatalf("unexpected EventAIGC for own declaration: %+v", ctx)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestAIGCEmitChangeReportsCurrentState(t *testing.T) {
	bus := NewEventBus()
	events := make(chan *EventContext, 4)
	bus.Register(HookRegistration{
		Event:    EventAIGC,
		Mode:     HookAsync,
		Consumer: "aigc-test",
		Handler: func(ctx *EventContext) error {
			events <- ctx
			return nil
		},
	})
	s := newAIGCTestStream(t, bus)
	s.SetAIGC(&AIGCMetadata{ContentID: "c-9"}, AIGCDeclaredByPublish, time.Second)
	s.EmitAIGCChange(AIGCDeclaredByPublish)

	select {
	case ctx := <-events:
		if change, _ := ctx.Extra[AIGCChangeExtraKey].(string); change != AIGCDeclaredByPublish {
			t.Fatalf("change = %v, want publish", ctx.Extra[AIGCChangeExtraKey])
		}
		state, ok := ctx.Extra[EventAIGCStateExtraKey].(*AIGCState)
		if !ok || state == nil || state.Declared == nil || state.Declared.ContentID != "c-9" {
			t.Fatalf("event state = %#v", ctx.Extra[EventAIGCStateExtraKey])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("EventAIGC was not emitted")
	}
}

func storedAIGCKeyframe(t *testing.T, s *Stream, dts int64) *avframe.AVFrame {
	t.Helper()
	reader := s.RingBuffer().NewReaderAt(0)
	defer reader.Close()
	for {
		res := reader.TryReadResult()
		if !res.OK || res.Value == nil {
			t.Fatalf("keyframe at dts %d not found in ring buffer", dts)
		}
		if res.Value.MediaType.IsVideo() && res.Value.FrameType.IsKeyframe() && res.Value.DTS == dts {
			return res.Value
		}
	}
}

func TestAIGCMetadataGB45438Derivation(t *testing.T) {
	meta := AIGCMetadata{Label: "AI生成", Generator: "model-x", Provider: "acme", ContentID: "c-1"}
	got := meta.GB45438Metadata()
	want := AIGCGB45438Metadata{Label: "AI生成", ContentProducer: "acme", ProduceID: "c-1"}
	if got != want {
		t.Fatalf("derived GB45438 metadata = %+v, want %+v", got, want)
	}
	meta.Provider = ""
	if got = meta.GB45438Metadata(); got.ContentProducer != "model-x" {
		t.Fatalf("ContentProducer fallback = %q, want generator", got.ContentProducer)
	}
	if got = (AIGCMetadata{}).GB45438Metadata(); got.Label != AIGCDefaultLabel || got.ContentProducer != "" || got.ProduceID != "" {
		t.Fatalf("empty GB45438 metadata = %+v", got)
	}
	meta.GB45438 = AIGCGB45438Override{
		Label: "1", ContentProducer: "Acme Studio", ProduceID: "p-9", ReservedCode1: "r1",
		ContentPropagator: "Acme Live", PropagateID: "live-7", ReservedCode2: "r2",
	}
	got = meta.GB45438Metadata()
	want = AIGCGB45438Metadata{
		Label: "1", ContentProducer: "Acme Studio", ProduceID: "p-9", ReservedCode1: "r1",
		ContentPropagator: "Acme Live", PropagateID: "live-7", ReservedCode2: "r2",
	}
	if got != want {
		t.Fatalf("overridden GB45438 metadata = %+v, want %+v", got, want)
	}
}

func TestAIGCGB45438DocumentEmitsAllSevenFields(t *testing.T) {
	doc := AIGCGB45438Document{AIGC: (AIGCMetadata{Label: "AIGC", Provider: "acme"}).GB45438Metadata()}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]map[string]string
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("document is not a JSON object: %v (%s)", err, data)
	}
	fields := raw["AIGC"]
	if len(fields) != 7 {
		t.Fatalf("AIGC fields = %d, want 7: %s", len(fields), data)
	}
	for _, key := range []string{"Label", "ContentProducer", "ProduceID", "ReservedCode1", "ContentPropagator", "PropagateID", "ReservedCode2"} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("missing field %q in %s", key, data)
		}
	}
	if fields["Label"] != "AIGC" || fields["ContentProducer"] != "acme" || fields["ProduceID"] != "" {
		t.Fatalf("unexpected fields: %s", data)
	}
}

func TestSetAIGCWithFormatNormalizesTemplateDisclosureAndOverrides(t *testing.T) {
	s := newAIGCTestStream(t, nil)
	state := s.SetAIGCWithFormat(&AIGCMetadata{
		Template:   "  eu-ai-act-art50  ",
		Disclosure: "  This content has been artificially generated.  ",
		GB45438: AIGCGB45438Override{
			ContentProducer: "  " + strings.Repeat("p", 300) + "  ",
			PropagateID:     " live-7 ",
		},
	}, AIGCDeclaredByAPI, time.Second, " GB45438 ")
	if state == nil || state.Declared == nil {
		t.Fatalf("declared state = %+v", state)
	}
	if state.Format != AIGCFormatGB45438 {
		t.Fatalf("format = %q, want %q", state.Format, AIGCFormatGB45438)
	}
	if state.Declared.Label != AIGCDefaultLabel || state.Declared.Template != "eu-ai-act-art50" ||
		state.Declared.Disclosure != "This content has been artificially generated." {
		t.Fatalf("declared metadata = %+v", state.Declared)
	}
	if len(state.Declared.GB45438.ContentProducer) != maxAIGCFieldBytes || state.Declared.GB45438.PropagateID != "live-7" {
		t.Fatalf("declared overrides = %+v", state.Declared.GB45438)
	}
	state.Declared.GB45438.PropagateID = "mutated"
	if got := s.AIGCState(); got == nil || got.Declared.GB45438.PropagateID != "live-7" {
		t.Fatalf("AIGCState returned internal state: %+v", got)
	}

	// SetAIGC keeps the native liveforge format and an unknown format falls back to it.
	s2 := newAIGCTestStream(t, nil)
	if got := s2.SetAIGC(&AIGCMetadata{Generator: "g"}, AIGCDeclaredByAPI, time.Second); got == nil || got.Format != AIGCFormatLiveForge {
		t.Fatalf("SetAIGC state = %+v, want liveforge format", got)
	}
	s3 := newAIGCTestStream(t, nil)
	if got := s3.SetAIGCWithFormat(&AIGCMetadata{Generator: "g"}, AIGCDeclaredByAPI, time.Second, "unknown"); got == nil || got.Format != AIGCFormatLiveForge {
		t.Fatalf("unknown format state = %+v, want liveforge format", got)
	}
}

func TestAIGCInjectsTemplateAndDisclosureInLiveForgeEnvelope(t *testing.T) {
	s := newAIGCTestStream(t, nil)
	s.SetAIGC(&AIGCMetadata{
		Label:      "AI-generated",
		Template:   "eu-ai-act-art50",
		Disclosure: "This content has been artificially generated or manipulated.",
	}, AIGCDeclaredByAPI, time.Second)
	s.WriteFrame(aigcTestVideoFrame(avframe.CodecH264, avframe.FrameTypeKeyframe, 0))
	stored := storedAIGCKeyframe(t, s, 0)
	data, ok := sei.FindUserDataSEI(stored.Payload, false, AIGCSEIUUID)
	if !ok {
		t.Fatal("no AIGC SEI injected")
	}
	var envelope aigcSEIEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	if envelope.Version != 1 || envelope.Template != "eu-ai-act-art50" ||
		envelope.Disclosure != "This content has been artificially generated or manipulated." {
		t.Fatalf("envelope = %+v", envelope)
	}
	if strings.Contains(string(data), "gb45438") {
		t.Fatalf("liveforge envelope carries gb45438 overrides: %s", data)
	}
}

func TestAIGCInjectsGB45438SEI(t *testing.T) {
	for _, codec := range []avframe.CodecType{avframe.CodecH264, avframe.CodecH265} {
		t.Run(codec.String(), func(t *testing.T) {
			s := newAIGCTestStream(t, nil)
			s.SetAIGCWithFormat(&AIGCMetadata{
				Label: "AI生成", Provider: "acme", ContentID: "c-1",
				GB45438: AIGCGB45438Override{ContentPropagator: "Acme Live", PropagateID: "live-7"},
			}, AIGCDeclaredByAPI, time.Second, AIGCFormatGB45438)
			s.WriteFrame(aigcTestVideoFrame(codec, avframe.FrameTypeKeyframe, 0))
			stored := storedAIGCKeyframe(t, s, 0)
			data, ok := sei.FindUserDataSEI(stored.Payload, codec == avframe.CodecH265, AIGCSEIUUID)
			if !ok {
				t.Fatal("no AIGC SEI injected")
			}
			var raw map[string]map[string]string
			if err := json.Unmarshal(data, &raw); err != nil {
				t.Fatalf("GB45438 SEI is not a JSON document: %v (%s)", err, data)
			}
			if len(raw["AIGC"]) != 7 {
				t.Fatalf("GB45438 SEI fields = %d, want 7: %s", len(raw["AIGC"]), data)
			}
			var doc AIGCGB45438Document
			if err := json.Unmarshal(data, &doc); err != nil {
				t.Fatal(err)
			}
			want := AIGCGB45438Metadata{
				Label: "AI生成", ContentProducer: "acme", ProduceID: "c-1",
				ContentPropagator: "Acme Live", PropagateID: "live-7",
			}
			if doc.AIGC != want {
				t.Fatalf("GB45438 SEI = %+v, want %+v", doc.AIGC, want)
			}
			state := s.AIGCState()
			if state.Injected != 1 || state.Format != AIGCFormatGB45438 {
				t.Fatalf("state = %+v", state)
			}
			if state.Inbound != nil || state.InboundFormat != "" {
				t.Fatalf("own GB45438 injection reported as inbound: %+v", state)
			}
		})
	}
}

func TestAIGCParsesInboundGB45438Metadata(t *testing.T) {
	bus := NewEventBus()
	events := make(chan *EventContext, 4)
	bus.Register(HookRegistration{
		Event: EventAIGC, Mode: HookAsync, Consumer: "aigc-test",
		Handler: func(ctx *EventContext) error { events <- ctx; return nil },
	})
	gb := AIGCGB45438Metadata{
		Label: "AI合成", ContentProducer: "Vendor", ProduceID: "p-1",
		ContentPropagator: "Platform", PropagateID: "pp-2",
	}
	doc, err := json.Marshal(AIGCGB45438Document{AIGC: gb})
	if err != nil {
		t.Fatal(err)
	}
	thirdParty := [16]byte{0x47, 0x42, 0x34, 0x35, 0x34, 0x33, 0x38, 0x00, 0, 0, 0, 0, 0, 0, 0, 1}
	keyframe := func(payload []byte, dts int64) *avframe.AVFrame {
		return avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, dts, dts, payload)
	}

	// A GB45438 document under a third-party UUID is found by scanning all
	// user_data_unregistered messages.
	s := newAIGCTestStream(t, bus)
	s.WriteFrame(keyframe(sei.AppendUserDataSEI([]byte{0, 0, 0, 2, 0x65, 0x88}, false, thirdParty, doc), 0))
	state := s.AIGCState()
	if state == nil || state.Inbound == nil || state.InboundFormat != AIGCFormatGB45438 {
		t.Fatalf("inbound GB45438 state = %+v", state)
	}
	if state.Inbound.Label != "AI合成" || state.Inbound.Provider != "Vendor" || state.Inbound.ContentID != "p-1" {
		t.Fatalf("inbound GB45438 label = %+v", state.Inbound)
	}
	if state.Inbound.GB45438.ContentPropagator != "Platform" || state.Inbound.GB45438.PropagateID != "pp-2" {
		t.Fatalf("inbound GB45438 overrides = %+v", state.Inbound.GB45438)
	}
	if exported := state.GB45438Document(); exported == nil || exported.AIGC != gb {
		t.Fatalf("exported GB45438 document = %+v, want %+v", exported, gb)
	}
	select {
	case ctx := <-events:
		if change, _ := ctx.Extra[AIGCChangeExtraKey].(string); change != "inbound" {
			t.Fatalf("event change = %v, want inbound", ctx.Extra[AIGCChangeExtraKey])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("EventAIGC was not emitted for inbound GB45438 metadata")
	}

	// A GB45438 document under the LiveForge UUID is parsed as gb45438 too.
	sameUUID := newAIGCTestStream(t, nil)
	sameUUID.WriteFrame(keyframe(sei.AppendUserDataSEI([]byte{0, 0, 0, 2, 0x65, 0x88}, false, AIGCSEIUUID, doc), 0))
	if got := sameUUID.AIGCState(); got == nil || got.Inbound == nil || got.InboundFormat != AIGCFormatGB45438 || got.Inbound.Label != "AI合成" {
		t.Fatalf("same-UUID GB45438 state = %+v", got)
	}

	// Unrelated user data does not declare AI content.
	other := newAIGCTestStream(t, nil)
	other.WriteFrame(keyframe(sei.AppendUserDataSEI([]byte{0, 0, 0, 2, 0x65, 0x88}, false, thirdParty, []byte(`{"vendor":{"note":"hello"}}`)), 0))
	if got := other.AIGCState(); got != nil {
		t.Fatalf("unrelated user data produced AIGC state: %+v", got)
	}
}

func TestAIGCDetectsInboundC2PAManifest(t *testing.T) {
	if string(C2PASEIUUID[:4]) != "c2pa" {
		t.Fatalf("C2PASEIUUID = %x, want c2pa prefix", C2PASEIUUID)
	}
	bus := NewEventBus()
	events := make(chan *EventContext, 4)
	bus.Register(HookRegistration{
		Event: EventAIGC, Mode: HookAsync, Consumer: "aigc-test",
		Handler: func(ctx *EventContext) error { events <- ctx; return nil },
	})
	s := newAIGCTestStream(t, bus)
	c2paPayload := sei.AppendUserDataSEI([]byte{0, 0, 0, 2, 0x65, 0x88}, false, C2PASEIUUID, []byte("manifest-store"))
	s.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 500, 500, c2paPayload))
	state := s.AIGCState()
	if state == nil || !state.InboundC2PA || state.InboundC2PADTS != 500 || state.InboundC2PAAt.IsZero() {
		t.Fatalf("C2PA state = %+v, want inbound C2PA at dts 500", state)
	}
	if state.Inbound != nil || state.Injected != 0 {
		t.Fatalf("C2PA-only state = %+v", state)
	}
	select {
	case ctx := <-events:
		if change, _ := ctx.Extra[AIGCChangeExtraKey].(string); change != "c2pa" {
			t.Fatalf("event change = %v, want c2pa", ctx.Extra[AIGCChangeExtraKey])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("EventAIGC was not emitted for inbound C2PA")
	}
	// Repeating the manifest on later keyframes emits nothing new.
	s.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 1500, 1500, append([]byte(nil), c2paPayload...)))
	select {
	case ctx := <-events:
		t.Fatalf("unexpected duplicate EventAIGC: %+v", ctx)
	case <-time.After(100 * time.Millisecond):
	}

	// A keyframe carrying both an AIGC label and a C2PA manifest records both.
	combined := newAIGCTestStream(t, bus)
	labelData, _ := json.Marshal(aigcSEIEnvelope{Version: 1, AIGCMetadata: AIGCMetadata{Label: "AI合成"}})
	both := sei.AppendUserDataSEI([]byte{0, 0, 0, 2, 0x65, 0x88}, false, AIGCSEIUUID, labelData)
	both = sei.AppendUserDataSEI(both, false, C2PASEIUUID, []byte("manifest-store"))
	combined.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 0, 0, both))
	got := combined.AIGCState()
	if got == nil || got.Inbound == nil || !got.InboundC2PA {
		t.Fatalf("combined state = %+v, want inbound label and C2PA", got)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-events:
		case <-time.After(2 * time.Second):
			t.Fatalf("expected 2 events for combined keyframe, got %d", i)
		}
	}

	// Clearing the stream drops the C2PA detection as well.
	s.ClearAIGC()
	if got := s.AIGCState(); got != nil {
		t.Fatalf("state after ClearAIGC = %+v, want nil", got)
	}
}

func TestAIGCStateGB45438Document(t *testing.T) {
	if got := (*AIGCState)(nil).GB45438Document(); got != nil {
		t.Fatalf("nil state document = %+v", got)
	}
	if got := (&AIGCState{Declared: &AIGCMetadata{Label: "AIGC"}, Format: AIGCFormatLiveForge}).GB45438Document(); got != nil {
		t.Fatalf("liveforge state document = %+v", got)
	}
	if got := (&AIGCState{Declared: &AIGCMetadata{Label: "AIGC"}}).GB45438Document(); got != nil {
		t.Fatalf("default-format state document = %+v", got)
	}
	declared := &AIGCState{Declared: &AIGCMetadata{Label: "AIGC", Provider: "acme"}, Format: AIGCFormatGB45438}
	doc := declared.GB45438Document()
	if doc == nil || doc.AIGC.Label != "AIGC" || doc.AIGC.ContentProducer != "acme" {
		t.Fatalf("declared GB45438 document = %+v", doc)
	}
	inbound := &AIGCState{Inbound: &AIGCMetadata{Label: "AI", GB45438: AIGCGB45438Override{ContentProducer: "Vendor"}}, InboundFormat: AIGCFormatGB45438}
	if doc = inbound.GB45438Document(); doc == nil || doc.AIGC.ContentProducer != "Vendor" {
		t.Fatalf("inbound GB45438 document = %+v", doc)
	}
	if doc = (&AIGCState{Inbound: &AIGCMetadata{Label: "AI"}}).GB45438Document(); doc != nil {
		t.Fatalf("inbound liveforge document = %+v", doc)
	}
	mixed := &AIGCState{
		Declared:      &AIGCMetadata{Label: "declared"},
		Format:        AIGCFormatLiveForge,
		Inbound:       &AIGCMetadata{Label: "inbound"},
		InboundFormat: AIGCFormatGB45438,
	}
	if doc = mixed.GB45438Document(); doc != nil {
		t.Fatalf("declared liveforge state exported GB45438 document: %+v", doc)
	}
}

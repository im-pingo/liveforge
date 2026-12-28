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

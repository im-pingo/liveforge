package httpstream

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

type bridgePrivacyStub struct {
	mappings [][2]string
}

func (s *bridgePrivacyStub) Name() string                   { return "privacy" }
func (s *bridgePrivacyStub) Init(*core.Server) error        { return nil }
func (s *bridgePrivacyStub) Hooks() []core.HookRegistration { return nil }
func (s *bridgePrivacyStub) Close() error                   { return nil }

func (s *bridgePrivacyStub) ConsentAllowed(string, core.ConsentPurpose) bool { return true }
func (s *bridgePrivacyStub) ConsentRecord(key string) core.ConsentRecord {
	return core.ConsentRecord{StreamKey: key}
}

func (s *bridgePrivacyStub) Redact(text string) (string, int) {
	count := 0
	for _, mapping := range s.mappings {
		if strings.Contains(text, mapping[0]) {
			text = strings.ReplaceAll(text, mapping[0], mapping[1])
			count++
		}
	}
	return text, count
}

func newBridgeTestModule(t *testing.T, subBridge config.HLSSubtitleBridgeConfig, metaBridge config.HLSMetadataBridgeConfig, privacy *bridgePrivacyStub) *Module {
	t.Helper()
	serverCfg := &config.Config{}
	serverCfg.HTTP.Subtitles = config.HLSSubtitleConfig{
		Enabled:           true,
		MaxCues:           8,
		MaxTextBytes:      32,
		MaxCuesPerRequest: 4,
		MaxLanguages:      8,
		Bridge:            subBridge,
	}
	serverCfg.HTTP.Metadata = config.HLSMetadataConfig{
		Enabled:             true,
		MaxEvents:           8,
		MaxEventBytes:       512,
		MaxEventsPerRequest: 4,
		Bridge:              metaBridge,
	}
	server := core.NewServer(serverCfg)
	if privacy != nil {
		server.RegisterModule(privacy)
	}
	module := NewModule()
	module.server = server
	return module
}

func TestBridgeHooksRegistered(t *testing.T) {
	module := NewModule()
	seen := map[core.EventType]string{}
	for _, hook := range module.Hooks() {
		seen[hook.Event] = hook.Consumer
	}
	if seen[core.EventTranscript] != "httpstream-transcript-bridge" {
		t.Fatalf("transcript bridge hook = %q", seen[core.EventTranscript])
	}
	if seen[core.EventAnalysisResult] != "httpstream-analysis-bridge" {
		t.Fatalf("analysis bridge hook = %q", seen[core.EventAnalysisResult])
	}
}

func TestTranscriptBridgePopulatesSubtitles(t *testing.T) {
	module := newBridgeTestModule(t,
		config.HLSSubtitleBridgeConfig{Enabled: true, StreamPattern: "live/*"},
		config.HLSMetadataBridgeConfig{},
		nil,
	)
	ctx := &core.EventContext{
		StreamKey: "live/test",
		Extra: map[string]any{
			"transcript_segments": []core.TranscriptSegment{
				{StartMS: 1000, EndMS: 2000, Text: "こんにちは", Language: "ja"},
				{StartMS: 1000, EndMS: 1500, Text: " hello ", Language: "en-us"},
				{StartMS: 500, EndMS: 900, Text: "   ", Language: "en"},
				{StartMS: 2000, EndMS: 1000, Text: "invalid", Language: "en"},
				{StartMS: 3000, EndMS: 4000, Text: strings.Repeat("x", 50), Language: "bad_lang"},
			},
		},
	}
	if err := module.onTranscriptBridge(ctx); err != nil {
		t.Fatalf("onTranscriptBridge: %v", err)
	}
	got := module.subtitles.languages("live/test")
	if len(got) != 3 || got[0] != "en-US" || got[1] != "ja" || got[2] != "und" {
		t.Fatalf("languages = %v, want [en-US ja und]", got)
	}
	if cues := module.subtitles.snapshotLanguage("live/test", "ja"); len(cues) != 1 || cues[0].Text != "こんにちは" {
		t.Fatalf("ja cues = %+v", cues)
	}
	if cues := module.subtitles.snapshotLanguage("live/test", "en-US"); len(cues) != 1 || cues[0].Text != "hello" {
		t.Fatalf("en-US cues = %+v", cues)
	}
	und := module.subtitles.snapshotLanguage("live/test", "und")
	if len(und) != 1 || len(und[0].Text) != 32 {
		t.Fatalf("und cues = %+v", und)
	}
}

func TestTranscriptBridgeFiltersAndLimits(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		module := newBridgeTestModule(t, config.HLSSubtitleBridgeConfig{}, config.HLSMetadataBridgeConfig{}, nil)
		ctx := &core.EventContext{StreamKey: "live/test", Extra: map[string]any{
			"transcript_segments": []core.TranscriptSegment{{StartMS: 0, EndMS: 1000, Text: "hello"}},
		}}
		if err := module.onTranscriptBridge(ctx); err != nil {
			t.Fatal(err)
		}
		if got := module.subtitles.languages("live/test"); got != nil {
			t.Fatalf("disabled bridge added cues: %v", got)
		}
	})

	t.Run("pattern mismatch", func(t *testing.T) {
		module := newBridgeTestModule(t, config.HLSSubtitleBridgeConfig{Enabled: true, StreamPattern: "live/*"}, config.HLSMetadataBridgeConfig{}, nil)
		ctx := &core.EventContext{StreamKey: "other/test", Extra: map[string]any{
			"transcript_segments": []core.TranscriptSegment{{StartMS: 0, EndMS: 1000, Text: "hello"}},
		}}
		if err := module.onTranscriptBridge(ctx); err != nil {
			t.Fatal(err)
		}
		if got := module.subtitles.languages("other/test"); got != nil {
			t.Fatalf("pattern mismatch added cues: %v", got)
		}
	})

	t.Run("missing payload", func(t *testing.T) {
		module := newBridgeTestModule(t, config.HLSSubtitleBridgeConfig{Enabled: true, StreamPattern: "*"}, config.HLSMetadataBridgeConfig{}, nil)
		for _, extra := range []map[string]any{
			nil,
			{"segments": 3},
			{"transcript_segments": "not-a-slice"},
		} {
			if err := module.onTranscriptBridge(&core.EventContext{StreamKey: "live/test", Extra: extra}); err != nil {
				t.Fatalf("extra %v: %v", extra, err)
			}
		}
		if got := module.subtitles.languages("live/test"); got != nil {
			t.Fatalf("missing payload added cues: %v", got)
		}
		if err := module.onTranscriptBridge(nil); err != nil {
			t.Fatalf("nil context: %v", err)
		}
	})

	t.Run("language limit", func(t *testing.T) {
		module := newBridgeTestModule(t, config.HLSSubtitleBridgeConfig{Enabled: true, StreamPattern: "*"}, config.HLSMetadataBridgeConfig{}, nil)
		module.server.Config().HTTP.Subtitles.MaxLanguages = 1
		ctx := &core.EventContext{StreamKey: "live/test", Extra: map[string]any{
			"transcript_segments": []core.TranscriptSegment{
				{StartMS: 0, EndMS: 1000, Text: "bonjour", Language: "fr"},
				{StartMS: 1000, EndMS: 2000, Text: "hola", Language: "es"},
			},
		}}
		if err := module.onTranscriptBridge(ctx); err != nil {
			t.Fatal(err)
		}
		if got := module.subtitles.languages("live/test"); len(got) != 1 || got[0] != "fr" {
			t.Fatalf("languages at limit = %v, want [fr]", got)
		}
		// Existing languages keep accepting cues at the limit.
		ctx = &core.EventContext{StreamKey: "live/test", Extra: map[string]any{
			"transcript_segments": []core.TranscriptSegment{{StartMS: 2000, EndMS: 3000, Text: "encore", Language: "fr"}},
		}}
		if err := module.onTranscriptBridge(ctx); err != nil {
			t.Fatal(err)
		}
		if cues := module.subtitles.snapshotLanguage("live/test", "fr"); len(cues) != 2 {
			t.Fatalf("fr cues = %+v", cues)
		}
	})
}

func TestTranscriptBridgeRedactsText(t *testing.T) {
	privacy := &bridgePrivacyStub{mappings: [][2]string{{"secret", "[redacted]"}}}
	module := newBridgeTestModule(t, config.HLSSubtitleBridgeConfig{Enabled: true, StreamPattern: "*"}, config.HLSMetadataBridgeConfig{}, privacy)
	ctx := &core.EventContext{StreamKey: "live/test", Extra: map[string]any{
		"transcript_segments": []core.TranscriptSegment{{StartMS: 0, EndMS: 1000, Text: "my secret", Language: "en"}},
	}}
	if err := module.onTranscriptBridge(ctx); err != nil {
		t.Fatal(err)
	}
	cues := module.subtitles.snapshotLanguage("live/test", "en")
	if len(cues) != 1 || cues[0].Text != "my [redacted]" {
		t.Fatalf("redacted cues = %+v", cues)
	}
}

func TestAnalysisBridgePopulatesMetadata(t *testing.T) {
	module := newBridgeTestModule(t,
		config.HLSSubtitleBridgeConfig{},
		config.HLSMetadataBridgeConfig{Enabled: true, StreamPattern: "live/*", EventTypes: []string{"scene", "highlight"}},
		nil,
	)

	var emitted []core.MetadataEvent
	module.server.GetEventBus().Register(core.HookRegistration{
		Event: core.EventMetadata,
		Mode:  core.HookSync,
		Handler: func(ctx *core.EventContext) error {
			if ctx.StreamKey != "live/test" {
				t.Errorf("emitted stream key = %q", ctx.StreamKey)
			}
			events, _ := ctx.Extra[core.MetadataEventsExtraKey].([]core.MetadataEvent)
			emitted = append(emitted, events...)
			return nil
		},
	})

	ctx := &core.EventContext{
		StreamKey: "live/test",
		Extra: map[string]any{
			"events": []core.AnalysisEvent{
				{Type: "scene", StartMS: 1000, EndMS: 2000, Text: "a cat", Confidence: 0.9, Labels: []string{"animal"}, Data: map[string]any{"score": 1.0}},
				{Type: " Scene ", StartMS: 2000, EndMS: 2500},
				{Type: "transcript", StartMS: 0, EndMS: 1000, Text: "skip"},
				{Type: "highlight", StartMS: 500, EndMS: 500 + maxMetadataEventDuration.Milliseconds() + 5000},
				{Type: "highlight", StartMS: -1, EndMS: 100},
				{Type: "highlight", StartMS: 100, EndMS: 50},
			},
		},
	}
	if err := module.onAnalysisBridge(ctx); err != nil {
		t.Fatalf("onAnalysisBridge: %v", err)
	}
	events := module.metadata.snapshot("live/test")
	if len(events) != 4 {
		t.Fatalf("metadata events = %+v, want 4", events)
	}
	if len(emitted) != 4 {
		t.Fatalf("emitted events = %+v, want 4", emitted)
	}
	find := func(value string, timeMS int64) TimedMetadataEvent {
		t.Helper()
		for _, ev := range events {
			if ev.Value == value && ev.TimeMS == timeMS {
				return ev
			}
		}
		t.Fatalf("metadata event %s@%d not found in %+v", value, timeMS, events)
		return TimedMetadataEvent{}
	}

	first := find("scene", 1000)
	if first.SchemeIDURI != "urn:liveforge:analysis" || first.DurationMS != 1000 {
		t.Fatalf("first event = %+v", first)
	}
	var payload map[string]any
	if err := json.Unmarshal(first.Data, &payload); err != nil {
		t.Fatalf("event data is not valid JSON: %v (%s)", err, first.Data)
	}
	if payload["type"] != "scene" || payload["text"] != "a cat" {
		t.Fatalf("payload = %v", payload)
	}
	if conf, ok := payload["confidence"].(float64); !ok || conf < 0.89 || conf > 0.91 {
		t.Fatalf("payload confidence = %v", payload["confidence"])
	}
	labels, ok := payload["labels"].([]any)
	if !ok || len(labels) != 1 || labels[0] != "animal" {
		t.Fatalf("payload labels = %v", payload["labels"])
	}
	data, ok := payload["data"].(map[string]any)
	if !ok || data["score"] != float64(1) {
		t.Fatalf("payload data = %v", payload["data"])
	}

	second := find("scene", 2000)
	if second.DurationMS != 500 {
		t.Fatalf("second event = %+v", second)
	}
	var secondPayload map[string]any
	if err := json.Unmarshal(second.Data, &secondPayload); err != nil {
		t.Fatal(err)
	}
	if secondPayload["type"] != "scene" {
		t.Fatalf("second payload = %v", secondPayload)
	}
	if _, exists := secondPayload["text"]; exists {
		t.Fatalf("empty text must be omitted: %v", secondPayload)
	}

	if clamped := find("highlight", 500); clamped.DurationMS != maxMetadataEventDuration.Milliseconds() {
		t.Fatalf("clamped duration event = %+v", clamped)
	}
	if zero := find("highlight", 100); zero.DurationMS != 0 {
		t.Fatalf("non-positive duration event = %+v", zero)
	}
	foundEmitted := false
	for _, ev := range emitted {
		if ev.Value == "scene" && ev.TimeMS == 1000 {
			foundEmitted = true
			if ev.SchemeIDURI != first.SchemeIDURI || string(ev.Data) != string(first.Data) {
				t.Fatalf("emitted event mismatch: %+v vs %+v", ev, first)
			}
		}
	}
	if !foundEmitted {
		t.Fatalf("emitted scene@1000 missing from %+v", emitted)
	}
}

func TestAnalysisBridgeRedactsAndFitsData(t *testing.T) {
	privacy := &bridgePrivacyStub{mappings: [][2]string{{"secret", "[x]"}}}
	module := newBridgeTestModule(t,
		config.HLSSubtitleBridgeConfig{},
		config.HLSMetadataBridgeConfig{Enabled: true, StreamPattern: "*"},
		privacy,
	)
	module.server.Config().HTTP.Metadata.MaxEventBytes = 160
	if err := module.onAnalysisBridge(&core.EventContext{
		StreamKey: "live/test",
		Extra: map[string]any{
			"events": []core.AnalysisEvent{
				{Type: "highlight", StartMS: 0, EndMS: 1000, Text: "my secret", Labels: []string{"secret-label"},
					Data: map[string]any{"note": "secret note", "nested": []any{"secret"}, "n": 1.0}},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	events := module.metadata.snapshot("live/test")
	if len(events) != 1 {
		t.Fatalf("events = %+v", events)
	}
	if strings.Contains(string(events[0].Data), "secret") {
		t.Fatalf("unredacted text in metadata data: %s", events[0].Data)
	}
	var redacted map[string]any
	if err := json.Unmarshal(events[0].Data, &redacted); err != nil {
		t.Fatalf("redacted data invalid JSON: %v (%s)", err, events[0].Data)
	}
	if redacted["text"] != "my [x]" {
		t.Fatalf("redacted text = %v", redacted["text"])
	}
	if nested, ok := redacted["data"].(map[string]any); ok {
		if nested["note"] != "[x] note" {
			t.Fatalf("redacted nested note = %v", nested["note"])
		}
		if list, ok := nested["nested"].([]any); !ok || len(list) != 1 || list[0] != "[x]" {
			t.Fatalf("redacted nested list = %v", nested["nested"])
		}
	} else {
		t.Fatalf("data field dropped unexpectedly: %v", redacted)
	}

	if err := module.onAnalysisBridge(&core.EventContext{
		StreamKey: "live/test",
		Extra: map[string]any{
			"events": []core.AnalysisEvent{
				{Type: "scene", StartMS: 1000, EndMS: 2000, Text: strings.Repeat("x", 400), Labels: []string{"a"}, Data: map[string]any{"k": "v"}},
				{Type: "scene", StartMS: 2000, EndMS: 3000, Text: "ok", Data: map[string]any{"blob": strings.Repeat("y", 300)}},
				{Type: "scene", StartMS: 3000, EndMS: 4000, Text: "tagged", Labels: []string{"tag"}},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	events = module.metadata.snapshot("live/test")
	if len(events) != 4 {
		t.Fatalf("events after fit = %d, want 4", len(events))
	}
	for _, ev := range events {
		if len(ev.Data) > 160 {
			t.Fatalf("fitted data exceeds 160 bytes (%d): %s", len(ev.Data), ev.Data)
		}
	}
	var shrunk map[string]any
	if err := json.Unmarshal(events[1].Data, &shrunk); err != nil {
		t.Fatalf("shrunk data invalid JSON: %v", err)
	}
	if _, exists := shrunk["data"]; exists {
		t.Fatalf("data field not dropped first: %v", shrunk)
	}
	if _, exists := shrunk["labels"]; exists {
		t.Fatalf("labels field not dropped before shrinking text: %v", shrunk)
	}
	text, _ := shrunk["text"].(string)
	if len(text) == 0 || len(text) >= 400 {
		t.Fatalf("shrunk text length = %d", len(text))
	}
	var droppedData map[string]any
	if err := json.Unmarshal(events[2].Data, &droppedData); err != nil {
		t.Fatal(err)
	}
	if _, exists := droppedData["data"]; exists {
		t.Fatalf("oversized data field retained: %v", droppedData)
	}
	if droppedData["text"] != "ok" {
		t.Fatalf("text lost while dropping data: %v", droppedData)
	}
	var tagged map[string]any
	if err := json.Unmarshal(events[3].Data, &tagged); err != nil {
		t.Fatal(err)
	}
	if labels, ok := tagged["labels"].([]any); !ok || len(labels) != 1 || labels[0] != "tag" {
		t.Fatalf("small event labels = %v", tagged["labels"])
	}
}

func TestAnalysisBridgeFiltersAndErrors(t *testing.T) {
	event := core.AnalysisEvent{Type: "scene", StartMS: 0, EndMS: 1000}
	ctx := func(key string, events ...core.AnalysisEvent) *core.EventContext {
		return &core.EventContext{StreamKey: key, Extra: map[string]any{"events": events}}
	}

	t.Run("disabled", func(t *testing.T) {
		module := newBridgeTestModule(t, config.HLSSubtitleBridgeConfig{}, config.HLSMetadataBridgeConfig{}, nil)
		if err := module.onAnalysisBridge(ctx("live/test", event)); err != nil {
			t.Fatal(err)
		}
		if got := module.metadata.snapshot("live/test"); got != nil {
			t.Fatalf("disabled bridge added events: %+v", got)
		}
	})

	t.Run("pattern mismatch", func(t *testing.T) {
		module := newBridgeTestModule(t, config.HLSSubtitleBridgeConfig{}, config.HLSMetadataBridgeConfig{Enabled: true, StreamPattern: "live/*"}, nil)
		if err := module.onAnalysisBridge(ctx("other/test", event)); err != nil {
			t.Fatal(err)
		}
		if got := module.metadata.snapshot("other/test"); got != nil {
			t.Fatalf("pattern mismatch added events: %+v", got)
		}
	})

	t.Run("empty event types accepts all", func(t *testing.T) {
		module := newBridgeTestModule(t, config.HLSSubtitleBridgeConfig{}, config.HLSMetadataBridgeConfig{Enabled: true, StreamPattern: "*"}, nil)
		if err := module.onAnalysisBridge(ctx("live/test", core.AnalysisEvent{Type: "Anything", StartMS: 0, EndMS: 1000})); err != nil {
			t.Fatal(err)
		}
		if got := module.metadata.snapshot("live/test"); len(got) != 1 || got[0].Value != "anything" {
			t.Fatalf("events = %+v", got)
		}
	})

	t.Run("case-insensitive filter", func(t *testing.T) {
		module := newBridgeTestModule(t, config.HLSSubtitleBridgeConfig{}, config.HLSMetadataBridgeConfig{Enabled: true, StreamPattern: "*", EventTypes: []string{"Scene"}}, nil)
		if err := module.onAnalysisBridge(ctx("live/test", event, core.AnalysisEvent{Type: "motion", StartMS: 0, EndMS: 1000})); err != nil {
			t.Fatal(err)
		}
		if got := module.metadata.snapshot("live/test"); len(got) != 1 || got[0].Value != "scene" {
			t.Fatalf("events = %+v", got)
		}
	})

	t.Run("missing payload", func(t *testing.T) {
		module := newBridgeTestModule(t, config.HLSSubtitleBridgeConfig{}, config.HLSMetadataBridgeConfig{Enabled: true, StreamPattern: "*"}, nil)
		if err := module.onAnalysisBridge(&core.EventContext{StreamKey: "live/test"}); err != nil {
			t.Fatal(err)
		}
		if err := module.onAnalysisBridge(&core.EventContext{StreamKey: "live/test", Extra: map[string]any{"events": "nope"}}); err != nil {
			t.Fatal(err)
		}
		if err := module.onAnalysisBridge(nil); err != nil {
			t.Fatal(err)
		}
		if got := module.metadata.snapshot("live/test"); got != nil {
			t.Fatalf("missing payload added events: %+v", got)
		}
	})

	t.Run("blank type skipped", func(t *testing.T) {
		module := newBridgeTestModule(t, config.HLSSubtitleBridgeConfig{}, config.HLSMetadataBridgeConfig{Enabled: true, StreamPattern: "*"}, nil)
		if err := module.onAnalysisBridge(ctx("live/test", core.AnalysisEvent{Type: "  ", StartMS: 0, EndMS: 1000})); err != nil {
			t.Fatal(err)
		}
		if got := module.metadata.snapshot("live/test"); got != nil {
			t.Fatalf("blank type added events: %+v", got)
		}
	})
}

func TestAnalysisBridgeLongTypeAndValue(t *testing.T) {
	module := newBridgeTestModule(t, config.HLSSubtitleBridgeConfig{}, config.HLSMetadataBridgeConfig{Enabled: true, StreamPattern: "*"}, nil)
	longType := strings.Repeat("A", 400)
	if err := module.onAnalysisBridge(&core.EventContext{
		StreamKey: "live/test",
		Extra: map[string]any{
			"events": []core.AnalysisEvent{{Type: longType, StartMS: 10, EndMS: 20}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	events := module.metadata.snapshot("live/test")
	if len(events) != 1 {
		t.Fatalf("events = %+v", events)
	}
	if len(events[0].Value) == 0 || len(events[0].Value) > maxMetadataValueBytes {
		t.Fatalf("value length = %d, want 1..%d", len(events[0].Value), maxMetadataValueBytes)
	}
	if !strings.HasPrefix(strings.ToLower(events[0].Value), "aaa") {
		t.Fatalf("value = %q", events[0].Value)
	}
	if got := events[0].TimeMS; got != 10 {
		t.Fatalf("time = %d", got)
	}
	if got := events[0].DurationMS; got != 10 {
		t.Fatalf("duration = %d", got)
	}
	_ = time.Now
}

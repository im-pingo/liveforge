package httpstream

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/im-pingo/liveforge/pkg/muxer/fmp4"
)

func TestValidateTimedMetadataEvents(t *testing.T) {
	cfg := config.HLSMetadataConfig{Enabled: true, MaxEvents: 8, MaxEventBytes: 16, MaxEventsPerRequest: 2}

	valid, err := validateTimedMetadataEvents([]TimedMetadataEvent{
		{TimeMS: 500, DurationMS: 100, Data: json.RawMessage(`{"a":1}`)},
		{TimeMS: 100, SchemeIDURI: "urn:test", Value: "v"},
	}, cfg)
	if err != nil {
		t.Fatalf("valid events rejected: %v", err)
	}
	if valid[0].SchemeIDURI != defaultEmsgScheme {
		t.Errorf("default scheme = %q, want %q", valid[0].SchemeIDURI, defaultEmsgScheme)
	}

	tests := []struct {
		name   string
		events []TimedMetadataEvent
	}{
		{"empty", nil},
		{"too many", []TimedMetadataEvent{{TimeMS: 1}, {TimeMS: 2}, {TimeMS: 3}}},
		{"negative time", []TimedMetadataEvent{{TimeMS: -1}}},
		{"negative duration", []TimedMetadataEvent{{TimeMS: 1, DurationMS: -1}}},
		{"duration too long", []TimedMetadataEvent{{TimeMS: 1, DurationMS: maxMetadataEventDuration.Milliseconds() + 1}}},
		{"scheme too long", []TimedMetadataEvent{{TimeMS: 1, SchemeIDURI: strings.Repeat("a", maxMetadataSchemeBytes+1)}}},
		{"scheme NUL", []TimedMetadataEvent{{TimeMS: 1, SchemeIDURI: "urn:\x00bad"}}},
		{"value too long", []TimedMetadataEvent{{TimeMS: 1, Value: strings.Repeat("v", maxMetadataValueBytes+1)}}},
		{"value NUL", []TimedMetadataEvent{{TimeMS: 1, Value: "bad\x00value"}}},
		{"data too large", []TimedMetadataEvent{{TimeMS: 1, Data: json.RawMessage(`"` + strings.Repeat("x", 32) + `"`)}}},
		{"invalid data", []TimedMetadataEvent{{TimeMS: 1, Data: json.RawMessage(`{invalid`)}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := validateTimedMetadataEvents(tc.events, cfg); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestMetadataRegistryAddBetweenAndClear(t *testing.T) {
	registry := newMetadataRegistry()
	now := time.Now()

	_, total := registry.add("live/test", []TimedMetadataEvent{
		{TimeMS: 200, SchemeIDURI: "urn:test"},
		{TimeMS: 100, SchemeIDURI: "urn:test"},
	}, 8, now)
	if total != 2 {
		t.Fatalf("total = %d, want 2", total)
	}
	snapshot := registry.snapshot("live/test")
	if len(snapshot) != 2 || snapshot[0].TimeMS != 100 || snapshot[1].TimeMS != 200 {
		t.Fatalf("snapshot not sorted: %+v", snapshot)
	}
	if snapshot[0].ID == 0 || snapshot[1].ID == 0 || snapshot[0].ID == snapshot[1].ID {
		t.Fatalf("auto ids not assigned: %+v", snapshot)
	}

	events := registry.eventsBetween("live/test", 100, 200)
	if len(events) != 1 || events[0].TimeMS != 100 {
		t.Fatalf("eventsBetween = %+v, want only the 100ms event", events)
	}
	if got := registry.eventsBetween("live/test", 200, 300); len(got) != 1 || got[0].TimeMS != 200 {
		t.Fatalf("eventsBetween upper bound is not exclusive at the start: %+v", got)
	}
	if got := registry.eventsBetween("live/test", 300, 400); len(got) != 0 {
		t.Fatalf("eventsBetween outside window = %+v", got)
	}

	registry.clear("live/test")
	if got := registry.snapshot("live/test"); len(got) != 0 {
		t.Fatalf("snapshot after clear = %+v", got)
	}
}

func TestMetadataRegistryPrunesExpired(t *testing.T) {
	registry := newMetadataRegistry()
	registry.add("live/test", []TimedMetadataEvent{{TimeMS: 10}}, 8, time.Now())

	track := registry.lookup("live/test")
	track.mu.Lock()
	track.events[0].addedAt = time.Now().Add(-2 * metadataEventTTL)
	track.mu.Unlock()

	if got := registry.eventsBetween("live/test", 0, 20); len(got) != 0 {
		t.Fatalf("expired events returned: %+v", got)
	}
	if got := registry.snapshot("live/test"); len(got) != 0 {
		t.Fatalf("expired events in snapshot: %+v", got)
	}
}

func TestMetadataHandlerLifecycle(t *testing.T) {
	module := newMetadataTestModule(t, config.HLSMetadataConfig{
		Enabled: true, MaxEvents: 8, MaxEventBytes: 64, MaxEventsPerRequest: 2,
	})

	post := func(body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/metadata/live/test", strings.NewReader(body))
		request.SetPathValue("stream_key", "live/test")
		recorder := httptest.NewRecorder()
		module.handleMetadataIngest(recorder, request)
		return recorder
	}

	recorder := post(`{"events":[{"time_ms":1000,"duration_ms":500,"value":"detection","data":{"label":"person"}}]}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("ingest status = %d, body = %s", recorder.Code, recorder.Body.String())
	}

	var emitted []core.MetadataEvent
	module.server.GetEventBus().Register(core.HookRegistration{
		Event: core.EventMetadata,
		Mode:  core.HookSync,
		Handler: func(ctx *core.EventContext) error {
			if ctx.StreamKey != "live/test" {
				t.Errorf("event stream key = %q", ctx.StreamKey)
			}
			events, ok := ctx.Extra[core.MetadataEventsExtraKey].([]core.MetadataEvent)
			if !ok {
				t.Errorf("missing metadata events in Extra")
				return nil
			}
			emitted = append(emitted, events...)
			return nil
		},
	})
	recorder = post(`{"events":[{"time_ms":1500,"data":{"label":"car"}}]}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("second ingest status = %d", recorder.Code)
	}
	if len(emitted) != 1 || emitted[0].TimeMS != 1500 || emitted[0].ID == 0 {
		t.Fatalf("emitted events = %+v", emitted)
	}
	if string(emitted[0].Data) != `{"label":"car"}` {
		t.Fatalf("emitted data = %s", emitted[0].Data)
	}

	list := httptest.NewRecorder()
	listRequest := httptest.NewRequest(http.MethodGet, "/api/v1/metadata/live/test", nil)
	listRequest.SetPathValue("stream_key", "live/test")
	module.handleMetadataList(list, listRequest)
	if list.Code != http.StatusOK {
		t.Fatalf("list status = %d", list.Code)
	}
	if !strings.Contains(list.Body.String(), `"time_ms":1000`) || !strings.Contains(list.Body.String(), `"label":"person"`) {
		t.Fatalf("list body = %s", list.Body.String())
	}

	if recorder := post(`{"events":[{"time_ms":-1}]}`); recorder.Code != http.StatusBadRequest {
		t.Fatalf("negative time status = %d, want 400", recorder.Code)
	}

	clear := httptest.NewRecorder()
	clearRequest := httptest.NewRequest(http.MethodDelete, "/api/v1/metadata/live/test", nil)
	clearRequest.SetPathValue("stream_key", "live/test")
	module.handleMetadataClear(clear, clearRequest)
	if clear.Code != http.StatusOK {
		t.Fatalf("clear status = %d", clear.Code)
	}

	missing := httptest.NewRecorder()
	missingRequest := httptest.NewRequest(http.MethodPost, "/api/v1/metadata/live/missing", strings.NewReader(`{"events":[{"time_ms":1}]}`))
	missingRequest.SetPathValue("stream_key", "live/missing")
	module.handleMetadataIngest(missing, missingRequest)
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing stream status = %d, want 404", missing.Code)
	}
}

func TestMetadataHandlerDisabledAndNotPublishing(t *testing.T) {
	module := newMetadataTestModule(t, config.HLSMetadataConfig{})

	request := httptest.NewRequest(http.MethodPost, "/api/v1/metadata/live/test", strings.NewReader(`{"events":[{"time_ms":1}]}`))
	request.SetPathValue("stream_key", "live/test")
	recorder := httptest.NewRecorder()
	module.handleMetadataIngest(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("disabled status = %d, want 503", recorder.Code)
	}

	module = newMetadataTestModule(t, config.HLSMetadataConfig{Enabled: true})
	if _, err := module.server.StreamHub().GetOrCreate("live/idle"); err != nil {
		t.Fatal(err)
	}
	request = httptest.NewRequest(http.MethodPost, "/api/v1/metadata/live/idle", strings.NewReader(`{"events":[{"time_ms":1}]}`))
	request.SetPathValue("stream_key", "live/idle")
	recorder = httptest.NewRecorder()
	module.handleMetadataIngest(recorder, request)
	if recorder.Code != http.StatusConflict {
		t.Fatalf("idle stream status = %d, want 409", recorder.Code)
	}
}

func TestLLHLSFMP4PartCarriesEmsg(t *testing.T) {
	stream := newMuxerWorkerStream(t, 0)
	var parts []*LLHLSPart
	seg := NewLLHLSSegmenter(0.2, 1.0, "fmp4", LLHLSSegmenterCallbacks{
		OnPart: func(part *LLHLSPart) { parts = append(parts, part) },
	})
	seg.initMuxer(stream)
	seg.timedEvents = func(startMS, endMS int64) []fmp4.Emsg {
		return []fmp4.Emsg{{SchemeIDURI: "urn:test", TimeMS: startMS, DurationMS: 50}}
	}

	keyframe := avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 0, 0,
		[]byte{0, 0, 0, 2, 0x65, 0x01})
	seg.processFrame(keyframe)
	seg.processFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe, 100, 100,
		[]byte{0, 0, 0, 2, 0x41, 0x02}))
	seg.processFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe, 250, 250,
		[]byte{0, 0, 0, 2, 0x41, 0x03}))

	if len(parts) != 1 {
		t.Fatalf("parts = %d, want 1", len(parts))
	}
	if len(parts[0].Data) < 8 || string(parts[0].Data[4:8]) != "emsg" {
		t.Fatalf("part does not start with emsg: %q", parts[0].Data[:8])
	}
}

func TestRebaseEventTimes(t *testing.T) {
	events := []fmp4.Emsg{{TimeMS: 500}, {TimeMS: 1500}}
	out := rebaseEventTimes(events, 1000)
	if len(out) != 1 || out[0].TimeMS != 500 {
		t.Fatalf("rebased events = %+v", out)
	}
	if got := rebaseEventTimes(events, 0); len(got) != 2 {
		t.Fatalf("zero base changed events: %+v", got)
	}
}

func newMetadataTestModule(t *testing.T, cfg config.HLSMetadataConfig) *Module {
	t.Helper()
	serverCfg := &config.Config{}
	serverCfg.HTTP.Metadata = cfg
	server := core.NewServer(serverCfg)
	stream, err := server.StreamHub().GetOrCreate("live/test")
	if err != nil {
		t.Fatal(err)
	}
	publisher := &mediaPublisher{info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264}}
	if err := stream.SetPublisher(publisher); err != nil {
		t.Fatal(err)
	}
	module := NewModule()
	module.server = server
	return module
}

package aigc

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
)

func aigcTestModule(t *testing.T, mutate func(*config.AIGCConfig)) (*Module, *core.Server, *core.Stream) {
	t.Helper()
	cfg := config.Defaults()
	cfg.AIGC.Enabled = true
	cfg.AIGC.StreamPattern = "*"
	cfg.AIGC.ImplicitSEI = true
	cfg.AIGC.SEIInterval = time.Second
	cfg.AIGC.PublishParams = true
	if mutate != nil {
		mutate(&cfg.AIGC)
	}
	server := core.NewServer(cfg)
	m := NewModule()
	if err := m.Init(server); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	stream, err := server.StreamHub().GetOrCreate("live/a")
	if err != nil {
		t.Fatalf("GetOrCreate: %v", err)
	}
	return m, server, stream
}

func TestParsePublishParams(t *testing.T) {
	cases := []struct {
		name   string
		params map[string]string
		want   bool
		meta   core.AIGCMetadata
	}{
		{name: "nil params", params: nil, want: false},
		{name: "unrelated", params: map[string]string{"token": "x"}, want: false},
		{name: "flag only", params: map[string]string{"aigc": "1"}, want: true, meta: core.AIGCMetadata{}},
		{
			name: "flag and fields",
			params: map[string]string{
				"aigc": "true", "aigc_label": "AI生成", "aigc_generator": "model-x",
				"aigc_provider": "acme", "aigc_content_id": "c-1",
			},
			want: true,
			meta: core.AIGCMetadata{Label: "AI生成", Generator: "model-x", Provider: "acme", ContentID: "c-1"},
		},
		{
			name:   "case insensitive keys",
			params: map[string]string{"AIGC": "on", "AIGC_Generator": "g"},
			want:   true,
			meta:   core.AIGCMetadata{Generator: "g"},
		},
		{name: "falsy flag suppresses fields", params: map[string]string{"aigc": "0", "aigc_generator": "g"}, want: false},
		{name: "empty flag suppresses fields", params: map[string]string{"aigc": "", "aigc_generator": "g"}, want: false},
		{name: "fields without flag", params: map[string]string{"aigc_provider": "acme"}, want: true, meta: core.AIGCMetadata{Provider: "acme"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			meta, ok := parsePublishParams(tc.params)
			if ok != tc.want {
				t.Fatalf("ok = %v, want %v (meta=%+v)", ok, tc.want, meta)
			}
			if ok && *meta != tc.meta {
				t.Fatalf("meta = %+v, want %+v", *meta, tc.meta)
			}
		})
	}
}

func TestPublishHookDeclaresAndStopClears(t *testing.T) {
	m, _, stream := aigcTestModule(t, nil)
	err := m.onPublish(&core.EventContext{
		StreamKey: "live/a",
		Params: map[string]string{
			"aigc": "1", "aigc_generator": "model-x", "aigc_provider": "acme", "aigc_content_id": "c-1",
		},
	})
	if err != nil {
		t.Fatalf("onPublish: %v", err)
	}
	state := stream.AIGCState()
	if state == nil || state.Declared == nil {
		t.Fatalf("state after publish = %+v, want declaration", state)
	}
	if state.DeclaredBy != core.AIGCDeclaredByPublish || state.Declared.Label != core.AIGCDefaultLabel {
		t.Fatalf("unexpected declaration: %+v", state)
	}
	if state.Declared.Generator != "model-x" || state.Declared.Provider != "acme" || state.Declared.ContentID != "c-1" {
		t.Fatalf("unexpected fields: %+v", state.Declared)
	}

	// A publish parameter declaration drives SEI injection on the next keyframe.
	if !stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 0, 0, []byte{0, 0, 0, 2, 0x65, 0x88})) {
		t.Fatal("keyframe rejected")
	}
	if got := stream.AIGCState().Injected; got != 1 {
		t.Fatalf("injected = %d, want 1", got)
	}

	if err := m.onPublishStop(&core.EventContext{StreamKey: "live/a"}); err != nil {
		t.Fatalf("onPublishStop: %v", err)
	}
	if got := stream.AIGCState(); got != nil {
		t.Fatalf("state after publish stop = %+v, want nil", got)
	}
}

func TestPublishHookRespectsPatternAndPublishParamsFlag(t *testing.T) {
	m, _, stream := aigcTestModule(t, func(cfg *config.AIGCConfig) {
		cfg.StreamPattern = "live/allowed/*"
	})
	err := m.onPublish(&core.EventContext{StreamKey: "live/other/a", Params: map[string]string{"aigc": "1"}})
	if err != nil {
		t.Fatal(err)
	}
	if stream.AIGCState() != nil {
		t.Fatalf("pattern mismatch still declared: %+v", stream.AIGCState())
	}
	m2, _, stream2 := aigcTestModule(t, func(cfg *config.AIGCConfig) {
		cfg.PublishParams = false
	})
	err = m2.onPublish(&core.EventContext{StreamKey: "live/a", Params: map[string]string{"aigc": "1"}})
	if err != nil {
		t.Fatal(err)
	}
	if stream2.AIGCState() != nil {
		t.Fatalf("publish_params=false still declared: %+v", stream2.AIGCState())
	}
}

func TestAIGCDeclarationAPI(t *testing.T) {
	m, server, stream := aigcTestModule(t, nil)

	handlers := server.APIHandlers()
	for _, pattern := range []string{
		"GET /api/v1/aigc/status",
		"GET /api/v1/aigc/streams",
		"GET /api/v1/aigc/streams/{stream_key...}",
		"PUT /api/v1/aigc/streams/{stream_key...}",
		"DELETE /api/v1/aigc/streams/{stream_key...}",
	} {
		if _, ok := handlers[pattern]; !ok {
			t.Fatalf("missing API route %q", pattern)
		}
	}

	call := func(method, key, body string, handler http.HandlerFunc) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/aigc/streams/"+key, strings.NewReader(body))
		req.SetPathValue("stream_key", key)
		w := httptest.NewRecorder()
		handler(w, req)
		return w
	}

	w := call(http.MethodPut, "live/a", `{"generator":"model-x","provider":"acme","content_id":"c-1"}`, m.handlePutStream)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT status = %d body %s", w.Code, w.Body.String())
	}
	var resp StreamAIGC
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode PUT response: %v", err)
	}
	if resp.StreamKey != "live/a" || resp.AIGC == nil || resp.AIGC.Declared == nil {
		t.Fatalf("PUT response = %+v", resp)
	}
	if resp.AIGC.DeclaredBy != core.AIGCDeclaredByAPI || resp.AIGC.Declared.Label != core.AIGCDefaultLabel {
		t.Fatalf("PUT declaration = %+v", resp.AIGC)
	}
	if got := stream.AIGCState(); got == nil || got.Declared == nil || got.Declared.Generator != "model-x" {
		t.Fatalf("stream state = %+v", got)
	}

	if w = call(http.MethodPut, "live/a", `{"generator":"x","unknown":1}`, m.handlePutStream); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown field status = %d, want 400", w.Code)
	}
	if w = call(http.MethodPut, "live/a", `{`, m.handlePutStream); w.Code != http.StatusBadRequest {
		t.Fatalf("malformed body status = %d, want 400", w.Code)
	}
	if w = call(http.MethodPut, "live/missing", `{"generator":"x"}`, m.handlePutStream); w.Code != http.StatusNotFound {
		t.Fatalf("missing stream status = %d, want 404", w.Code)
	}
	if w = call(http.MethodPut, "", `{}`, m.handlePutStream); w.Code != http.StatusBadRequest {
		t.Fatalf("empty stream key status = %d, want 400", w.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/aigc/streams/live/a", nil)
	req.SetPathValue("stream_key", "live/a")
	w = httptest.NewRecorder()
	m.handleGetStream(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"generator":"model-x"`) {
		t.Fatalf("GET status = %d body %s", w.Code, w.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/aigc/status", nil)
	w = httptest.NewRecorder()
	m.handleStatus(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status endpoint code = %d", w.Code)
	}
	var st Status
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if !st.Enabled || st.DeclaredStreams != 1 || len(st.Streams) != 1 || st.Streams[0].StreamKey != "live/a" {
		t.Fatalf("status = %+v", st)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/aigc/streams", nil)
	w = httptest.NewRecorder()
	m.handleListStreams(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"live/a"`) {
		t.Fatalf("list status = %d body %s", w.Code, w.Body.String())
	}

	w = call(http.MethodDelete, "live/a", "", m.handleDeleteStream)
	if w.Code != http.StatusOK {
		t.Fatalf("DELETE status = %d body %s", w.Code, w.Body.String())
	}
	if got := stream.AIGCState(); got != nil {
		t.Fatalf("state after DELETE = %+v, want nil", got)
	}
}

func TestAIGCDeclarationWithoutImplicitSEI(t *testing.T) {
	m, _, stream := aigcTestModule(t, func(cfg *config.AIGCConfig) {
		cfg.ImplicitSEI = false
	})
	req := httptest.NewRequest(http.MethodPut, "/api/v1/aigc/streams/live/a", strings.NewReader(`{"generator":"model-x"}`))
	req.SetPathValue("stream_key", "live/a")
	w := httptest.NewRecorder()
	m.handlePutStream(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT status = %d body %s", w.Code, w.Body.String())
	}
	state := stream.AIGCState()
	if state == nil || state.Declared == nil {
		t.Fatalf("state = %+v, want visible declaration", state)
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 0, 0, []byte{0, 0, 0, 2, 0x65, 0x88}))
	if got := stream.AIGCState(); got.Injected != 0 {
		t.Fatalf("injected = %d with implicit_sei=false, want 0", got.Injected)
	}
}

func TestAIGCReloadUpdatesConfig(t *testing.T) {
	m, server, _ := aigcTestModule(t, nil)
	cfg := *server.Config()
	cfg.AIGC.StreamPattern = "live/other/*"
	server.UpdateConfig(&cfg)
	if err := m.OnReload(server); err != nil {
		t.Fatalf("OnReload: %v", err)
	}
	if got := m.activeConfig().StreamPattern; got != "live/other/*" {
		t.Fatalf("pattern after reload = %q", got)
	}
}

func TestMatchStreamPatternAIGC(t *testing.T) {
	if !matchStreamPattern("", "live/a") || !matchStreamPattern("*", "live/a") {
		t.Fatal("wildcard pattern should match")
	}
	if matchStreamPattern("live/b*", "live/a") {
		t.Fatal("non-matching pattern matched")
	}
	if !matchStreamPattern("live/*", "live/a") {
		t.Fatal("matching pattern did not match")
	}
}

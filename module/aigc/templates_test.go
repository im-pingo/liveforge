package aigc

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/im-pingo/liveforge/pkg/sei"
)

func TestAIGCTemplatesPreset(t *testing.T) {
	list := Templates()
	if len(list) == 0 {
		t.Fatal("no AIGC templates")
	}
	var eu *Template
	for i := range list {
		tpl := list[i]
		if tpl.ID == "" || tpl.Regulation == "" || tpl.Description == "" || tpl.Label == "" || tpl.Disclosure == "" {
			t.Fatalf("template has empty field: %+v", tpl)
		}
		if tpl.ID == TemplateEUAIActArt50 {
			eu = &list[i]
		}
	}
	if eu == nil {
		t.Fatalf("missing %q preset", TemplateEUAIActArt50)
	}
	if !strings.Contains(strings.ToLower(eu.Regulation), "ai act") {
		t.Fatalf("regulation = %q", eu.Regulation)
	}
	if !strings.Contains(strings.ToLower(eu.Description), "not a compliance") {
		t.Fatalf("description should not promise compliance: %q", eu.Description)
	}

	// Templates returns a copy callers cannot use to mutate the presets.
	list[0].Label = "mutated"
	if Templates()[0].Label == "mutated" {
		t.Fatal("Templates returned the backing slice")
	}

	if tpl, ok := FindTemplate("  EU-AI-ACT-ART50 "); !ok || tpl.ID != TemplateEUAIActArt50 {
		t.Fatalf("FindTemplate case-insensitive = %+v, %v", tpl, ok)
	}
	if _, ok := FindTemplate("nope"); ok {
		t.Fatal("unknown template found")
	}
}

func TestApplyTemplateFillsOnlyEmptyFields(t *testing.T) {
	eu, _ := FindTemplate(TemplateEUAIActArt50)

	meta := core.AIGCMetadata{Template: " EU-AI-ACT-ART50 "}
	if !ApplyTemplate(&meta) {
		t.Fatal("ApplyTemplate returned false for known preset")
	}
	if meta.Template != TemplateEUAIActArt50 || meta.Label != eu.Label || meta.Disclosure != eu.Disclosure {
		t.Fatalf("meta after template = %+v", meta)
	}

	custom := core.AIGCMetadata{Template: TemplateEUAIActArt50, Label: "Custom", Disclosure: "My text"}
	if !ApplyTemplate(&custom) {
		t.Fatal("ApplyTemplate returned false for known preset")
	}
	if custom.Label != "Custom" || custom.Disclosure != "My text" {
		t.Fatalf("explicit fields overwritten: %+v", custom)
	}

	unknown := core.AIGCMetadata{Template: "unknown-preset", Label: "x"}
	if ApplyTemplate(&unknown) {
		t.Fatal("ApplyTemplate accepted unknown template")
	}
	if unknown.Template != "unknown-preset" || unknown.Label != "x" {
		t.Fatalf("unknown template mutated meta: %+v", unknown)
	}
}

func TestAIGCTemplatesAPI(t *testing.T) {
	m, server, _ := aigcTestModule(t, nil)
	if _, ok := server.APIHandlers()["GET /api/v1/aigc/templates"]; !ok {
		t.Fatal("missing templates route")
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/aigc/templates", nil)
	w := httptest.NewRecorder()
	m.handleTemplates(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("templates status = %d body %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	var body struct {
		Templates []Template `json:"templates"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode templates: %v", err)
	}
	found := false
	for _, tpl := range body.Templates {
		if tpl.ID == TemplateEUAIActArt50 {
			found = true
		}
	}
	if !found {
		t.Fatalf("templates response missing %q: %s", TemplateEUAIActArt50, w.Body.String())
	}
}

func TestAIGCDeclarationAPITemplateAndFormat(t *testing.T) {
	m, _, stream := aigcTestModule(t, func(cfg *config.AIGCConfig) {
		cfg.Format = config.AIGCFormatGB45438
	})
	put := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPut, "/api/v1/aigc/streams/live/a", strings.NewReader(body))
		req.SetPathValue("stream_key", "live/a")
		w := httptest.NewRecorder()
		m.handlePutStream(w, req)
		return w
	}

	w := put(`{"template":"unknown-preset"}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "unknown AIGC template") {
		t.Fatalf("unknown template status = %d body %s", w.Code, w.Body.String())
	}

	w = put(`{"template":"EU-AI-ACT-ART50","gb45438":{"ContentProducer":"Acme Studio","ReservedCode1":"r1","ContentPropagator":"Acme Live","PropagateID":"live-7","ReservedCode2":"r2"}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT status = %d body %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"format":"gb45438"`) || !strings.Contains(w.Body.String(), `"template":"eu-ai-act-art50"`) {
		t.Fatalf("PUT response missing template/format: %s", w.Body.String())
	}
	state := stream.AIGCState()
	if state == nil || state.Declared == nil || state.Format != core.AIGCFormatGB45438 {
		t.Fatalf("state = %+v", state)
	}
	if state.Declared.Template != TemplateEUAIActArt50 || state.Declared.Label != "AI-generated" {
		t.Fatalf("declared = %+v", state.Declared)
	}
	if state.Declared.Disclosure != "This content has been artificially generated or manipulated." {
		t.Fatalf("disclosure = %q", state.Declared.Disclosure)
	}
	doc := state.GB45438Document()
	wantDoc := core.AIGCGB45438Metadata{
		Label:             "AI-generated",
		ContentProducer:   "Acme Studio",
		ReservedCode1:     "r1",
		ContentPropagator: "Acme Live",
		PropagateID:       "live-7",
		ReservedCode2:     "r2",
	}
	if doc == nil || doc.AIGC != wantDoc {
		t.Fatalf("GB45438Document = %+v, want %+v", doc, wantDoc)
	}

	// The declaration drives gb45438 SEI injection at the configured format.
	if !stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 0, 0, []byte{0, 0, 0, 2, 0x65, 0x88})) {
		t.Fatal("keyframe rejected")
	}
	if got := stream.AIGCState().Injected; got != 1 {
		t.Fatalf("injected = %d, want 1", got)
	}

	// Explicit label and disclosure win over the template defaults.
	w = put(`{"template":"eu-ai-act-art50","label":"Custom","disclosure":"My disclosure"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT status = %d body %s", w.Code, w.Body.String())
	}
	state = stream.AIGCState()
	if state.Declared.Label != "Custom" || state.Declared.Disclosure != "My disclosure" {
		t.Fatalf("declared = %+v", state.Declared)
	}

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/aigc/streams/live/a", nil)
	req.SetPathValue("stream_key", "live/a")
	w = httptest.NewRecorder()
	m.handleDeleteStream(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("DELETE status = %d body %s", w.Code, w.Body.String())
	}
	if got := stream.AIGCState(); got != nil {
		t.Fatalf("state after DELETE = %+v, want nil", got)
	}
}

func TestParsePublishParamsTemplateAndGB45438(t *testing.T) {
	meta, ok := parsePublishParams(map[string]string{
		"AIGC_Template":           " EU-AI-ACT-ART50 ",
		"aigc_disclosure":         "Custom disclosure",
		"aigc_content_producer":   "Acme Studio",
		"aigc_produce_id":         "p-1",
		"aigc_reserved_code1":     "r1",
		"aigc_content_propagator": "Acme Live",
		"aigc_propagate_id":       "live-7",
		"aigc_reserved_code2":     "r2",
	})
	if !ok {
		t.Fatal("parsePublishParams returned false")
	}
	want := core.AIGCMetadata{
		Label:      "AI-generated",
		Template:   TemplateEUAIActArt50,
		Disclosure: "Custom disclosure",
		GB45438: core.AIGCGB45438Override{
			ContentProducer:   "Acme Studio",
			ProduceID:         "p-1",
			ReservedCode1:     "r1",
			ContentPropagator: "Acme Live",
			PropagateID:       "live-7",
			ReservedCode2:     "r2",
		},
	}
	if *meta != want {
		t.Fatalf("meta = %+v, want %+v", *meta, want)
	}

	// New fields alone form a declaration.
	meta, ok = parsePublishParams(map[string]string{"aigc_disclosure": "AI generated"})
	if !ok || meta.Disclosure != "AI generated" {
		t.Fatalf("disclosure-only params = %+v, %v", meta, ok)
	}
	meta, ok = parsePublishParams(map[string]string{"aigc_content_producer": "Acme"})
	if !ok || meta.GB45438.ContentProducer != "Acme" {
		t.Fatalf("producer-only params = %+v, %v", meta, ok)
	}

	// An unknown template is ignored; the rest of the declaration applies.
	meta, ok = parsePublishParams(map[string]string{"aigc_template": "nope", "aigc_generator": "g"})
	if !ok || meta.Template != "" || meta.Generator != "g" {
		t.Fatalf("unknown template params = %+v, %v", meta, ok)
	}
	if meta, ok = parsePublishParams(map[string]string{"aigc_template": "nope"}); ok {
		t.Fatalf("unknown template alone declared: %+v", meta)
	}

	// The template fills the label when no explicit label is set.
	meta, ok = parsePublishParams(map[string]string{"aigc_template": TemplateEUAIActArt50})
	if !ok || meta.Label != "AI-generated" || meta.Disclosure == "" {
		t.Fatalf("template-only params = %+v, %v", meta, ok)
	}
}

func TestPublishHookUsesConfiguredFormat(t *testing.T) {
	m, _, stream := aigcTestModule(t, func(cfg *config.AIGCConfig) {
		cfg.Format = config.AIGCFormatGB45438
	})
	err := m.onPublish(&core.EventContext{
		StreamKey: "live/a",
		Params:    map[string]string{"aigc": "1", "aigc_template": TemplateEUAIActArt50},
	})
	if err != nil {
		t.Fatalf("onPublish: %v", err)
	}
	state := stream.AIGCState()
	if state == nil || state.Declared == nil || state.Format != core.AIGCFormatGB45438 {
		t.Fatalf("state = %+v", state)
	}
	if state.Declared.Template != TemplateEUAIActArt50 || state.Declared.Disclosure == "" {
		t.Fatalf("declared = %+v", state.Declared)
	}
	doc := state.GB45438Document()
	if doc == nil || doc.AIGC.Label != "AI-generated" {
		t.Fatalf("GB45438Document = %+v", doc)
	}
}

func TestAIGCStatusFormatAndC2PA(t *testing.T) {
	m, _, stream := aigcTestModule(t, func(cfg *config.AIGCConfig) {
		cfg.Format = config.AIGCFormatGB45438
	})
	st := m.status()
	if st.Format != config.AIGCFormatGB45438 {
		t.Fatalf("status format = %q", st.Format)
	}
	if st.C2PAStreams != 0 {
		t.Fatalf("c2pa streams = %d, want 0", st.C2PAStreams)
	}

	payload := sei.AppendUserDataSEI([]byte{0, 0, 0, 2, 0x65, 0x88}, false, core.C2PASEIUUID, []byte("jumb"))
	if !stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 0, 0, payload)) {
		t.Fatal("keyframe rejected")
	}
	st = m.status()
	if st.InboundStreams != 0 || st.C2PAStreams != 1 || len(st.Streams) != 1 || !st.Streams[0].AIGC.InboundC2PA {
		t.Fatalf("status after C2PA = %+v", st)
	}
}

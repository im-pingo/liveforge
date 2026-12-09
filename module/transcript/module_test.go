package transcript

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func newTestModule(cfg config.TranscriptConfig) *Module {
	m := NewModule()
	m.cfg.Store(&cfg)
	m.store = newStore()
	return m
}

func analysisContext(streamKey string, events ...core.AnalysisEvent) *core.EventContext {
	return &core.EventContext{
		StreamKey: streamKey,
		Extra:     map[string]any{"events": events},
	}
}

func TestModuleAnalysisIngest(t *testing.T) {
	cfg := testConfig()
	m := newTestModule(cfg)
	ctx := analysisContext("live/test",
		core.AnalysisEvent{
			Type: "transcript", Text: " hello ", StartMS: 0, EndMS: 1000, Confidence: 0.9,
			Data: map[string]any{"language": "en", "speaker": "speaker-1", "segment_id": "asr-1"},
		},
		core.AnalysisEvent{Type: "transcript", Text: "partial", StartMS: 1000, EndMS: 2000, Data: map[string]any{"final": false}},
		core.AnalysisEvent{Type: "object", Text: "person", StartMS: 1000, EndMS: 2000},
		core.AnalysisEvent{Type: "transcript", Text: "bad times", StartMS: 2000, EndMS: 2000},
		core.AnalysisEvent{Type: "transcript", Text: "   ", StartMS: 2000, EndMS: 3000},
	)
	if err := m.onAnalysisResult(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.accepted.Load(); got != 1 {
		t.Fatalf("accepted = %d", got)
	}
	if got := m.dropped.Load(); got != 2 {
		t.Fatalf("dropped = %d", got)
	}
	result := m.store.query("live/test", 0, 0, "", 10, cfg.Retention)
	if len(result.Segments) != 1 {
		t.Fatalf("segments = %+v", result.Segments)
	}
	segment := result.Segments[0]
	if segment.Text != "hello" || segment.ID != "asr-1" || segment.Language != "en" ||
		segment.Speaker != "speaker-1" || segment.Source != "analysis" || segment.Confidence != 0.9 {
		t.Fatalf("segment = %+v", segment)
	}
}

func TestModuleAnalysisPatternAndSwitch(t *testing.T) {
	cfg := testConfig()
	cfg.StreamPattern = "live/*"
	m := newTestModule(cfg)
	if err := m.onAnalysisResult(analysisContext("other/test", core.AnalysisEvent{
		Type: "transcript", Text: "ignored", StartMS: 0, EndMS: 1000,
	})); err != nil {
		t.Fatal(err)
	}
	if m.store.count("other/test") != 0 {
		t.Fatal("pattern mismatch stored a segment")
	}
	disabled := testConfig()
	disabled.FromAnalysis = false
	m = newTestModule(disabled)
	if err := m.onAnalysisResult(analysisContext("live/test", core.AnalysisEvent{
		Type: "transcript", Text: "ignored", StartMS: 0, EndMS: 1000,
	})); err != nil {
		t.Fatal(err)
	}
	if m.store.count("live/test") != 0 {
		t.Fatal("from_analysis=false stored a segment")
	}
}

func performRequest(t *testing.T, handler http.HandlerFunc, method, target, body, streamKey string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	if streamKey != "" {
		r.SetPathValue("stream_key", streamKey)
	}
	w := httptest.NewRecorder()
	handler(w, r)
	return w
}

func TestModuleIngestAPI(t *testing.T) {
	cfg := testConfig()
	m := newTestModule(cfg)
	body := `{"segments":[
		{"id":"s1","start_ms":0,"end_ms":1000,"text":"hello","language":"en","speaker":"spk","confidence":0.5},
		{"start_ms":1000,"end_ms":2000,"text":"world"}
	]}`
	w := performRequest(t, m.handleIngest, http.MethodPost, "/api/v1/transcripts/live/test", body, "live/test")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	var response struct {
		Accepted int `json:"accepted"`
		Segments int `json:"segments"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Accepted != 2 || response.Segments != 2 {
		t.Fatalf("response = %+v", response)
	}
	result := m.store.query("live/test", 0, 0, "", 10, cfg.Retention)
	if len(result.Segments) != 2 || result.Segments[0].Source != "api" {
		t.Fatalf("segments = %+v", result.Segments)
	}

	cases := []struct {
		name string
		body string
		want int
	}{
		{"end before start", `{"segments":[{"start_ms":1000,"end_ms":1000,"text":"x"}]}`, http.StatusBadRequest},
		{"blank text", `{"segments":[{"start_ms":0,"end_ms":1000,"text":"   "}]}`, http.StatusBadRequest},
		{"text too long", `{"segments":[{"start_ms":0,"end_ms":1000,"text":"` + strings.Repeat("a", 129) + `"}]}`, http.StatusBadRequest},
		{"bad confidence", `{"segments":[{"start_ms":0,"end_ms":1000,"text":"x","confidence":1.5}]}`, http.StatusBadRequest},
		{"too many segments", `{"segments":[{"start_ms":0,"end_ms":1000,"text":"a"},{"start_ms":0,"end_ms":1000,"text":"b"},{"start_ms":0,"end_ms":1000,"text":"c"},{"start_ms":0,"end_ms":1000,"text":"d"},{"start_ms":0,"end_ms":1000,"text":"e"}]}`, http.StatusBadRequest},
		{"unknown field", `{"segments":[{"start_ms":0,"end_ms":1000,"text":"x","extra":true}]}`, http.StatusBadRequest},
		{"empty list", `{"segments":[]}`, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := performRequest(t, m.handleIngest, http.MethodPost, "/api/v1/transcripts/live/test", tc.body, "live/test")
			if w.Code != tc.want {
				t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
			}
		})
	}

	disabled := testConfig()
	disabled.Enabled = false
	dm := newTestModule(disabled)
	if w := performRequest(t, dm.handleIngest, http.MethodPost, "/api/v1/transcripts/live/test", body, "live/test"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("disabled status = %d", w.Code)
	}

	pattern := testConfig()
	pattern.StreamPattern = "live/*"
	pm := newTestModule(pattern)
	if w := performRequest(t, pm.handleIngest, http.MethodPost, "/api/v1/transcripts/other/test", body, "other/test"); w.Code != http.StatusBadRequest {
		t.Fatalf("pattern status = %d", w.Code)
	}
	if w := performRequest(t, pm.handleIngest, http.MethodPost, "/api/v1/transcripts/live/test", body, "live/test"); w.Code != http.StatusOK {
		t.Fatalf("matching pattern status = %d", w.Code)
	}
}

func TestModuleQueryAPI(t *testing.T) {
	cfg := testConfig()
	m := newTestModule(cfg)
	m.store.add("live/test", []core.TranscriptSegment{
		{StartMS: 1000, EndMS: 2000, Text: "one & <two>"},
		{StartMS: 3000, EndMS: 4000, Text: "three"},
	}, cfg)

	w := performRequest(t, m.handleQuery, http.MethodGet, "/api/v1/transcripts/live/test", "", "live/test")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	var result core.TranscriptResult
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Total != 2 || len(result.Segments) != 2 || result.Truncated {
		t.Fatalf("result = %+v", result)
	}

	w = performRequest(t, m.handleQuery, http.MethodGet, "/api/v1/transcripts/live/test?q=THREE", "", "live/test")
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Total != 1 || result.Segments[0].Text != "three" {
		t.Fatalf("search result = %+v", result)
	}

	w = performRequest(t, m.handleQuery, http.MethodGet, "/api/v1/transcripts/live/test?format=vtt", "", "live/test")
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/vtt") {
		t.Fatalf("vtt status = %d type=%q", w.Code, w.Header().Get("Content-Type"))
	}
	vtt := w.Body.String()
	if !strings.HasPrefix(vtt, "WEBVTT\n\n") ||
		!strings.Contains(vtt, "00:00:00.000 --> 00:00:01.000\none &amp; &lt;two&gt;") ||
		!strings.Contains(vtt, "00:00:02.000 --> 00:00:03.000\nthree") {
		t.Fatalf("vtt body = %q", vtt)
	}

	for _, target := range []string{
		"/api/v1/transcripts/live/test?format=srt",
		"/api/v1/transcripts/live/test?limit=0",
		"/api/v1/transcripts/live/test?since_ms=-1",
		"/api/v1/transcripts/live/test?since_ms=2000&until_ms=1000",
	} {
		if w := performRequest(t, m.handleQuery, http.MethodGet, target, "", "live/test"); w.Code != http.StatusBadRequest {
			t.Fatalf("%s status = %d", target, w.Code)
		}
	}
}

func TestModuleQueryLimit(t *testing.T) {
	cfg := testConfig()
	m := newTestModule(cfg)
	for i := int64(0); i < 5; i++ {
		m.store.add("live/test", []core.TranscriptSegment{
			{StartMS: i * 1000, EndMS: i*1000 + 500, Text: "segment"},
		}, cfg)
	}
	w := performRequest(t, m.handleQuery, http.MethodGet, "/api/v1/transcripts/live/test?limit=2", "", "live/test")
	var result core.TranscriptResult
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !result.Truncated || len(result.Segments) != 2 || result.Total != 5 {
		t.Fatalf("result = %+v", result)
	}
	if result.Segments[0].StartMS != 3000 || result.Segments[1].StartMS != 4000 {
		t.Fatalf("latest segments = %+v", result.Segments)
	}
}

func TestModuleClearAndStatus(t *testing.T) {
	cfg := testConfig()
	m := newTestModule(cfg)
	m.store.add("live/test", []core.TranscriptSegment{{StartMS: 0, EndMS: 1000, Text: "a"}}, cfg)
	m.accepted.Add(1)
	w := performRequest(t, m.handleClear, http.MethodDelete, "/api/v1/transcripts/live/test", "", "live/test")
	if w.Code != http.StatusOK || m.store.count("live/test") != 0 {
		t.Fatalf("clear status = %d", w.Code)
	}
	w = performRequest(t, m.handleStatus, http.MethodGet, "/api/v1/transcripts/status", "", "")
	var status Status
	if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if !status.Enabled || status.StreamPattern != "*" || !status.FromAnalysis || status.Accepted != 1 {
		t.Fatalf("status = %+v", status)
	}
}

func TestModuleTranscriptReader(t *testing.T) {
	cfg := testConfig()
	m := newTestModule(cfg)
	if _, err := m.Transcript("live/test", 0, 0, "", 10); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Transcript("", 0, 0, "", 10); err == nil {
		t.Fatal("empty stream key accepted")
	}
	if _, err := m.Transcript("live/test", -1, 0, "", 10); err == nil {
		t.Fatal("negative window accepted")
	}
	cfg.Enabled = false
	m.cfg.Store(&cfg)
	if _, err := m.Transcript("live/test", 0, 0, "", 10); err == nil {
		t.Fatal("disabled module returned a result")
	}
}

func TestRenderWebVTT(t *testing.T) {
	if got := string(renderWebVTT(nil)); got != "WEBVTT\n\n" {
		t.Fatalf("empty vtt = %q", got)
	}
	segments := []core.TranscriptSegment{
		{StartMS: 5000, EndMS: 6000, Text: "a\n\nb"},
		{StartMS: 6000, EndMS: 7000, Text: "   "},
		{StartMS: 7000, EndMS: 8000, Text: "c"},
	}
	vtt := string(renderWebVTT(segments))
	if !strings.Contains(vtt, "00:00:00.000 --> 00:00:01.000\na\nb") {
		t.Fatalf("first cue = %q", vtt)
	}
	if !strings.Contains(vtt, "00:00:02.000 --> 00:00:03.000\nc") {
		t.Fatalf("second cue = %q", vtt)
	}
	if strings.Contains(vtt, "   ") {
		t.Fatalf("blank cue retained = %q", vtt)
	}
}

func TestNormalizeTextAndClamp(t *testing.T) {
	if got := normalizeText(" a\r\nb\x00 c "); got != "a\nb c" {
		t.Fatalf("normalize = %q", got)
	}
	if got := truncateUTF8("héllo", 3); got != "hé" {
		t.Fatalf("truncate = %q", got)
	}
	if clampConfidence(-1) != 0 || clampConfidence(2) != 1 || clampConfidence(0.5) != 0.5 {
		t.Fatal("clampConfidence")
	}
}

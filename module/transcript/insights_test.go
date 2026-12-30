package transcript

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/internal/docstore"
)

func TestValidateInsightRequest(t *testing.T) {
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	input := insightRequest{
		Summary:  "  Hello world\r\n ",
		Language: " en ",
		Chapters: []insightChapter{
			{StartMS: 0, EndMS: 60_000, Title: " Intro ", Summary: " first "},
			{ID: "q2", StartMS: 60_000, EndMS: 120_000, Title: "Q&A"},
		},
	}
	got, err := validateInsightRequest("live/test", input, now)
	if err != nil {
		t.Fatalf("validateInsightRequest: %v", err)
	}
	if got.StreamKey != "live/test" || got.Summary != "Hello world" || got.Language != "en" ||
		got.Source != "api" || !got.UpdatedAt.Equal(now) {
		t.Fatalf("insight = %+v", got)
	}
	if len(got.Chapters) != 2 {
		t.Fatalf("chapters = %+v", got.Chapters)
	}
	if got.Chapters[0].ID != "ch_1" || got.Chapters[0].Title != "Intro" || got.Chapters[0].Summary != "first" {
		t.Fatalf("chapter 0 = %+v", got.Chapters[0])
	}
	if got.Chapters[1].ID != "q2" || got.Chapters[1].Title != "Q&A" || got.Chapters[1].Summary != "" {
		t.Fatalf("chapter 1 = %+v", got.Chapters[1])
	}

	chaptersOnly, err := validateInsightRequest("live/test", insightRequest{
		Chapters: []insightChapter{{StartMS: 0, EndMS: 1000, Title: "Start"}},
	}, now)
	if err != nil || chaptersOnly.Summary != "" || len(chaptersOnly.Chapters) != 1 {
		t.Fatalf("chapters-only insight = %+v err=%v", chaptersOnly, err)
	}
	summaryOnly, err := validateInsightRequest("live/test", insightRequest{Summary: "only summary"}, now)
	if err != nil || summaryOnly.Chapters == nil || len(summaryOnly.Chapters) != 0 {
		t.Fatalf("summary-only insight = %+v err=%v", summaryOnly, err)
	}

	tooMany := make([]insightChapter, maxInsightChapters+1)
	for i := range tooMany {
		tooMany[i] = insightChapter{StartMS: int64(i) * 1000, EndMS: int64(i+1) * 1000, Title: "t"}
	}
	cases := []struct {
		name  string
		input insightRequest
		want  string
	}{
		{"empty", insightRequest{}, "summary or at least one chapter"},
		{"blank summary no chapters", insightRequest{Summary: "   "}, "summary or at least one chapter"},
		{"summary too long", insightRequest{Summary: strings.Repeat("a", maxInsightSummaryBytes+1)}, "summary must not exceed"},
		{"invalid utf8 summary", insightRequest{Summary: string([]byte{0xff, 0xfe})}, "valid UTF-8"},
		{"language too long", insightRequest{Summary: "x", Language: strings.Repeat("l", maxLanguageBytes+1)}, "language must not exceed"},
		{"too many chapters", insightRequest{Summary: "x", Chapters: tooMany}, "chapters must not exceed"},
		{"negative start", insightRequest{Chapters: []insightChapter{{StartMS: -1, EndMS: 1000, Title: "t"}}}, "start_ms must not be negative"},
		{"end before start", insightRequest{Chapters: []insightChapter{{StartMS: 1000, EndMS: 1000, Title: "t"}}}, "end_ms must be greater than start_ms"},
		{"chapter too long", insightRequest{Chapters: []insightChapter{{StartMS: 0, EndMS: maxChapterDuration.Milliseconds() + 1, Title: "t"}}}, "must not span more than"},
		{"overlap", insightRequest{Chapters: []insightChapter{
			{StartMS: 0, EndMS: 2000, Title: "a"}, {StartMS: 1000, EndMS: 3000, Title: "b"},
		}}, "ordered"},
		{"unsorted", insightRequest{Chapters: []insightChapter{
			{StartMS: 2000, EndMS: 3000, Title: "a"}, {StartMS: 0, EndMS: 1000, Title: "b"},
		}}, "ordered"},
		{"blank title", insightRequest{Chapters: []insightChapter{{StartMS: 0, EndMS: 1000, Title: "  "}}}, "title must not be blank"},
		{"title too long", insightRequest{Chapters: []insightChapter{{StartMS: 0, EndMS: 1000, Title: strings.Repeat("t", maxChapterTitleBytes+1)}}}, "title must not exceed"},
		{"chapter summary too long", insightRequest{Chapters: []insightChapter{{StartMS: 0, EndMS: 1000, Title: "t", Summary: strings.Repeat("s", maxChapterSummaryBytes+1)}}}, "summary must not exceed"},
		{"id too long", insightRequest{Chapters: []insightChapter{{ID: strings.Repeat("i", maxIDBytes+1), StartMS: 0, EndMS: 1000, Title: "t"}}}, "at most 128 bytes"},
		{"invalid utf8 title", insightRequest{Chapters: []insightChapter{{StartMS: 0, EndMS: 1000, Title: string([]byte{0xff})}}}, "valid UTF-8"},
		{"duplicate id", insightRequest{Chapters: []insightChapter{
			{ID: "c1", StartMS: 0, EndMS: 1000, Title: "a"}, {ID: "c1", StartMS: 1000, EndMS: 2000, Title: "b"},
		}}, "duplicate id"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := validateInsightRequest("live/test", tc.input, now); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestModuleInsightAPI(t *testing.T) {
	cfg := testConfig()
	m := newTestModule(cfg)
	body := `{"language":"en","summary":"Opening and demo","chapters":[
		{"start_ms":0,"end_ms":60000,"title":"Intro","summary":"Welcome"},
		{"start_ms":60000,"end_ms":120000,"title":"Demo"}
	]}`
	w := performRequest(t, m.handlePutInsight, http.MethodPut, "/api/v1/transcripts/insights/live/test", body, "live/test")
	if w.Code != http.StatusOK {
		t.Fatalf("put status = %d body=%s", w.Code, w.Body.String())
	}
	var stored core.TranscriptInsight
	if err := json.Unmarshal(w.Body.Bytes(), &stored); err != nil {
		t.Fatal(err)
	}
	if stored.StreamKey != "live/test" || stored.Language != "en" || stored.Summary != "Opening and demo" ||
		stored.Source != "api" || stored.UpdatedAt.IsZero() || len(stored.Chapters) != 2 {
		t.Fatalf("stored insight = %+v", stored)
	}
	if stored.Chapters[0].ID != "ch_1" || stored.Chapters[1].ID != "ch_2" || stored.Chapters[1].Title != "Demo" {
		t.Fatalf("stored chapters = %+v", stored.Chapters)
	}

	w = performRequest(t, m.handleGetInsight, http.MethodGet, "/api/v1/transcripts/insights/live/test", "", "live/test")
	if w.Code != http.StatusOK {
		t.Fatalf("get status = %d body=%s", w.Code, w.Body.String())
	}
	var fetched core.TranscriptInsight
	if err := json.Unmarshal(w.Body.Bytes(), &fetched); err != nil {
		t.Fatal(err)
	}
	if fetched.Summary != stored.Summary || len(fetched.Chapters) != 2 || !fetched.UpdatedAt.Equal(stored.UpdatedAt) {
		t.Fatalf("fetched insight = %+v", fetched)
	}

	w = performRequest(t, m.handleGetInsight, http.MethodGet, "/api/v1/transcripts/insights/live/missing", "", "live/missing")
	if w.Code != http.StatusNotFound {
		t.Fatalf("missing insight status = %d body=%s", w.Code, w.Body.String())
	}

	m.store.add("live/test", []core.TranscriptSegment{{StartMS: 0, EndMS: 1000, Text: "hello"}}, cfg)
	w = performRequest(t, m.handleQuery, http.MethodGet, "/api/v1/transcripts/live/test", "", "live/test")
	var result core.TranscriptResult
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Insight == nil || result.Insight.Summary != "Opening and demo" || len(result.Insight.Chapters) != 2 {
		t.Fatalf("query insight = %+v", result.Insight)
	}
	readerResult, err := m.Transcript("live/test", 0, 0, "", 10)
	if err != nil || readerResult.Insight == nil || readerResult.Insight.Summary != "Opening and demo" {
		t.Fatalf("reader insight = %+v err=%v", readerResult.Insight, err)
	}

	w = performRequest(t, m.handleStatus, http.MethodGet, "/api/v1/transcripts/status", "", "")
	var status Status
	if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.Insights != 1 {
		t.Fatalf("status insights = %d", status.Insights)
	}

	// A second PUT replaces the insight rather than merging chapters.
	w = performRequest(t, m.handlePutInsight, http.MethodPut, "/api/v1/transcripts/insights/live/test", `{"summary":"Updated","chapters":[]}`, "live/test")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"chapters":[]`) {
		t.Fatalf("replace status = %d body=%s", w.Code, w.Body.String())
	}
	w = performRequest(t, m.handleGetInsight, http.MethodGet, "/api/v1/transcripts/insights/live/test", "", "live/test")
	if err := json.Unmarshal(w.Body.Bytes(), &fetched); err != nil {
		t.Fatal(err)
	}
	if fetched.Summary != "Updated" || len(fetched.Chapters) != 0 {
		t.Fatalf("replaced insight = %+v", fetched)
	}

	w = performRequest(t, m.handleDeleteInsight, http.MethodDelete, "/api/v1/transcripts/insights/live/test", "", "live/test")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"deleted":true`) {
		t.Fatalf("delete status = %d body=%s", w.Code, w.Body.String())
	}
	if m.store.count("live/test") != 1 {
		t.Fatalf("delete insight removed segments: %d", m.store.count("live/test"))
	}
	if w = performRequest(t, m.handleGetInsight, http.MethodGet, "/api/v1/transcripts/insights/live/test", "", "live/test"); w.Code != http.StatusNotFound {
		t.Fatalf("get after delete status = %d", w.Code)
	}
	if w = performRequest(t, m.handleDeleteInsight, http.MethodDelete, "/api/v1/transcripts/insights/live/test", "", "live/test"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"deleted":false`) {
		t.Fatalf("second delete status = %d body=%s", w.Code, w.Body.String())
	}

	for _, tc := range []struct {
		name string
		body string
	}{
		{"invalid json", `{`},
		{"unknown field", `{"summary":"x","extra":1}`},
		{"blank", `{}`},
		{"overlap", `{"chapters":[{"start_ms":0,"end_ms":2000,"title":"a"},{"start_ms":1000,"end_ms":3000,"title":"b"}]}`},
	} {
		t.Run("bad "+tc.name, func(t *testing.T) {
			w := performRequest(t, m.handlePutInsight, http.MethodPut, "/api/v1/transcripts/insights/live/test", tc.body, "live/test")
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
			}
		})
	}

	disabled := testConfig()
	disabled.Enabled = false
	dm := newTestModule(disabled)
	for name, call := range map[string]func(http.ResponseWriter, *http.Request){
		"put": dm.handlePutInsight, "get": dm.handleGetInsight, "delete": dm.handleDeleteInsight,
	} {
		var w *httptest.ResponseRecorder
		switch name {
		case "put":
			w = performRequest(t, call, http.MethodPut, "/api/v1/transcripts/insights/live/test", `{"summary":"x"}`, "live/test")
		case "get":
			w = performRequest(t, call, http.MethodGet, "/api/v1/transcripts/insights/live/test", "", "live/test")
		default:
			w = performRequest(t, call, http.MethodDelete, "/api/v1/transcripts/insights/live/test", "", "live/test")
		}
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("disabled %s status = %d", name, w.Code)
		}
	}

	pattern := testConfig()
	pattern.StreamPattern = "live/*"
	pm := newTestModule(pattern)
	if w := performRequest(t, pm.handlePutInsight, http.MethodPut, "/api/v1/transcripts/insights/other/test", `{"summary":"x"}`, "other/test"); w.Code != http.StatusBadRequest {
		t.Fatalf("pattern status = %d body=%s", w.Code, w.Body.String())
	}
	if w := performRequest(t, pm.handlePutInsight, http.MethodPut, "/api/v1/transcripts/insights/live/test", `{"summary":"x"}`, "live/test"); w.Code != http.StatusOK {
		t.Fatalf("matching pattern status = %d body=%s", w.Code, w.Body.String())
	}
}

func TestModuleInsightConsentAndRedaction(t *testing.T) {
	cfg := testConfig()
	denied := newPrivacyTestModule(t, cfg, &stubPrivacy{allow: false})
	w := performRequest(t, denied.handlePutInsight, http.MethodPut, "/api/v1/transcripts/insights/live/test", `{"summary":"secret"}`, "live/test")
	if w.Code != http.StatusForbidden {
		t.Fatalf("consent denied status = %d body=%s", w.Code, w.Body.String())
	}
	if denied.consentDrops.Load() != 1 {
		t.Fatalf("consent drops = %d", denied.consentDrops.Load())
	}
	if _, ok := denied.store.insight("live/test", cfg.Retention); ok {
		t.Fatal("insight stored despite consent denial")
	}

	allowed := newPrivacyTestModule(t, cfg, &stubPrivacy{
		allow:    true,
		mappings: [][2]string{{"alice@example.com", "[redacted:email]"}},
	})
	body := `{"summary":"mail alice@example.com","chapters":[{"start_ms":0,"end_ms":1000,"title":"Alice alice@example.com","summary":"alice@example.com"}]}`
	w = performRequest(t, allowed.handlePutInsight, http.MethodPut, "/api/v1/transcripts/insights/live/test", body, "live/test")
	if w.Code != http.StatusOK {
		t.Fatalf("redact put status = %d body=%s", w.Code, w.Body.String())
	}
	stored, ok := allowed.store.insight("live/test", cfg.Retention)
	if !ok {
		t.Fatal("insight not stored")
	}
	if stored.Summary != "mail [redacted:email]" || stored.Chapters[0].Title != "Alice [redacted:email]" || stored.Chapters[0].Summary != "[redacted:email]" {
		t.Fatalf("redacted insight = %+v", stored)
	}
	if allowed.redacted.Load() != 3 {
		t.Fatalf("redactions = %d, want 3", allowed.redacted.Load())
	}
}

func TestStoreInsightEviction(t *testing.T) {
	cfg := testConfig()
	cfg.MaxStreams = 2
	st := newStore()
	base := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	st.now = func() time.Time { return base }
	stored, evicted := st.setInsight("live/a", core.TranscriptInsight{Summary: "a"}, cfg)
	if evicted != "" || !stored.UpdatedAt.Equal(base) {
		t.Fatalf("set a: stored=%+v evicted=%q", stored, evicted)
	}
	st.setInsight("live/b", core.TranscriptInsight{Summary: "b"}, cfg)
	st.setInsight("live/a", core.TranscriptInsight{Summary: "a2"}, cfg)
	_, evicted = st.setInsight("live/c", core.TranscriptInsight{Summary: "c"}, cfg)
	if evicted != "live/b" {
		t.Fatalf("evicted = %q, want live/b", evicted)
	}
	if _, ok := st.insight("live/b", cfg.Retention); ok {
		t.Fatal("evicted stream kept its insight")
	}
	got, ok := st.insight("live/c", cfg.Retention)
	if !ok || got.Summary != "c" {
		t.Fatalf("insight c = %+v ok=%v", got, ok)
	}
	a, ok := st.insight("live/a", cfg.Retention)
	if !ok || a.Summary != "a2" {
		t.Fatalf("insight a = %+v ok=%v", a, ok)
	}
	if st.insightCount() != 2 {
		t.Fatalf("insight count = %d", st.insightCount())
	}
}

func TestStoreInsightExpiryAndPrune(t *testing.T) {
	cfg := testConfig()
	st := newStore()
	base := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	st.now = func() time.Time { return base }
	st.setInsight("live/a", core.TranscriptInsight{Summary: "a"}, cfg)
	st.now = func() time.Time { return base.Add(2 * time.Hour) }
	if _, ok := st.insight("live/a", cfg.Retention); ok {
		t.Fatal("expired insight returned")
	}
	_, dropped := st.pruneAll(cfg, time.Time{})
	if len(dropped) != 1 || dropped[0] != "live/a" || len(st.keys()) != 0 {
		t.Fatalf("dropped = %v keys=%v", dropped, st.keys())
	}

	st.now = func() time.Time { return base }
	st.setInsight("live/b", core.TranscriptInsight{Summary: "b"}, cfg)
	st.now = func() time.Time { return base.Add(2 * time.Hour) }
	_, dropped = st.pruneAll(cfg, time.Time{})
	if len(dropped) != 1 || dropped[0] != "live/b" {
		t.Fatalf("expired insight not dropped: %v", dropped)
	}

	// The persisted retention cap also expires insight-only streams.
	st.now = func() time.Time { return base }
	st.setInsight("live/c", core.TranscriptInsight{Summary: "c"}, cfg)
	st.now = func() time.Time { return base.Add(30 * time.Minute) }
	_, dropped = st.pruneAll(cfg, base.Add(20*time.Minute))
	if len(dropped) != 1 || dropped[0] != "live/c" {
		t.Fatalf("insight-only stream survived persist retention: %v", dropped)
	}

	st.now = func() time.Time { return base }
	st.setInsight("live/d", core.TranscriptInsight{Summary: "d"}, cfg)
	st.clear("live/d")
	if _, ok := st.insight("live/d", cfg.Retention); ok || st.insightCount() != 0 {
		t.Fatal("clear kept insight")
	}
}

func TestModuleInsightRoutesRegistered(t *testing.T) {
	cfg := testConfig()
	s := core.NewServer(&config.Config{Transcript: cfg})
	m := NewModule()
	if err := m.Init(s); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	handlers := s.APIHandlers()
	for _, pattern := range []string{
		"PUT /api/v1/transcripts/insights/{stream_key...}",
		"GET /api/v1/transcripts/insights/{stream_key...}",
		"DELETE /api/v1/transcripts/insights/{stream_key...}",
	} {
		if _, ok := handlers[pattern]; !ok {
			t.Fatalf("route %q not registered", pattern)
		}
	}
}

func TestTranscriptPersistInsightAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	cfg := transcriptPersistConfig(dir)
	m := startTranscriptModule(t, cfg)
	w := performRequest(t, m.handleIngest, http.MethodPost, "/api/v1/transcripts/live/a",
		`{"segments":[{"id":"s1","start_ms":0,"end_ms":1000,"text":"hello"}]}`, "live/a")
	if w.Code != http.StatusOK {
		t.Fatalf("ingest status = %d body=%s", w.Code, w.Body.String())
	}
	insightBody := `{"language":"en","summary":"Summary A","chapters":[{"start_ms":0,"end_ms":60000,"title":"Intro","summary":"Welcome"},{"id":"c2","start_ms":60000,"end_ms":120000,"title":"Demo"}]}`
	if w := performRequest(t, m.handlePutInsight, http.MethodPut, "/api/v1/transcripts/insights/live/a", insightBody, "live/a"); w.Code != http.StatusOK {
		t.Fatalf("put insight a status = %d body=%s", w.Code, w.Body.String())
	}
	if w := performRequest(t, m.handlePutInsight, http.MethodPut, "/api/v1/transcripts/insights/live/b", `{"summary":"Insight only"}`, "live/b"); w.Code != http.StatusOK {
		t.Fatalf("put insight b status = %d body=%s", w.Code, w.Body.String())
	}
	before, ok := m.store.insight("live/a", cfg.Transcript.Retention)
	if !ok {
		t.Fatal("insight a not stored")
	}
	if st := m.status(); st.Insights != 2 || st.Streams != 2 || st.Segments != 1 {
		t.Fatalf("status before restart = %+v", st)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/transcripts/export", nil)
	w = httptest.NewRecorder()
	m.handleExport(w, req)
	var exported struct {
		Count       int             `json:"count"`
		Transcripts []transcriptDoc `json:"transcripts"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &exported); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	if exported.Count != 2 || exported.Transcripts[1].StreamKey != "live/b" || exported.Transcripts[1].Insight == nil ||
		exported.Transcripts[1].Insight.Summary != "Insight only" || exported.Transcripts[1].Segments == nil {
		t.Fatalf("exported docs = %+v", exported.Transcripts)
	}
	if exported.Transcripts[0].Insight == nil || exported.Transcripts[0].Insight.Summary != "Summary A" {
		t.Fatalf("exported insight a = %+v", exported.Transcripts[0].Insight)
	}

	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	m2 := startTranscriptModule(t, cfg)
	st := m2.status()
	if st.Persist.Restored != 2 || st.Insights != 2 || st.Streams != 2 || st.Segments != 1 {
		t.Fatalf("status after restart = %+v", st)
	}
	w = performRequest(t, m2.handleGetInsight, http.MethodGet, "/api/v1/transcripts/insights/live/a", "", "live/a")
	if w.Code != http.StatusOK {
		t.Fatalf("get restored insight a status = %d body=%s", w.Code, w.Body.String())
	}
	var restored core.TranscriptInsight
	if err := json.Unmarshal(w.Body.Bytes(), &restored); err != nil {
		t.Fatal(err)
	}
	if restored.Summary != "Summary A" || restored.Language != "en" || restored.Source != "api" ||
		!restored.UpdatedAt.Equal(before.UpdatedAt) || len(restored.Chapters) != 2 ||
		restored.Chapters[0].ID != "ch_1" || restored.Chapters[1].ID != "c2" || restored.Chapters[1].Title != "Demo" {
		t.Fatalf("restored insight a = %+v", restored)
	}
	result, err := m2.Transcript("live/b", 0, 0, "", 10)
	if err != nil {
		t.Fatalf("Transcript: %v", err)
	}
	if len(result.Segments) != 0 || result.Insight == nil || result.Insight.Summary != "Insight only" {
		t.Fatalf("restored insight-only stream = %+v", result)
	}
	result, _ = m2.Transcript("live/a", 0, 0, "", 10)
	if len(result.Segments) != 1 || result.Segments[0].Text != "hello" || result.Insight == nil {
		t.Fatalf("restored stream a = %+v", result)
	}
}

func TestTranscriptPersistInsightDeleteAndSweep(t *testing.T) {
	dir := t.TempDir()
	cfg := transcriptPersistConfig(dir)
	m := startTranscriptModule(t, cfg)
	base := time.Now().UTC()
	m.store.now = func() time.Time { return base }
	if w := performRequest(t, m.handleIngest, http.MethodPost, "/api/v1/transcripts/live/a",
		`{"segments":[{"id":"s1","start_ms":0,"end_ms":1000,"text":"hello"}]}`, "live/a"); w.Code != http.StatusOK {
		t.Fatalf("ingest status = %d body=%s", w.Code, w.Body.String())
	}
	performRequest(t, m.handlePutInsight, http.MethodPut, "/api/v1/transcripts/insights/live/a", `{"summary":"A"}`, "live/a")
	performRequest(t, m.handlePutInsight, http.MethodPut, "/api/v1/transcripts/insights/live/b", `{"summary":"B"}`, "live/b")

	if w := performRequest(t, m.handleDeleteInsight, http.MethodDelete, "/api/v1/transcripts/insights/live/a", "", "live/a"); w.Code != http.StatusOK {
		t.Fatalf("delete insight a status = %d body=%s", w.Code, w.Body.String())
	}
	docs, err := openTranscriptDocStore(t, dir).Load(context.Background())
	if err != nil {
		t.Fatalf("load docs: %v", err)
	}
	if len(docs) != 2 {
		t.Fatalf("docs after deleting insight a = %d", len(docs))
	}
	for _, doc := range docs {
		var persisted transcriptDoc
		if err := json.Unmarshal(doc.Data, &persisted); err != nil {
			t.Fatal(err)
		}
		if doc.Key == "live/a" && (persisted.Insight != nil || len(persisted.Segments) != 1) {
			t.Fatalf("doc a after insight delete = %+v", persisted)
		}
	}
	if w := performRequest(t, m.handleDeleteInsight, http.MethodDelete, "/api/v1/transcripts/insights/live/b", "", "live/b"); w.Code != http.StatusOK {
		t.Fatalf("delete insight b status = %d body=%s", w.Code, w.Body.String())
	}
	if keys := storedTranscriptKeys(t, dir); len(keys) != 1 || keys[0] != "live/a" {
		t.Fatalf("keys after deleting insight-only document = %v", keys)
	}

	performRequest(t, m.handlePutInsight, http.MethodPut, "/api/v1/transcripts/insights/live/b", `{"summary":"B again"}`, "live/b")
	m.store.now = func() time.Time { return base.Add(2 * time.Hour) }
	m.sweep()
	st := m.status()
	if st.Streams != 0 || st.Segments != 0 || st.Insights != 0 || st.Persist.Expired != 2 {
		t.Fatalf("status after expiry sweep = %+v", st)
	}
	if keys := storedTranscriptKeys(t, dir); len(keys) != 0 {
		t.Fatalf("docs after expiry sweep = %v", keys)
	}
}

func TestTranscriptInsightPersistFailures(t *testing.T) {
	dir := t.TempDir()
	real, err := docstore.Open(config.PersistConfig{Enabled: true, Storage: "file", Path: dir}, config.S3Config{}, transcriptNamespace)
	if err != nil {
		t.Fatalf("open doc store: %v", err)
	}
	stub := &failingTranscriptStore{Store: real}
	previous := openDocStore
	openDocStore = func(config.PersistConfig, config.S3Config, string) (docstore.Store, error) { return stub, nil }
	defer func() { openDocStore = previous }()

	m := startTranscriptModule(t, transcriptPersistConfig(dir))
	if w := performRequest(t, m.handleIngest, http.MethodPost, "/api/v1/transcripts/live/a",
		`{"segments":[{"id":"s1","start_ms":0,"end_ms":1000,"text":"hello"}]}`, "live/a"); w.Code != http.StatusOK {
		t.Fatalf("ingest status = %d body=%s", w.Code, w.Body.String())
	}

	stub.setFailPut(true)
	if w := performRequest(t, m.handlePutInsight, http.MethodPut, "/api/v1/transcripts/insights/live/a", `{"summary":"A"}`, "live/a"); w.Code != http.StatusOK {
		t.Fatalf("put insight with failing persistence status = %d body=%s", w.Code, w.Body.String())
	}
	if m.status().Persist.LastError == "" {
		t.Fatal("insight persistence failure was not recorded in status")
	}
	if _, ok := m.store.insight("live/a", time.Hour); !ok {
		t.Fatal("insight not kept in memory after persistence failure")
	}
	stub.setFailPut(false)
	if w := performRequest(t, m.handlePutInsight, http.MethodPut, "/api/v1/transcripts/insights/live/a", `{"summary":"A healed"}`, "live/a"); w.Code != http.StatusOK {
		t.Fatalf("healing put status = %d", w.Code)
	}
	docs, err := openTranscriptDocStore(t, dir).Load(context.Background())
	if err != nil || len(docs) != 1 {
		t.Fatalf("docs after healing put: %v err=%v", docs, err)
	}
	var persisted transcriptDoc
	if err := json.Unmarshal(docs[0].Data, &persisted); err != nil || persisted.Insight == nil || persisted.Insight.Summary != "A healed" {
		t.Fatalf("healed insight doc = %+v err=%v", persisted, err)
	}

	stub.setFailPut(true)
	if w := performRequest(t, m.handleDeleteInsight, http.MethodDelete, "/api/v1/transcripts/insights/live/a", "", "live/a"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("delete insight with failing put status = %d body=%s", w.Code, w.Body.String())
	}
	if _, ok := m.store.insight("live/a", time.Hour); !ok {
		t.Fatal("failed insight delete dropped memory insight")
	}
	stub.setFailPut(false)

	performRequest(t, m.handlePutInsight, http.MethodPut, "/api/v1/transcripts/insights/live/c", `{"summary":"C"}`, "live/c")
	stub.setFailDelete(true)
	if w := performRequest(t, m.handleDeleteInsight, http.MethodDelete, "/api/v1/transcripts/insights/live/c", "", "live/c"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("delete insight-only with failing delete status = %d body=%s", w.Code, w.Body.String())
	}
	if _, ok := m.store.insight("live/c", time.Hour); !ok {
		t.Fatal("failed insight-only delete dropped memory insight")
	}
}

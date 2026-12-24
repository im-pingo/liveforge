package transcript

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/internal/docstore"
)

func transcriptPersistConfig(dir string, retention time.Duration) *config.Config {
	cfg := config.Defaults()
	cfg.Transcript.Enabled = true
	cfg.Transcript.StreamPattern = "*"
	cfg.Transcript.FromAnalysis = true
	cfg.Transcript.MaxSegments = 10
	cfg.Transcript.MaxBytes = 4096
	cfg.Transcript.MaxTextBytes = 128
	cfg.Transcript.MaxSegmentsPerRequest = 4
	cfg.Transcript.Retention = time.Hour
	cfg.Transcript.MaxStreams = 4
	cfg.Transcript.Persist = config.PersistConfig{
		Enabled:   true,
		Storage:   "file",
		Path:      dir,
		Retention: retention,
	}
	return cfg
}

func startTranscriptModule(t *testing.T, cfg *config.Config) *Module {
	t.Helper()
	m := NewModule()
	if err := m.Init(core.NewServer(cfg)); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func openTranscriptDocStore(t *testing.T, dir string) docstore.Store {
	t.Helper()
	store, err := docstore.Open(config.PersistConfig{Enabled: true, Storage: "file", Path: dir}, config.S3Config{}, transcriptNamespace)
	if err != nil {
		t.Fatalf("open doc store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func seedTranscriptDoc(t *testing.T, dir, streamKey string, segments []core.TranscriptSegment) {
	t.Helper()
	data, err := json.Marshal(transcriptDoc{StreamKey: streamKey, Segments: segments})
	if err != nil {
		t.Fatalf("marshal seed doc: %v", err)
	}
	if err := openTranscriptDocStore(t, dir).Put(context.Background(), streamKey, data); err != nil {
		t.Fatalf("seed doc: %v", err)
	}
}

func storedTranscriptKeys(t *testing.T, dir string) []string {
	t.Helper()
	docs, err := openTranscriptDocStore(t, dir).Load(context.Background())
	if err != nil {
		t.Fatalf("load docs: %v", err)
	}
	keys := make([]string, 0, len(docs))
	for _, doc := range docs {
		keys = append(keys, doc.Key)
	}
	return keys
}

func TestTranscriptPersistsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	cfg := transcriptPersistConfig(dir, 0)
	m := startTranscriptModule(t, cfg)
	w := performRequest(t, m.handleIngest, http.MethodPost, "/api/v1/transcripts/live/a",
		`{"segments":[{"id":"s1","start_ms":0,"end_ms":1000,"text":"hello"},{"start_ms":1000,"end_ms":2000,"text":"world"}]}`, "live/a")
	if w.Code != http.StatusOK {
		t.Fatalf("ingest status = %d body=%s", w.Code, w.Body.String())
	}
	ctx := analysisContext("live/b", core.AnalysisEvent{Type: "transcript", Text: "second stream", StartMS: 0, EndMS: 1000})
	if err := m.onAnalysisResult(ctx); err != nil {
		t.Fatalf("onAnalysisResult: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	m2 := startTranscriptModule(t, cfg)
	st := m2.status()
	if !st.Persist.Enabled || st.Persist.Backend != "file" || st.Persist.Restored != 2 || st.Streams != 2 || st.Segments != 3 {
		t.Fatalf("unexpected restored status: %+v streams=%d segments=%d", st.Persist, st.Streams, st.Segments)
	}
	result, err := m2.Transcript("live/a", 0, 0, "", 10)
	if err != nil {
		t.Fatalf("Transcript: %v", err)
	}
	if len(result.Segments) != 2 || result.Segments[0].Text != "hello" || result.Segments[1].Text != "world" {
		t.Fatalf("restored segments = %+v", result.Segments)
	}
	if result.Segments[0].ID != "s1" || result.Segments[0].Source != "api" || result.Segments[0].StartMS != 0 {
		t.Fatalf("restored segment fields = %+v", result.Segments[0])
	}
	if result.Segments[1].ID != "tr_2" {
		t.Fatalf("generated segment ID = %q, want tr_2", result.Segments[1].ID)
	}
	other, err := m2.Transcript("live/b", 0, 0, "", 10)
	if err != nil || len(other.Segments) != 1 || other.Segments[0].Text != "second stream" || other.Segments[0].Source != "analysis" {
		t.Fatalf("restored analysis stream = %+v err=%v", other.Segments, err)
	}

	// New segments must not reuse a generated ID restored from storage.
	if _, err := m2.AppendTranscript("live/b", []core.TranscriptSegment{{StartMS: 1000, EndMS: 2000, Text: "more"}}); err != nil {
		t.Fatalf("AppendTranscript: %v", err)
	}
	other, _ = m2.Transcript("live/b", 0, 0, "", 10)
	if len(other.Segments) != 2 {
		t.Fatalf("segments after append = %+v", other.Segments)
	}
	seen := make(map[string]bool)
	for _, segment := range other.Segments {
		if seen[segment.ID] {
			t.Fatalf("duplicate segment ID %q", segment.ID)
		}
		seen[segment.ID] = true
	}
}

func TestTranscriptPersistSkipsCorruptDocuments(t *testing.T) {
	dir := t.TempDir()
	seedTranscriptDoc(t, dir, "live/good", []core.TranscriptSegment{{ID: "g1", StartMS: 0, EndMS: 1000, Text: "good", ReceivedAt: time.Now().UTC()}})
	// A document whose key does not match its payload and one with invalid JSON.
	store := openTranscriptDocStore(t, dir)
	if err := store.Put(context.Background(), "live/mismatch", []byte(`{"stream_key":"live/other","segments":[]}`)); err != nil {
		t.Fatalf("seed mismatch: %v", err)
	}
	if err := store.Put(context.Background(), "live/corrupt", []byte(`{"stream_key":"live/corrupt","segments":"bad"}`)); err != nil {
		t.Fatalf("seed corrupt: %v", err)
	}
	m := startTranscriptModule(t, transcriptPersistConfig(dir, 0))
	st := m.status()
	if st.Persist.Restored != 1 || st.Streams != 1 {
		t.Fatalf("corrupt documents affected restore: %+v streams=%d", st.Persist, st.Streams)
	}
	if st.Persist.LastError == "" {
		t.Fatal("skipped corrupt documents were not reported")
	}
	result, _ := m.Transcript("live/good", 0, 0, "", 10)
	if len(result.Segments) != 1 || result.Segments[0].Text != "good" {
		t.Fatalf("good transcript = %+v", result.Segments)
	}
}

func TestTranscriptPersistRetentionOnRestore(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	seedTranscriptDoc(t, dir, "live/old", []core.TranscriptSegment{{ID: "o1", StartMS: 0, EndMS: 1000, Text: "old", ReceivedAt: now.Add(-2 * time.Hour)}})
	seedTranscriptDoc(t, dir, "live/fresh", []core.TranscriptSegment{{ID: "f1", StartMS: 0, EndMS: 1000, Text: "fresh", ReceivedAt: now}})

	m := startTranscriptModule(t, transcriptPersistConfig(dir, 0))
	st := m.status()
	if st.Persist.Restored != 1 || st.Persist.Expired != 1 || st.Streams != 1 {
		t.Fatalf("unexpected retention status: %+v streams=%d", st.Persist, st.Streams)
	}
	if result, _ := m.Transcript("live/old", 0, 0, "", 10); len(result.Segments) != 0 {
		t.Fatalf("expired transcript restored: %+v", result.Segments)
	}
	if keys := storedTranscriptKeys(t, dir); len(keys) != 1 || keys[0] != "live/fresh" {
		t.Fatalf("expired document was not deleted: %v", keys)
	}
}

func TestTranscriptPersistSweep(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().UTC()
	seedTranscriptDoc(t, dir, "live/partial", []core.TranscriptSegment{
		{ID: "p1", StartMS: 0, EndMS: 1000, Text: "older", ReceivedAt: base.Add(-30 * time.Minute)},
		{ID: "p2", StartMS: 1000, EndMS: 2000, Text: "newer", ReceivedAt: base},
	})
	m := startTranscriptModule(t, transcriptPersistConfig(dir, 0))
	m.store.now = func() time.Time { return base.Add(40 * time.Minute) }
	m.sweep()
	if m.status().Streams != 1 || m.status().Segments != 1 {
		t.Fatalf("partial sweep status: streams=%d segments=%d", m.status().Streams, m.status().Segments)
	}
	result, _ := m.Transcript("live/partial", 0, 0, "", 10)
	if len(result.Segments) != 1 || result.Segments[0].ID != "p2" {
		t.Fatalf("segments after partial sweep = %+v", result.Segments)
	}
	docs, err := openTranscriptDocStore(t, dir).Load(context.Background())
	if err != nil || len(docs) != 1 {
		t.Fatalf("docs after partial sweep: %v err=%v", docs, err)
	}
	var persisted transcriptDoc
	if err := json.Unmarshal(docs[0].Data, &persisted); err != nil || len(persisted.Segments) != 1 || persisted.Segments[0].ID != "p2" {
		t.Fatalf("persisted after partial sweep: %+v err=%v", persisted, err)
	}

	m.store.now = func() time.Time { return base.Add(2 * time.Hour) }
	m.sweep()
	if m.status().Streams != 0 || m.status().Persist.Expired != 1 {
		t.Fatalf("full sweep status: %+v streams=%d", m.status().Persist, m.status().Streams)
	}
	if keys := storedTranscriptKeys(t, dir); len(keys) != 0 {
		t.Fatalf("docs after full sweep: %v", keys)
	}
}

type failingTranscriptStore struct {
	docstore.Store
	mu         sync.Mutex
	failPut    bool
	failDelete bool
}

func (s *failingTranscriptStore) Put(ctx context.Context, key string, data []byte) error {
	s.mu.Lock()
	fail := s.failPut
	s.mu.Unlock()
	if fail {
		return errors.New("injected put failure")
	}
	return s.Store.Put(ctx, key, data)
}

func (s *failingTranscriptStore) Delete(ctx context.Context, key string) error {
	s.mu.Lock()
	fail := s.failDelete
	s.mu.Unlock()
	if fail {
		return errors.New("injected delete failure")
	}
	return s.Store.Delete(ctx, key)
}

func (s *failingTranscriptStore) setFailPut(fail bool) {
	s.mu.Lock()
	s.failPut = fail
	s.mu.Unlock()
}

func (s *failingTranscriptStore) setFailDelete(fail bool) {
	s.mu.Lock()
	s.failDelete = fail
	s.mu.Unlock()
}

func TestTranscriptPersistFailures(t *testing.T) {
	dir := t.TempDir()
	real, err := docstore.Open(config.PersistConfig{Enabled: true, Storage: "file", Path: dir}, config.S3Config{}, transcriptNamespace)
	if err != nil {
		t.Fatalf("open doc store: %v", err)
	}
	stub := &failingTranscriptStore{Store: real}
	previous := openDocStore
	openDocStore = func(config.PersistConfig, config.S3Config, string) (docstore.Store, error) { return stub, nil }
	defer func() { openDocStore = previous }()

	m := startTranscriptModule(t, transcriptPersistConfig(dir, 0))
	stub.setFailPut(true)
	w := performRequest(t, m.handleIngest, http.MethodPost, "/api/v1/transcripts/live/a",
		`{"segments":[{"id":"s1","start_ms":0,"end_ms":1000,"text":"hello"}]}`, "live/a")
	if w.Code != http.StatusOK {
		t.Fatalf("ingest with failing persistence status = %d body=%s", w.Code, w.Body.String())
	}
	if m.status().Persist.LastError == "" {
		t.Fatal("persistence failure was not recorded in status")
	}
	if _, err := m.Transcript("live/a", 0, 0, "", 10); err != nil {
		t.Fatalf("Transcript: %v", err)
	}

	stub.setFailPut(false)
	w = performRequest(t, m.handleIngest, http.MethodPost, "/api/v1/transcripts/live/a",
		`{"segments":[{"id":"s2","start_ms":1000,"end_ms":2000,"text":"world"}]}`, "live/a")
	if w.Code != http.StatusOK {
		t.Fatalf("healing ingest status = %d", w.Code)
	}
	docs, err := openTranscriptDocStore(t, dir).Load(context.Background())
	if err != nil || len(docs) != 1 {
		t.Fatalf("docs after healing ingest: %v err=%v", docs, err)
	}
	var persisted transcriptDoc
	if err := json.Unmarshal(docs[0].Data, &persisted); err != nil || len(persisted.Segments) != 2 {
		t.Fatalf("healed snapshot = %+v err=%v", persisted, err)
	}

	stub.setFailDelete(true)
	w = performRequest(t, m.handleClear, http.MethodDelete, "/api/v1/transcripts/live/a", "", "live/a")
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("clear with failing delete status = %d body=%s", w.Code, w.Body.String())
	}
	if count := m.store.count("live/a"); count != 2 {
		t.Fatalf("failed clear dropped memory segments: %d", count)
	}
}

func TestTranscriptExportAndEraseAPI(t *testing.T) {
	dir := t.TempDir()
	m := startTranscriptModule(t, transcriptPersistConfig(dir, 0))
	for _, key := range []string{"live/b", "live/a"} {
		body := `{"segments":[{"id":"` + key + `-1","start_ms":0,"end_ms":1000,"text":"text ` + key + `"}]}`
		if w := performRequest(t, m.handleIngest, http.MethodPost, "/api/v1/transcripts/"+key, body, key); w.Code != http.StatusOK {
			t.Fatalf("ingest %s status = %d body=%s", key, w.Code, w.Body.String())
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/transcripts/export", nil)
	w := httptest.NewRecorder()
	m.handleExport(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("export status = %d body=%s", w.Code, w.Body.String())
	}
	var exported struct {
		Count       int             `json:"count"`
		Transcripts []transcriptDoc `json:"transcripts"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &exported); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	if exported.Count != 2 || len(exported.Transcripts) != 2 || exported.Transcripts[0].StreamKey != "live/a" || exported.Transcripts[1].StreamKey != "live/b" {
		t.Fatalf("unexpected export: %+v", exported)
	}
	if len(exported.Transcripts[0].Segments) != 1 || exported.Transcripts[0].Segments[0].Text != "text live/a" {
		t.Fatalf("exported segments = %+v", exported.Transcripts[0].Segments)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/transcripts/export?format=ndjson", nil)
	w = httptest.NewRecorder()
	m.handleExport(w, req)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/x-ndjson" {
		t.Fatalf("ndjson export status = %d content-type %q", w.Code, w.Header().Get("Content-Type"))
	}
	if lines := strings.Split(strings.TrimSpace(w.Body.String()), "\n"); len(lines) != 2 {
		t.Fatalf("ndjson lines = %d body=%s", len(lines), w.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/transcripts/export?format=vtt", nil)
	w = httptest.NewRecorder()
	m.handleExport(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid export format status = %d", w.Code)
	}

	if w := performRequest(t, m.handleEraseAll, http.MethodDelete, "/api/v1/transcripts", "", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("erase all without confirm status = %d", w.Code)
	}
	if w := performRequest(t, m.handleEraseAll, http.MethodDelete, "/api/v1/transcripts?confirm=erase_all", "", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"erased":2`) {
		t.Fatalf("erase all status = %d body=%s", w.Code, w.Body.String())
	}
	if st := m.status(); st.Streams != 0 || st.Segments != 0 {
		t.Fatalf("status after erase all: streams=%d segments=%d", st.Streams, st.Segments)
	}
	if keys := storedTranscriptKeys(t, dir); len(keys) != 0 {
		t.Fatalf("docs after erase all: %v", keys)
	}
}

func TestTranscriptPersistEvictionDeletesDocument(t *testing.T) {
	dir := t.TempDir()
	cfg := transcriptPersistConfig(dir, 0)
	cfg.Transcript.MaxStreams = 2
	m := startTranscriptModule(t, cfg)
	for _, key := range []string{"live/a", "live/b", "live/c"} {
		body := `{"segments":[{"start_ms":0,"end_ms":1000,"text":"text"}]}`
		if w := performRequest(t, m.handleIngest, http.MethodPost, "/api/v1/transcripts/"+key, body, key); w.Code != http.StatusOK {
			t.Fatalf("ingest %s status = %d body=%s", key, w.Code, w.Body.String())
		}
	}
	keys := storedTranscriptKeys(t, dir)
	if len(keys) != 2 {
		t.Fatalf("persisted keys = %v, want live/b and live/c", keys)
	}
	for _, key := range keys {
		if key == "live/a" {
			t.Fatalf("evicted stream document survived: %v", keys)
		}
	}
	if _, err := os.ReadDir(dir); err != nil {
		t.Fatalf("read dir: %v", err)
	}
	_ = filepath.Join(dir)
}

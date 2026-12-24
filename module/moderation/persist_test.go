package moderation

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/internal/docstore"
)

func moderationPersistConfig(dir string, retention time.Duration, historySize int) *config.Config {
	cfg := config.Defaults()
	cfg.Moderation.Enabled = true
	cfg.Moderation.StreamPattern = "*"
	cfg.Moderation.Cooldown = 0
	cfg.Moderation.HistorySize = historySize
	cfg.Moderation.Rules = []config.ModerationRule{
		{Type: "moderation", Label: "nsfw", MinScore: 0.8, Action: "event"},
	}
	cfg.Moderation.Persist = config.PersistConfig{
		Enabled:   true,
		Storage:   "file",
		Path:      dir,
		Retention: retention,
	}
	return cfg
}

func startModerationModule(t *testing.T, cfg *config.Config) *Module {
	t.Helper()
	m := NewModule()
	if err := m.Init(core.NewServer(cfg)); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func openModerationDocStore(t *testing.T, dir string) docstore.Store {
	t.Helper()
	store, err := docstore.Open(config.PersistConfig{Enabled: true, Storage: "file", Path: dir}, config.S3Config{}, moderationNamespace)
	if err != nil {
		t.Fatalf("open doc store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func seedModerationHit(t *testing.T, dir string, hit Hit) {
	t.Helper()
	data, err := json.Marshal(hit)
	if err != nil {
		t.Fatalf("marshal hit: %v", err)
	}
	if err := openModerationDocStore(t, dir).Put(context.Background(), hit.ID, data); err != nil {
		t.Fatalf("seed hit: %v", err)
	}
}

func storedModerationHitIDs(t *testing.T, dir string) []string {
	t.Helper()
	docs, err := openModerationDocStore(t, dir).Load(context.Background())
	if err != nil {
		t.Fatalf("load docs: %v", err)
	}
	ids := make([]string, 0, len(docs))
	for _, doc := range docs {
		ids = append(ids, doc.Key)
	}
	sort.Strings(ids)
	return ids
}

func TestModerationHitsPersistAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	cfg := moderationPersistConfig(dir, 0, 8)
	m := startModerationModule(t, cfg)
	runAnalysis(t, m, analysisContext(core.AnalysisEvent{Type: "moderation", Labels: []string{"nsfw"}, Confidence: 0.95, Text: "bad chat"}))
	hits, err := m.ModerationReviews(core.ModerationReviewFilter{Status: "all"})
	if err != nil || len(hits) != 1 {
		t.Fatalf("hits = %+v err=%v", hits, err)
	}
	first := hits[0]
	if _, err := m.ReviewModerationHit(first.ID, "acknowledged", "checking", "alice"); err != nil {
		t.Fatalf("review: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	m2 := startModerationModule(t, cfg)
	st := m2.status()
	if !st.Persist.Enabled || st.Persist.Backend != "file" || st.Persist.Restored != 1 || st.Retained != 1 || st.Open != 0 || st.Reviewed != 1 {
		t.Fatalf("restored status: persist=%+v retained=%d open=%d reviewed=%d", st.Persist, st.Retained, st.Open, st.Reviewed)
	}
	restored, err := m2.ModerationReviews(core.ModerationReviewFilter{Status: "all"})
	if err != nil || len(restored) != 1 {
		t.Fatalf("restored hits = %+v err=%v", restored, err)
	}
	hit := restored[0]
	if hit.ID != first.ID || hit.Status != statusAcknowledged || hit.Reviewer != "alice" || hit.Note != "checking" || hit.ReviewedAt == nil {
		t.Fatalf("restored hit = %+v", hit)
	}
	if hit.StreamKey != "live/test" || hit.Rule != "moderation" || hit.Label != "nsfw" || hit.Text != "bad chat" || hit.Action != "event" || hit.Time.IsZero() {
		t.Fatalf("restored hit fields = %+v", hit)
	}

	// New hits continue after the restored identifier.
	runAnalysis(t, m2, analysisContext(core.AnalysisEvent{Type: "moderation", Labels: []string{"nsfw"}, Confidence: 0.95, Text: "second"}))
	hits, _ = m2.ModerationReviews(core.ModerationReviewFilter{Status: "all"})
	if len(hits) != 2 || hits[0].Text != "second" || hits[0].ID == first.ID {
		t.Fatalf("hits after restart = %+v", hits)
	}
}

func TestModerationPersistSkipsCorruptDocuments(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	seedModerationHit(t, dir, Hit{ID: "1", Time: now, StreamKey: "live/a", Rule: "nsfw", Action: "event", Status: statusOpen})
	store := openModerationDocStore(t, dir)
	mismatch := `{"id":"3","time":"` + now.Format(time.RFC3339) + `","stream_key":"live/a","rule":"nsfw","action":"event","status":"open"}`
	if err := store.Put(context.Background(), "2", []byte(mismatch)); err != nil {
		t.Fatalf("seed mismatch: %v", err)
	}
	if err := store.Put(context.Background(), "4", []byte(`{"id":"4","status":"maybe"}`)); err != nil {
		t.Fatalf("seed invalid: %v", err)
	}
	if err := store.Put(context.Background(), "5", []byte(`{"id":"5","time":"not-a-time"}`)); err != nil {
		t.Fatalf("seed corrupt: %v", err)
	}

	m := startModerationModule(t, moderationPersistConfig(dir, 0, 8))
	st := m.status()
	if st.Persist.Restored != 1 || st.Retained != 1 {
		t.Fatalf("corrupt documents affected restore: %+v retained=%d", st.Persist, st.Retained)
	}
	if st.Persist.LastError == "" {
		t.Fatal("skipped documents were not reported")
	}
	hits := m.hits.snapshot()
	if len(hits) != 1 || hits[0].ID != "1" {
		t.Fatalf("restored hits = %+v", hits)
	}
}

func TestModerationPersistRetentionAndHistoryOnRestore(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	seedModerationHit(t, dir, Hit{ID: "1", Time: now.Add(-2 * time.Hour), StreamKey: "live/old", Rule: "nsfw", Action: "event", Status: statusOpen})
	seedModerationHit(t, dir, Hit{ID: "2", Time: now.Add(-3 * time.Minute), StreamKey: "live/a", Rule: "nsfw", Action: "event", Status: statusOpen})
	seedModerationHit(t, dir, Hit{ID: "3", Time: now.Add(-2 * time.Minute), StreamKey: "live/a", Rule: "nsfw", Action: "event", Status: statusOpen})
	seedModerationHit(t, dir, Hit{ID: "4", Time: now.Add(-1 * time.Minute), StreamKey: "live/a", Rule: "nsfw", Action: "event", Status: statusOpen})

	m := startModerationModule(t, moderationPersistConfig(dir, time.Hour, 2))
	st := m.status()
	if st.Persist.Restored != 2 || st.Persist.Expired != 1 || st.Retained != 2 {
		t.Fatalf("unexpected status: persist=%+v retained=%d", st.Persist, st.Retained)
	}
	hits := m.hits.snapshot()
	if len(hits) != 2 || hits[0].ID != "3" || hits[1].ID != "4" {
		t.Fatalf("restored hits = %+v", hits)
	}
	if ids := storedModerationHitIDs(t, dir); len(ids) != 2 || ids[0] != "3" || ids[1] != "4" {
		t.Fatalf("docs after restore = %v", ids)
	}
}

func TestModerationHistoryEvictionDeletesDocument(t *testing.T) {
	dir := t.TempDir()
	m := startModerationModule(t, moderationPersistConfig(dir, 0, 2))
	for _, text := range []string{"one", "two", "three"} {
		runAnalysis(t, m, analysisContext(core.AnalysisEvent{Type: "moderation", Labels: []string{"nsfw"}, Confidence: 0.95, Text: text}))
	}
	hits := m.hits.snapshot()
	if len(hits) != 2 || hits[0].Text != "two" || hits[1].Text != "three" {
		t.Fatalf("hits = %+v", hits)
	}
	ids := storedModerationHitIDs(t, dir)
	if len(ids) != 2 || ids[0] != hits[0].ID || ids[1] != hits[1].ID {
		t.Fatalf("docs after eviction = %v hits = %+v", ids, hits)
	}
}

func TestModerationPersistSweep(t *testing.T) {
	dir := t.TempDir()
	m := startModerationModule(t, moderationPersistConfig(dir, time.Hour, 8))
	fresh, _ := m.recordHit(Hit{Time: time.Now().UTC(), StreamKey: "live/a", Rule: "nsfw", Action: "event"})
	old, _ := m.recordHit(Hit{Time: time.Now().UTC().Add(-2 * time.Hour), StreamKey: "live/b", Rule: "nsfw", Action: "event"})
	m.sweep()
	if st := m.status(); st.Retained != 1 || st.Persist.Expired != 1 {
		t.Fatalf("status after sweep: retained=%d expired=%d", st.Retained, st.Persist.Expired)
	}
	hits := m.hits.snapshot()
	if len(hits) != 1 || hits[0].ID != fresh.ID {
		t.Fatalf("hits after sweep = %+v", hits)
	}
	if ids := storedModerationHitIDs(t, dir); len(ids) != 1 || ids[0] != fresh.ID || fresh.ID == old.ID {
		t.Fatalf("docs after sweep = %v", ids)
	}
}

type failingModerationStore struct {
	docstore.Store
	mu         sync.Mutex
	failPut    bool
	failDelete bool
	failLoad   bool
}

func (s *failingModerationStore) Put(ctx context.Context, key string, data []byte) error {
	s.mu.Lock()
	fail := s.failPut
	s.mu.Unlock()
	if fail {
		return errors.New("injected put failure")
	}
	return s.Store.Put(ctx, key, data)
}

func (s *failingModerationStore) Delete(ctx context.Context, key string) error {
	s.mu.Lock()
	fail := s.failDelete
	s.mu.Unlock()
	if fail {
		return errors.New("injected delete failure")
	}
	return s.Store.Delete(ctx, key)
}

func (s *failingModerationStore) Load(ctx context.Context) ([]docstore.Doc, error) {
	s.mu.Lock()
	fail := s.failLoad
	s.mu.Unlock()
	if fail {
		return nil, errors.New("injected load failure")
	}
	return s.Store.Load(ctx)
}

func (s *failingModerationStore) set(failPut, failDelete, failLoad bool) {
	s.mu.Lock()
	s.failPut = failPut
	s.failDelete = failDelete
	s.failLoad = failLoad
	s.mu.Unlock()
}

func TestModerationPersistFailure(t *testing.T) {
	dir := t.TempDir()
	real, err := docstore.Open(config.PersistConfig{Enabled: true, Storage: "file", Path: dir}, config.S3Config{}, moderationNamespace)
	if err != nil {
		t.Fatalf("open doc store: %v", err)
	}
	stub := &failingModerationStore{Store: real}
	previous := openDocStore
	openDocStore = func(config.PersistConfig, config.S3Config, string) (docstore.Store, error) { return stub, nil }
	defer func() { openDocStore = previous }()

	m := startModerationModule(t, moderationPersistConfig(dir, 0, 8))

	// New hit persistence is best-effort: the hit stays in memory and the
	// failure is reported through status.
	stub.set(true, false, false)
	hit, _ := m.recordHit(Hit{Time: time.Now().UTC(), StreamKey: "live/a", Rule: "nsfw", Action: "event"})
	if m.hits.len() != 1 || m.status().Persist.LastError == "" {
		t.Fatalf("retained=%d last_error=%q", m.hits.len(), m.status().Persist.LastError)
	}

	// Review persistence fails before memory changes and returns 503.
	_, err = m.ReviewModerationHit(hit.ID, "resolved", "done", "alice")
	if !errors.Is(err, errHitPersist) {
		t.Fatalf("review error = %v", err)
	}
	w := reviewRequest(m.handleReviewUpdate, http.MethodPost, "/api/v1/moderation/reviews/"+hit.ID, `{"status":"resolved"}`, hit.ID, nil)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("review with failing persistence status = %d body=%s", w.Code, w.Body.String())
	}
	current, err := m.hits.get(hit.ID)
	if err != nil || current.Status != statusOpen || current.Reviewer != "" {
		t.Fatalf("failed review mutated memory: %+v err=%v", current, err)
	}
	stub.set(false, false, false)

	if _, err := m.ReviewModerationHit(hit.ID, "acknowledged", "ok", "alice"); err != nil {
		t.Fatalf("review after recovery: %v", err)
	}

	// Delete failures keep memory and storage untouched and return 503.
	stub.set(false, true, false)
	w = reviewRequest(m.handleHitDelete, http.MethodDelete, "/api/v1/moderation/reviews/"+hit.ID, "", hit.ID, nil)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("erase hit with failing delete status = %d body=%s", w.Code, w.Body.String())
	}
	w = reviewRequest(m.handleEraseAllHits, http.MethodDelete, "/api/v1/moderation/reviews?confirm=erase_all", "", "", nil)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("erase all with failing delete status = %d body=%s", w.Code, w.Body.String())
	}
	if m.hits.len() != 1 {
		t.Fatalf("failed erase dropped memory hits: %d", m.hits.len())
	}
	stub.set(false, false, false)

	w = reviewRequest(m.handleEraseAllHits, http.MethodDelete, "/api/v1/moderation/reviews?confirm=erase_all", "", "", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"erased":1`) {
		t.Fatalf("erase all status = %d body=%s", w.Code, w.Body.String())
	}
	if m.hits.len() != 0 {
		t.Fatalf("erase all left %d hits", m.hits.len())
	}
	if ids := storedModerationHitIDs(t, dir); len(ids) != 0 {
		t.Fatalf("docs after erase all = %v", ids)
	}
}

func TestModerationPersistLoadFailureFailsInit(t *testing.T) {
	dir := t.TempDir()
	real, err := docstore.Open(config.PersistConfig{Enabled: true, Storage: "file", Path: dir}, config.S3Config{}, moderationNamespace)
	if err != nil {
		t.Fatalf("open doc store: %v", err)
	}
	stub := &failingModerationStore{Store: real}
	stub.set(false, false, true)
	previous := openDocStore
	openDocStore = func(config.PersistConfig, config.S3Config, string) (docstore.Store, error) { return stub, nil }
	defer func() { openDocStore = previous }()

	m := NewModule()
	if err := m.Init(core.NewServer(moderationPersistConfig(dir, 0, 8))); err == nil {
		t.Fatal("Init succeeded despite a load failure")
	}
	_ = m.Close()
}

func TestModerationExportAndDeleteAPI(t *testing.T) {
	dir := t.TempDir()
	m := startModerationModule(t, moderationPersistConfig(dir, 0, 8))
	first, _ := m.recordHit(Hit{Time: time.Now().UTC(), StreamKey: "live/a", Rule: "nsfw", Action: "event"})
	second, _ := m.recordHit(Hit{Time: time.Now().UTC(), StreamKey: "live/b", Rule: "spam", Action: "event"})

	w := reviewRequest(m.handleExport, http.MethodGet, "/api/v1/moderation/export", "", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("export status = %d body=%s", w.Code, w.Body.String())
	}
	var exported struct {
		Count int   `json:"count"`
		Hits  []Hit `json:"hits"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &exported); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	if exported.Count != 2 || len(exported.Hits) != 2 || exported.Hits[0].ID != first.ID || exported.Hits[1].ID != second.ID {
		t.Fatalf("unexpected export: %+v", exported)
	}

	w = reviewRequest(m.handleExport, http.MethodGet, "/api/v1/moderation/export?format=ndjson", "", "", nil)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/x-ndjson" {
		t.Fatalf("ndjson export status = %d content-type %q", w.Code, w.Header().Get("Content-Type"))
	}
	if lines := strings.Split(strings.TrimSpace(w.Body.String()), "\n"); len(lines) != 2 {
		t.Fatalf("ndjson lines = %d body=%s", len(lines), w.Body.String())
	}

	w = reviewRequest(m.handleExport, http.MethodGet, "/api/v1/moderation/export?format=csv", "", "", nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid export format status = %d", w.Code)
	}

	w = reviewRequest(m.handleHitDelete, http.MethodDelete, "/api/v1/moderation/reviews/"+first.ID, "", first.ID, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"erased":true`) {
		t.Fatalf("erase hit status = %d body=%s", w.Code, w.Body.String())
	}
	if m.hits.len() != 1 {
		t.Fatalf("hits after erase = %d", m.hits.len())
	}
	if ids := storedModerationHitIDs(t, dir); len(ids) != 1 || ids[0] != second.ID {
		t.Fatalf("docs after erase = %v", ids)
	}

	w = reviewRequest(m.handleHitDelete, http.MethodDelete, "/api/v1/moderation/reviews/999", "", "999", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"erased":false`) {
		t.Fatalf("erase missing hit status = %d body=%s", w.Code, w.Body.String())
	}

	w = reviewRequest(m.handleEraseAllHits, http.MethodDelete, "/api/v1/moderation/reviews", "", "", nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("erase all without confirm status = %d", w.Code)
	}
	w = reviewRequest(m.handleEraseAllHits, http.MethodDelete, "/api/v1/moderation/reviews?confirm=erase_all", "", "", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"erased":1`) {
		t.Fatalf("erase all status = %d body=%s", w.Code, w.Body.String())
	}
	if m.hits.len() != 0 {
		t.Fatalf("hits after erase all = %d", m.hits.len())
	}
	if ids := storedModerationHitIDs(t, dir); len(ids) != 0 {
		t.Fatalf("docs after erase all = %v", ids)
	}
}

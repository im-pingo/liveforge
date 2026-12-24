package privacy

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

func privacyPersistConfig(dir, consentDefault string, retention time.Duration) *config.Config {
	cfg := config.Defaults()
	cfg.Privacy.Enabled = true
	cfg.Privacy.Consent.Default = consentDefault
	cfg.Privacy.Consent.Persist = config.PersistConfig{
		Enabled:   true,
		Storage:   "file",
		Path:      dir,
		Retention: retention,
	}
	return cfg
}

func startPrivacyModule(t *testing.T, cfg *config.Config) *Module {
	t.Helper()
	server := core.NewServer(cfg)
	m := NewModule()
	if err := m.Init(server); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func openConsentDocStore(t *testing.T, dir string) docstore.Store {
	t.Helper()
	store, err := docstore.Open(config.PersistConfig{Enabled: true, Storage: "file", Path: dir}, config.S3Config{}, consentNamespace)
	if err != nil {
		t.Fatalf("open doc store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestConsentPersistsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	cfg := privacyPersistConfig(dir, "allow", 0)
	m := startPrivacyModule(t, cfg)
	if _, err := m.SetConsent("live/a", "granted", []string{"transcript"}, "initial grant", "alice"); err != nil {
		t.Fatalf("SetConsent: %v", err)
	}
	if _, err := m.WithdrawConsent("live/b", "subject request", "bob"); err != nil {
		t.Fatalf("WithdrawConsent: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	m2 := startPrivacyModule(t, cfg)
	st := m2.status()
	if st.ConsentRecords != 2 || !st.Persist.Enabled || st.Persist.Backend != "file" || st.Persist.Restored != 2 {
		t.Fatalf("unexpected restored status: %+v", st.Persist)
	}
	granted := m2.ConsentRecord("live/a")
	if granted.Default || granted.Status != core.ConsentStatusGranted || granted.UpdatedBy != "alice" ||
		granted.Note != "initial grant" || len(granted.Purposes) != 1 || granted.Purposes[0] != "transcript" {
		t.Fatalf("granted record not restored: %+v", granted)
	}
	if !m2.ConsentAllowed("live/a", core.ConsentTranscript) || m2.ConsentAllowed("live/a", core.ConsentAnalyze) {
		t.Fatal("restored purposes were not enforced")
	}
	denied := m2.ConsentRecord("live/b")
	if denied.Default || denied.Status != core.ConsentStatusDenied || denied.UpdatedBy != "bob" || denied.Note != "subject request" {
		t.Fatalf("withdrawal not restored: %+v", denied)
	}
	if len(denied.Purposes) != 0 {
		t.Fatalf("withdrawal restored purposes: %v", denied.Purposes)
	}
	if m2.ConsentAllowed("live/b", core.ConsentAnalyze) {
		t.Fatal("restored withdrawal allowed analyze")
	}
}

func TestConsentPersistRetentionOnRestore(t *testing.T) {
	dir := t.TempDir()
	m := startPrivacyModule(t, privacyPersistConfig(dir, "deny", 0))
	base := time.Now().UTC()
	m.now = func() time.Time { return base.Add(-3 * time.Hour) }
	if _, err := m.SetConsent("live/old", "granted", nil, "", "alice"); err != nil {
		t.Fatalf("SetConsent old: %v", err)
	}
	m.now = func() time.Time { return base }
	if _, err := m.SetConsent("live/fresh", "granted", nil, "", "alice"); err != nil {
		t.Fatalf("SetConsent fresh: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	m2 := startPrivacyModule(t, privacyPersistConfig(dir, "deny", time.Hour))
	st := m2.status()
	if st.ConsentRecords != 1 || st.Persist.Restored != 1 || st.Persist.Expired != 1 || st.Persist.Retention != "1h0m0s" {
		t.Fatalf("unexpected status after retention restore: %+v records=%d", st.Persist, st.ConsentRecords)
	}
	if !m2.ConsentRecord("live/old").Default {
		t.Fatal("expired grant survived restart")
	}
	if m2.ConsentAllowed("live/old", core.ConsentAnalyze) {
		t.Fatal("default deny did not apply after the grant expired")
	}
	docs, err := openConsentDocStore(t, dir).Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(docs) != 1 || docs[0].Key != "live/fresh" {
		t.Fatalf("expired document was not deleted: %+v", docs)
	}
}

func TestConsentPersistRetentionPrunesOnWrite(t *testing.T) {
	dir := t.TempDir()
	m := startPrivacyModule(t, privacyPersistConfig(dir, "allow", time.Hour))
	base := time.Now().UTC()
	m.now = func() time.Time { return base.Add(-3 * time.Hour) }
	if _, err := m.SetConsent("live/old", "denied", nil, "", "alice"); err != nil {
		t.Fatalf("SetConsent old: %v", err)
	}
	m.now = func() time.Time { return base }
	if _, err := m.SetConsent("live/new", "granted", nil, "", "alice"); err != nil {
		t.Fatalf("SetConsent new: %v", err)
	}
	if !m.ConsentRecord("live/old").Default {
		t.Fatal("expired denial is still an explicit record")
	}
	if !m.ConsentAllowed("live/old", core.ConsentAnalyze) {
		t.Fatal("default allow did not apply after the denial expired")
	}
	st := m.status()
	if st.ConsentRecords != 1 || st.Persist.Expired != 1 {
		t.Fatalf("unexpected status: %+v records=%d", st.Persist, st.ConsentRecords)
	}
	docs, err := openConsentDocStore(t, dir).Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(docs) != 1 || docs[0].Key != "live/new" {
		t.Fatalf("unexpected persisted documents: %+v", docs)
	}
}

type failingStore struct {
	docstore.Store
	mu         sync.Mutex
	failPut    bool
	failDelete bool
}

func (s *failingStore) Put(ctx context.Context, key string, data []byte) error {
	s.mu.Lock()
	fail := s.failPut
	s.mu.Unlock()
	if fail {
		return errors.New("injected put failure")
	}
	return s.Store.Put(ctx, key, data)
}

func (s *failingStore) Delete(ctx context.Context, key string) error {
	s.mu.Lock()
	fail := s.failDelete
	s.mu.Unlock()
	if fail {
		return errors.New("injected delete failure")
	}
	return s.Store.Delete(ctx, key)
}

func (s *failingStore) setFailPut(fail bool) {
	s.mu.Lock()
	s.failPut = fail
	s.mu.Unlock()
}

func (s *failingStore) setFailDelete(fail bool) {
	s.mu.Lock()
	s.failDelete = fail
	s.mu.Unlock()
}

func TestConsentPersistFailureKeepsMemory(t *testing.T) {
	dir := t.TempDir()
	real, err := docstore.Open(config.PersistConfig{Enabled: true, Storage: "file", Path: dir}, config.S3Config{}, consentNamespace)
	if err != nil {
		t.Fatalf("open doc store: %v", err)
	}
	stub := &failingStore{Store: real}
	previous := openDocStore
	openDocStore = func(config.PersistConfig, config.S3Config, string) (docstore.Store, error) { return stub, nil }
	defer func() { openDocStore = previous }()

	m := startPrivacyModule(t, privacyPersistConfig(dir, "deny", 0))
	if _, err := m.SetConsent("live/a", "granted", nil, "", "alice"); err != nil {
		t.Fatalf("SetConsent: %v", err)
	}
	stub.setFailPut(true)
	if _, err := m.SetConsent("live/a", "denied", nil, "withdraw", "bob"); !errors.Is(err, errConsentPersist) {
		t.Fatalf("SetConsent error = %v, want errConsentPersist", err)
	}
	if m.ConsentRecord("live/a").Status != core.ConsentStatusGranted {
		t.Fatal("failed write changed the in-memory decision")
	}
	if !m.ConsentAllowed("live/a", core.ConsentAnalyze) {
		t.Fatal("failed write dropped the original grant")
	}

	req := httptest.NewRequest(http.MethodPut, "/api/v1/privacy/consent/live/a", strings.NewReader(`{"status":"denied"}`))
	req.SetPathValue("stream_key", "live/a")
	w := httptest.NewRecorder()
	m.handlePutConsent(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("persist failure status = %d body %s", w.Code, w.Body.String())
	}

	stub.setFailPut(false)
	stub.setFailDelete(true)
	if _, err := m.eraseConsent("live/a"); !errors.Is(err, errConsentPersist) {
		t.Fatalf("eraseConsent error = %v, want errConsentPersist", err)
	}
	if m.ConsentRecord("live/a").Default {
		t.Fatal("failed delete removed the in-memory record")
	}
	if m.status().Persist.LastError == "" {
		t.Fatal("persist failure was not recorded in status")
	}
}

func TestConsentPersistRejectsCorruptRecords(t *testing.T) {
	cases := []struct {
		name string
		doc  string
	}{
		{"invalid json", `{`},
		{"mismatched key", `{"stream_key":"live/b","status":"denied","purposes":[],"updated_at":"2026-01-01T00:00:00Z"}`},
		{"invalid status", `{"stream_key":"live/a","status":"maybe","purposes":[],"updated_at":"2026-01-01T00:00:00Z"}`},
		{"invalid purpose", `{"stream_key":"live/a","status":"granted","purposes":["moderation"],"updated_at":"2026-01-01T00:00:00Z"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			store := openConsentDocStore(t, dir)
			if err := store.Put(context.Background(), "live/a", []byte(`{"stream_key":"live/a","status":"denied","purposes":[],"updated_at":"2026-01-01T00:00:00Z"}`)); err != nil {
				t.Fatalf("seed doc: %v", err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatalf("read dir: %v", err)
			}
			for _, entry := range entries {
				if strings.HasSuffix(entry.Name(), ".json") {
					if err := os.WriteFile(filepath.Join(dir, entry.Name()), []byte(tc.doc), 0600); err != nil {
						t.Fatalf("corrupt doc: %v", err)
					}
				}
			}
			cfg := privacyPersistConfig(dir, "deny", 0)
			m := NewModule()
			if err := m.Init(core.NewServer(cfg)); err == nil {
				_ = m.Close()
				t.Fatal("Init accepted a corrupt consent record")
			}
		})
	}
}

func TestConsentListAndEraseAPI(t *testing.T) {
	dir := t.TempDir()
	m := startPrivacyModule(t, privacyPersistConfig(dir, "allow", 0))
	if _, err := m.SetConsent("live/b", "granted", []string{"analyze"}, "", "op"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetConsent("live/a", "denied", nil, "", "op"); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/privacy/consent", nil)
	w := httptest.NewRecorder()
	m.handleListConsent(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("list status = %d body %s", w.Code, w.Body.String())
	}
	var listed struct {
		Count   int                  `json:"count"`
		Records []core.ConsentRecord `json:"records"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if listed.Count != 2 || len(listed.Records) != 2 || listed.Records[0].StreamKey != "live/a" || listed.Records[1].StreamKey != "live/b" {
		t.Fatalf("unexpected list: %+v", listed)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/privacy/consent?format=ndjson", nil)
	w = httptest.NewRecorder()
	m.handleListConsent(w, req)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/x-ndjson" {
		t.Fatalf("ndjson status = %d content-type %q", w.Code, w.Header().Get("Content-Type"))
	}
	lines := strings.Split(strings.TrimSpace(w.Body.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("ndjson lines = %d body %s", len(lines), w.Body.String())
	}
	var first core.ConsentRecord
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil || first.StreamKey != "live/a" {
		t.Fatalf("ndjson first record = %+v err=%v", first, err)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/privacy/consent?format=xml", nil)
	w = httptest.NewRecorder()
	m.handleListConsent(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid format status = %d", w.Code)
	}

	// Erase one record: the explicit record is gone and the store drops it.
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/privacy/consent/live/a?erase=true", nil)
	req.SetPathValue("stream_key", "live/a")
	w = httptest.NewRecorder()
	m.handleDeleteConsent(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"erased":true`) {
		t.Fatalf("erase status = %d body %s", w.Code, w.Body.String())
	}
	if !m.ConsentRecord("live/a").Default {
		t.Fatal("erased record still explicit")
	}
	if docs, err := openConsentDocStore(t, dir).Load(context.Background()); err != nil || len(docs) != 1 || docs[0].Key != "live/b" {
		t.Fatalf("store after erase: docs=%v err=%v", docs, err)
	}

	req = httptest.NewRequest(http.MethodDelete, "/api/v1/privacy/consent/live/a?erase=true", nil)
	req.SetPathValue("stream_key", "live/a")
	w = httptest.NewRecorder()
	m.handleDeleteConsent(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"erased":false`) {
		t.Fatalf("erase missing status = %d body %s", w.Code, w.Body.String())
	}

	req = httptest.NewRequest(http.MethodDelete, "/api/v1/privacy/consent/live/b?erase=maybe", nil)
	req.SetPathValue("stream_key", "live/b")
	w = httptest.NewRecorder()
	m.handleDeleteConsent(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid erase flag status = %d", w.Code)
	}

	// Erase all requires explicit confirmation.
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/privacy/consent", nil)
	w = httptest.NewRecorder()
	m.handleEraseAllConsent(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("erase all without confirm status = %d", w.Code)
	}
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/privacy/consent?confirm=erase_all", nil)
	w = httptest.NewRecorder()
	m.handleEraseAllConsent(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"erased":1`) {
		t.Fatalf("erase all status = %d body %s", w.Code, w.Body.String())
	}
	if m.status().ConsentRecords != 0 {
		t.Fatalf("records after erase all = %d", m.status().ConsentRecords)
	}
	if docs, err := openConsentDocStore(t, dir).Load(context.Background()); err != nil || len(docs) != 0 {
		t.Fatalf("store after erase all: docs=%v err=%v", docs, err)
	}
}

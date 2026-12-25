package docstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/internal/objectstore"
)

func compactJSON(t *testing.T, raw []byte) string {
	t.Helper()
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		t.Fatalf("compact JSON %q: %v", raw, err)
	}
	return buf.String()
}

func TestFileStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(config.PersistConfig{Enabled: true, Path: dir}, config.S3Config{}, "privacy/consent")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()
	if store.Backend() != "file" {
		t.Fatalf("Backend() = %q", store.Backend())
	}
	ctx := context.Background()
	keys := []string{"live/a", "直播/房间 1", strings.Repeat("k", MaxKeyBytes)}
	docs := []string{`{"status":"granted","purposes":["analyze"]}`, `{"text":"hello"}`, `{"n":3}`}
	for i, key := range keys {
		if err = store.Put(ctx, key, []byte(docs[i])); err != nil {
			t.Fatalf("Put(%q): %v", key, err)
		}
	}
	for i, key := range keys {
		doc, ok, getErr := store.Get(ctx, key)
		if getErr != nil || !ok {
			t.Fatalf("Get(%q) ok=%v err=%v", key, ok, getErr)
		}
		if doc.Key != key || compactJSON(t, doc.Data) != compactJSON(t, []byte(docs[i])) {
			t.Fatalf("Get(%q) = %+v", key, doc)
		}
		if doc.ModTime.IsZero() {
			t.Fatalf("Get(%q) modtime is zero", key)
		}
	}
	loaded, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(loaded) != len(keys) {
		t.Fatalf("Load returned %d docs, want %d", len(loaded), len(keys))
	}
	seen := map[string]bool{}
	for _, doc := range loaded {
		seen[doc.Key] = true
	}
	for _, key := range keys {
		if !seen[key] {
			t.Fatalf("Load missing key %q", key)
		}
	}

	if err = store.Put(ctx, "live/a", []byte(`{"status":"denied"}`)); err != nil {
		t.Fatalf("overwrite Put: %v", err)
	}
	doc, ok, err := store.Get(ctx, "live/a")
	if err != nil || !ok || compactJSON(t, doc.Data) != `{"status":"denied"}` {
		t.Fatalf("overwritten Get = %+v ok=%v err=%v", doc, ok, err)
	}

	if err = store.Delete(ctx, "live/a"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok, err = store.Get(ctx, "live/a"); err != nil || ok {
		t.Fatalf("Get after delete ok=%v err=%v", ok, err)
	}
	if err = store.Delete(ctx, "live/a"); err != nil {
		t.Fatalf("Delete missing: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Fatalf("stored file %s mode = %v, want 0600", entry.Name(), info.Mode().Perm())
		}
	}
}

func TestFileStoreRejectsInvalidDocuments(t *testing.T) {
	store, err := Open(config.PersistConfig{Enabled: true, Path: t.TempDir()}, config.S3Config{}, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	cases := []struct {
		name string
		key  string
		data []byte
	}{
		{"empty key", "", []byte(`{}`)},
		{"long key", strings.Repeat("k", MaxKeyBytes+1), []byte(`{}`)},
		{"nul key", "a\x00b", []byte(`{}`)},
		{"invalid JSON", "a", []byte(`{"broken"`)},
		{"empty data", "a", nil},
		{"oversize data", "a", bytes.Repeat([]byte("x"), MaxDocBytes+1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := store.Put(ctx, tc.key, tc.data); err == nil {
				t.Fatal("Put accepted an invalid document")
			}
		})
	}
	if _, _, err := store.Get(ctx, ""); err == nil {
		t.Fatal("Get accepted an empty key")
	}
	if err := store.Delete(ctx, ""); err == nil {
		t.Fatal("Delete accepted an empty key")
	}
}

func TestFileStoreLoadReportsCorruption(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(config.PersistConfig{Enabled: true, Path: dir}, config.S3Config{}, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("ignored"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "nested", docBase("a")), []byte(`{"key":"a","data":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, docBase("a")), []byte(`{"key":"b","data":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(ctx); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("Load error = %v, want key mismatch", err)
	}
	if err := os.WriteFile(filepath.Join(dir, docBase("a")), []byte(`not json`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(ctx); err == nil {
		t.Fatal("Load accepted a corrupt envelope")
	}
	if _, ok, err := store.Get(ctx, "a"); err == nil || ok {
		t.Fatalf("Get on corrupt document ok=%v err=%v", ok, err)
	}
}

func TestOpenDisabledAndNamespaceValidation(t *testing.T) {
	store, err := Open(config.PersistConfig{}, config.S3Config{}, "unused")
	if err != nil || store != nil {
		t.Fatalf("disabled Open = %v, %v", store, err)
	}
	invalid := []string{"", "Upper", "/leading", "trailing/", "a//b", "a/../b", "has space", strings.Repeat("a", maxNamespaceBytes+1)}
	for _, namespace := range invalid {
		if _, err := Open(config.PersistConfig{Enabled: true, Path: t.TempDir()}, config.S3Config{}, namespace); err == nil {
			t.Fatalf("Open accepted namespace %q", namespace)
		}
	}
	if _, err := Open(config.PersistConfig{Enabled: true, Storage: "ftp", Path: t.TempDir()}, config.S3Config{}, "test"); err == nil {
		t.Fatal("Open accepted an unknown storage backend")
	}
	if _, err := Open(config.PersistConfig{Enabled: true}, config.S3Config{}, "test"); err == nil {
		t.Fatal("Open accepted a blank file path")
	}
}

type memObject struct {
	data    []byte
	modTime time.Time
}

type memObjects struct {
	mu    sync.Mutex
	items map[string]memObject
}

func newMemObjects() *memObjects {
	return &memObjects{items: make(map[string]memObject)}
}

func (m *memObjects) Put(_ context.Context, key string, reader io.ReadSeeker, size int64, _ string) (objectstore.Info, error) {
	data, err := io.ReadAll(reader)
	if err != nil {
		return objectstore.Info{}, err
	}
	if int64(len(data)) != size {
		return objectstore.Info{}, errors.New("size mismatch")
	}
	now := time.Now().UTC()
	m.mu.Lock()
	m.items[key] = memObject{data: append([]byte(nil), data...), modTime: now}
	m.mu.Unlock()
	return objectstore.Info{Key: key, Size: size, ModTime: now, ContentType: "application/json"}, nil
}

func (m *memObjects) Open(_ context.Context, key string) (objectstore.ReadSeekCloser, objectstore.Info, error) {
	m.mu.Lock()
	item, ok := m.items[key]
	m.mu.Unlock()
	if !ok {
		return nil, objectstore.Info{}, objectstore.ErrNotFound
	}
	return readSeekCloser{Reader: bytes.NewReader(item.data)}, objectstore.Info{Key: key, Size: int64(len(item.data)), ModTime: item.modTime}, nil
}

func (m *memObjects) Stat(_ context.Context, key string) (objectstore.Info, error) {
	m.mu.Lock()
	item, ok := m.items[key]
	m.mu.Unlock()
	if !ok {
		return objectstore.Info{}, objectstore.ErrNotFound
	}
	return objectstore.Info{Key: key, Size: int64(len(item.data)), ModTime: item.modTime}, nil
}

func (m *memObjects) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	delete(m.items, key)
	m.mu.Unlock()
	return nil
}

func (m *memObjects) List(_ context.Context, prefix string) ([]objectstore.Info, error) {
	prefix = strings.TrimSuffix(prefix, "/")
	if prefix != "" {
		prefix += "/"
	}
	m.mu.Lock()
	keys := make([]string, 0, len(m.items))
	for key := range m.items {
		if strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	out := make([]objectstore.Info, 0, len(keys))
	for _, key := range keys {
		item := m.items[key]
		out = append(out, objectstore.Info{Key: key, Size: int64(len(item.data)), ModTime: item.modTime})
	}
	m.mu.Unlock()
	return out, nil
}

func (m *memObjects) Backend() string { return "memory" }
func (m *memObjects) Close() error    { return nil }

type readSeekCloser struct {
	*bytes.Reader
}

func (readSeekCloser) Close() error { return nil }

func TestS3StoreRoundTrip(t *testing.T) {
	objects := newMemObjects()
	store, err := newS3StoreWithObjects(objects, "transcript")
	if err != nil {
		t.Fatal(err)
	}
	if store.Backend() != "s3" {
		t.Fatalf("Backend() = %q", store.Backend())
	}
	ctx := context.Background()
	if err = store.Put(ctx, "live/a", []byte(`{"segments":[]}`)); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err = store.Put(ctx, "live/b", []byte(`{"segments":[{"text":"hi"}]}`)); err != nil {
		t.Fatalf("Put b: %v", err)
	}
	other, err := newS3StoreWithObjects(objects, "moderation/hits")
	if err != nil {
		t.Fatal(err)
	}
	if err = other.Put(ctx, "live/a", []byte(`{"rule":"nsfw"}`)); err != nil {
		t.Fatalf("Put other: %v", err)
	}

	doc, ok, err := store.Get(ctx, "live/a")
	if err != nil || !ok || compactJSON(t, doc.Data) != `{"segments":[]}` {
		t.Fatalf("Get live/a = %+v ok=%v err=%v", doc, ok, err)
	}
	doc, ok, err = other.Get(ctx, "live/a")
	if err != nil || !ok || compactJSON(t, doc.Data) != `{"rule":"nsfw"}` {
		t.Fatalf("Get other live/a = %+v ok=%v err=%v", doc, ok, err)
	}
	loaded, err := store.Load(ctx)
	if err != nil || len(loaded) != 2 {
		t.Fatalf("Load = %d docs, err=%v", len(loaded), err)
	}
	for _, item := range loaded {
		if !strings.HasPrefix(item.Key, "live/") {
			t.Fatalf("unexpected loaded key %q", item.Key)
		}
	}
	if _, ok, err := store.Get(ctx, "live/missing"); err != nil || ok {
		t.Fatalf("missing Get ok=%v err=%v", ok, err)
	}
	if err := store.Delete(ctx, "live/a"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok, err := store.Get(ctx, "live/a"); err != nil || ok {
		t.Fatalf("Get after delete ok=%v err=%v", ok, err)
	}
	if _, ok, _ := other.Get(ctx, "live/a"); !ok {
		t.Fatal("delete leaked into another namespace")
	}
	if err := store.Put(ctx, "live/a", []byte(`{}`)); err != nil {
		t.Fatalf("Put a again: %v", err)
	}
	corrupt := []byte(`{"key":"live/b","data":{}}`)
	if _, err := objects.Put(ctx, "transcript/"+docBase("live/a"), bytes.NewReader(corrupt), int64(len(corrupt)), "application/json"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(ctx); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("Load error = %v, want key mismatch", err)
	}
}

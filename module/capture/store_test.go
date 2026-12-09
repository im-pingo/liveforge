package capture

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/internal/objectstore"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	store, err := NewStore(t.TempDir(), 2, time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestStorePublishesSnapshotAndServesIt(t *testing.T) {
	store := newTestStore(t)
	artifact, err := store.create(KindSnapshot, "live/test")
	if err != nil {
		t.Fatal(err)
	}
	if artifact.State != StateRunning {
		t.Fatalf("state = %s, want running", artifact.State)
	}
	jpeg := []byte{0xFF, 0xD8, 0xFF, 0xD9}
	if err := store.writeFile(context.Background(), artifact, jpeg); err != nil {
		t.Fatal(err)
	}
	ready, ok := store.get(artifact.ID)
	if !ok || ready.State != StateReady || ready.SizeBytes != int64(len(jpeg)) || ready.ContentType != "image/jpeg" {
		t.Fatalf("artifact = %+v, ok=%v", ready, ok)
	}
	if _, err := os.Stat(filepath.Join(store.Root(), artifact.ID+".jpg")); err != nil {
		t.Fatalf("artifact file: %v", err)
	}
	file, served, ok := store.open(context.Background(), artifact.ID)
	if !ok {
		t.Fatal("open did not return a ready artifact")
	}
	defer file.Close()
	if served.ID != artifact.ID {
		t.Fatalf("served id = %s", served.ID)
	}
}

func TestStoreEvictsOldestCompletedArtifact(t *testing.T) {
	store := newTestStore(t)
	first := mustCreate(t, store, KindSnapshot)
	writeTestArtifact(t, store, first, []byte{0xFF, 0xD8, 0xFF, 0xD9})
	second := mustCreate(t, store, KindSnapshot)
	writeTestArtifact(t, store, second, []byte{0xFF, 0xD8, 0xFF, 0xD9})
	third := mustCreate(t, store, KindSnapshot)

	if _, ok := store.get(first.ID); ok {
		t.Fatal("oldest artifact was not evicted")
	}
	if _, ok := store.get(second.ID); !ok {
		t.Fatal("second artifact was evicted")
	}
	if _, ok := store.get(third.ID); !ok {
		t.Fatal("newest artifact is missing")
	}
}

func TestStoreNeverEvictsRunningArtifact(t *testing.T) {
	store := newTestStore(t)
	running := mustCreate(t, store, KindClip)
	completed := mustCreate(t, store, KindSnapshot)
	writeTestArtifact(t, store, completed, []byte{0xFF, 0xD8, 0xFF, 0xD9})
	third := mustCreate(t, store, KindSnapshot)

	if _, ok := store.get(running.ID); !ok {
		t.Fatal("running artifact was evicted")
	}
	if _, ok := store.get(completed.ID); ok {
		t.Fatal("completed artifact should have been evicted")
	}
	if _, ok := store.get(third.ID); !ok {
		t.Fatal("newest artifact is missing")
	}
}

func TestStoreCleanupRemovesExpiredArtifacts(t *testing.T) {
	store, err := NewStore(t.TempDir(), 8, time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	artifact := mustCreate(t, store, KindSnapshot)
	writeTestArtifact(t, store, artifact, []byte{0xFF, 0xD8, 0xFF, 0xD9})
	time.Sleep(5 * time.Millisecond)
	store.cleanup(time.Now().Add(time.Second))
	if _, ok := store.get(artifact.ID); ok {
		t.Fatal("expired artifact was retained")
	}
	if _, err := os.Stat(filepath.Join(store.Root(), artifact.ID+".jpg")); !os.IsNotExist(err) {
		t.Fatalf("expired artifact file still exists: %v", err)
	}
}

func TestStoreRemoveRefusesRunningArtifact(t *testing.T) {
	store := newTestStore(t)
	artifact := mustCreate(t, store, KindClip)
	if err := store.remove(artifact.ID); err == nil {
		t.Fatal("removing a running artifact should fail")
	}
	if _, ok := store.get(artifact.ID); !ok {
		t.Fatal("running artifact disappeared")
	}
}

func TestArtifactIDValidation(t *testing.T) {
	id, err := newArtifactID()
	if err != nil {
		t.Fatal(err)
	}
	if !validArtifactID(id) {
		t.Fatalf("generated id %q is invalid", id)
	}
	for _, invalid := range []string{"", "cap_", "cap_xyz", "cap_000000000000000g", "../cap_0000000000000000", "cap_00000000000000000"} {
		if validArtifactID(invalid) {
			t.Fatalf("id %q should be invalid", invalid)
		}
	}
}

func TestStoreReapsOrphanedFiles(t *testing.T) {
	root := t.TempDir()
	orphan := filepath.Join(root, "cap_0011223344556677.jpg")
	if err := os.WriteFile(orphan, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(root, "notes.txt")
	if err := os.WriteFile(unrelated, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(orphan, old, old); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(root, 8, time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(orphan); !os.IsNotExist(statErr) {
		t.Fatalf("orphan was not removed: %v", statErr)
	}
	if _, statErr := os.Stat(unrelated); statErr != nil {
		t.Fatalf("unrelated file was removed: %v", statErr)
	}
	if len(store.list(10)) != 0 {
		t.Fatal("orphan files must not create metadata")
	}
}

func TestBoundedErrorTruncates(t *testing.T) {
	message := boundedError(testError(strings.Repeat("x", 1000)))
	if len(message) != 512 {
		t.Fatalf("bounded error length = %d, want 512", len(message))
	}
}

type testError string

func (e testError) Error() string { return string(e) }

func mustCreate(t *testing.T, store *Store, kind ArtifactKind) *Artifact {
	t.Helper()
	artifact, err := store.create(kind, "live/test")
	if err != nil {
		t.Fatal(err)
	}
	return artifact
}

func writeTestArtifact(t *testing.T, store *Store, artifact *Artifact, data []byte) {
	t.Helper()
	if err := store.writeFile(context.Background(), artifact, data); err != nil {
		t.Fatal(err)
	}
}

type memoryObjectStore struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func newMemoryObjectStore() *memoryObjectStore {
	return &memoryObjectStore{objects: make(map[string][]byte)}
}

func (m *memoryObjectStore) Put(_ context.Context, key string, reader io.ReadSeeker, size int64, _ string) (objectstore.Info, error) {
	data, err := io.ReadAll(io.LimitReader(reader, size+1))
	if err != nil {
		return objectstore.Info{}, err
	}
	if int64(len(data)) != size {
		return objectstore.Info{}, errors.New("object size mismatch")
	}
	m.mu.Lock()
	m.objects[key] = data
	m.mu.Unlock()
	return objectstore.Info{Key: key, Size: size}, nil
}

func (m *memoryObjectStore) Open(_ context.Context, key string) (objectstore.ReadSeekCloser, objectstore.Info, error) {
	m.mu.Lock()
	data, ok := m.objects[key]
	m.mu.Unlock()
	if !ok {
		return nil, objectstore.Info{}, objectstore.ErrNotFound
	}
	return &memoryReadCloser{Reader: bytes.NewReader(data)}, objectstore.Info{Key: key, Size: int64(len(data))}, nil
}

func (m *memoryObjectStore) Stat(_ context.Context, key string) (objectstore.Info, error) {
	m.mu.Lock()
	data, ok := m.objects[key]
	m.mu.Unlock()
	if !ok {
		return objectstore.Info{}, objectstore.ErrNotFound
	}
	return objectstore.Info{Key: key, Size: int64(len(data))}, nil
}

func (m *memoryObjectStore) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	delete(m.objects, key)
	m.mu.Unlock()
	return nil
}

func (m *memoryObjectStore) List(_ context.Context, prefix string) ([]objectstore.Info, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	items := make([]objectstore.Info, 0, len(m.objects))
	for key, data := range m.objects {
		if strings.HasPrefix(key, prefix) {
			items = append(items, objectstore.Info{Key: key, Size: int64(len(data))})
		}
	}
	return items, nil
}

func (m *memoryObjectStore) Backend() string { return "memory" }
func (m *memoryObjectStore) Close() error    { return nil }

type memoryReadCloser struct{ *bytes.Reader }

func (memoryReadCloser) Close() error { return nil }

func TestStoreUploadsToObjectBackend(t *testing.T) {
	objects := newMemoryObjectStore()
	store, err := NewStore(t.TempDir(), 4, time.Hour, objects)
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := store.create(KindSnapshot, "live/test")
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("jpeg-bytes")
	if writeErr := store.writeFile(context.Background(), artifact, data); writeErr != nil {
		t.Fatal(writeErr)
	}
	if _, statErr := os.Stat(artifact.path); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("local staging file still exists: %v", statErr)
	}
	key := artifactObjectKey(artifact.ID, artifact.Kind)
	objects.mu.Lock()
	_, stored := objects.objects[key]
	objects.mu.Unlock()
	if !stored {
		t.Fatalf("object %q was not uploaded", key)
	}

	reader, ready, ok := store.open(context.Background(), artifact.ID)
	if !ok {
		t.Fatal("remote object was not served")
	}
	defer reader.Close()
	served, err := io.ReadAll(reader)
	if err != nil || !bytes.Equal(served, data) {
		t.Fatalf("served = %q, err = %v", served, err)
	}
	if ready.SizeBytes != int64(len(data)) || ready.State != StateReady {
		t.Fatalf("artifact = %+v", ready)
	}

	if err := store.remove(artifact.ID); err != nil {
		t.Fatal(err)
	}
	objects.mu.Lock()
	_, remains := objects.objects[key]
	objects.mu.Unlock()
	if remains {
		t.Fatal("object remained after remove")
	}
}

package record

import (
	"bytes"
	"context"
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
	"github.com/im-pingo/liveforge/pkg/avframe"
)

type fakeObject struct {
	data        []byte
	contentType string
	modTime     time.Time
}

type fakeObjects struct {
	mu       sync.Mutex
	items    map[string]fakeObject
	putErr   error
	listErr  error
	putCalls int
}

func newFakeObjects() *fakeObjects {
	return &fakeObjects{items: make(map[string]fakeObject)}
}

func (f *fakeObjects) Put(_ context.Context, key string, reader io.ReadSeeker, size int64, contentType string) (objectstore.Info, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.putCalls++
	if f.putErr != nil {
		return objectstore.Info{}, f.putErr
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return objectstore.Info{}, err
	}
	if int64(len(data)) != size {
		return objectstore.Info{}, errors.New("size mismatch")
	}
	now := time.Now().UTC()
	f.items[key] = fakeObject{data: append([]byte(nil), data...), contentType: contentType, modTime: now}
	return objectstore.Info{Key: key, Size: size, ModTime: now, ContentType: contentType}, nil
}

func (f *fakeObjects) Open(_ context.Context, key string) (objectstore.ReadSeekCloser, objectstore.Info, error) {
	f.mu.Lock()
	item, ok := f.items[key]
	f.mu.Unlock()
	if !ok {
		return nil, objectstore.Info{}, objectstore.ErrNotFound
	}
	return fakeReadSeekCloser{Reader: bytes.NewReader(item.data)}, objectstore.Info{
		Key: key, Size: int64(len(item.data)), ModTime: item.modTime, ContentType: item.contentType,
	}, nil
}

func (f *fakeObjects) Stat(_ context.Context, key string) (objectstore.Info, error) {
	f.mu.Lock()
	item, ok := f.items[key]
	f.mu.Unlock()
	if !ok {
		return objectstore.Info{}, objectstore.ErrNotFound
	}
	return objectstore.Info{Key: key, Size: int64(len(item.data)), ModTime: item.modTime, ContentType: item.contentType}, nil
}

func (f *fakeObjects) Delete(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.items[key]; !ok {
		return objectstore.ErrNotFound
	}
	delete(f.items, key)
	return nil
}

func (f *fakeObjects) List(_ context.Context, prefix string) ([]objectstore.Info, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	prefix = strings.TrimSuffix(prefix, "/")
	if prefix != "" {
		prefix += "/"
	}
	keys := make([]string, 0, len(f.items))
	for key := range f.items {
		if strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	items := make([]objectstore.Info, 0, len(keys))
	for _, key := range keys {
		item := f.items[key]
		items = append(items, objectstore.Info{Key: key, Size: int64(len(item.data)), ModTime: item.modTime, ContentType: item.contentType})
	}
	return items, nil
}

func (f *fakeObjects) Backend() string { return "s3" }
func (f *fakeObjects) Close() error    { return nil }

func (f *fakeObjects) keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	keys := make([]string, 0, len(f.items))
	for key := range f.items {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func (f *fakeObjects) get(t *testing.T, key string) string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	item, ok := f.items[key]
	if !ok {
		t.Fatalf("object %q missing; have %v", key, sortedKeys(f.items))
	}
	return string(item.data)
}

func sortedKeys(items map[string]fakeObject) []string {
	keys := make([]string, 0, len(items))
	for key := range items {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

type fakeReadSeekCloser struct {
	*bytes.Reader
}

func (fakeReadSeekCloser) Close() error { return nil }

func newTestS3Storage(t *testing.T) (*S3Storage, *fakeObjects, string) {
	t.Helper()
	stagingRoot := filepath.Join(t.TempDir(), ".spool")
	staging, err := NewLocalStorage(stagingRoot)
	if err != nil {
		t.Fatal(err)
	}
	objects := newFakeObjects()
	storage, err := NewS3Storage(staging, objects)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = storage.Close() })
	return storage, objects, stagingRoot
}

func TestS3StorageLifecycle(t *testing.T) {
	storage, objects, stagingRoot := newTestS3Storage(t)
	ctx := context.Background()

	object, err := storage.Create(ctx, "live/cam/record.mp4", RecordingInfo{
		StreamKey: "live/cam",
		Format:    "mp4",
		StartedAt: time.Unix(100, 0).UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if object.Name() != "live/cam/record.mp4.partial" {
		t.Fatalf("object name = %q", object.Name())
	}
	if _, err = object.Write([]byte("recording")); err != nil {
		t.Fatal(err)
	}
	if len(objects.keys()) != 0 {
		t.Fatalf("objects visible before completion: %v", objects.keys())
	}
	if _, err = os.Stat(filepath.Join(stagingRoot, "live/cam/record.mp4")); !os.IsNotExist(err) {
		t.Fatalf("staged final file visible before completion: %v", err)
	}

	completed, err := object.Complete(ctx, RecordingInfo{DurationSec: 1})
	if err != nil {
		t.Fatal(err)
	}
	if completed.ID != "live/cam/record.mp4" || completed.State != RecordingCompleted || completed.Size != 9 {
		t.Fatalf("completed = %+v", completed)
	}
	if got := objects.get(t, "live/cam/record.mp4"); got != "recording" {
		t.Fatalf("uploaded data = %q", got)
	}
	if got := objects.get(t, "live/cam/record.mp4"+metadataSuffix); !strings.Contains(got, `"stream_key":"live/cam"`) || !strings.Contains(got, `"state":"completed"`) {
		t.Fatalf("uploaded metadata = %s", got)
	}
	if entries, readErr := os.ReadDir(filepath.Join(stagingRoot, "live/cam")); readErr != nil || len(entries) != 0 {
		t.Fatalf("staging not cleaned: entries=%v err=%v", entries, readErr)
	}

	items, err := storage.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ID != completed.ID || items[0].StreamKey != "live/cam" {
		t.Fatalf("list = %+v", items)
	}
	got, err := storage.Stat(ctx, completed.ID)
	if err != nil || got.StreamKey != "live/cam" || got.DurationSec != 1 {
		t.Fatalf("stat = %+v, %v", got, err)
	}

	reader, info, err := storage.Open(ctx, completed.ID)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil || string(data) != "recording" || info.ID != completed.ID {
		t.Fatalf("open data=%q info=%+v err=%v", data, info, err)
	}

	if err := storage.Delete(ctx, completed.ID); err != nil {
		t.Fatal(err)
	}
	if keys := objects.keys(); len(keys) != 0 {
		t.Fatalf("objects left after delete: %v", keys)
	}
	if _, err := storage.Stat(ctx, completed.ID); !errors.Is(err, ErrRecordingNotFound) {
		t.Fatalf("stat after delete = %v", err)
	}
}

func TestS3StorageFailPreservesObject(t *testing.T) {
	storage, objects, _ := newTestS3Storage(t)
	ctx := context.Background()

	object, err := storage.Create(ctx, "live/cam/broken.flv", RecordingInfo{StreamKey: "live/cam", Format: "flv"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = object.Write([]byte("partial")); err != nil {
		t.Fatal(err)
	}
	info, err := object.Fail(ctx, errors.New("encoder stopped"))
	if err != nil {
		t.Fatal(err)
	}
	if info.ID != "live/cam/broken.flv.failed" || info.State != RecordingFailed || info.Error != "encoder stopped" {
		t.Fatalf("failed info = %+v", info)
	}
	if got := objects.get(t, "live/cam/broken.flv.failed"); got != "partial" {
		t.Fatalf("failed object = %q", got)
	}
	if got := objects.get(t, "live/cam/broken.flv.failed"+metadataSuffix); !strings.Contains(got, `"state":"failed"`) {
		t.Fatalf("failed metadata = %s", got)
	}
	items, err := storage.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ID != "live/cam/broken.flv.failed" || items[0].State != RecordingFailed {
		t.Fatalf("list = %+v", items)
	}
	reader, _, err := storage.Open(ctx, items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	_ = reader.Close()
}

func TestS3StorageTSPlaybackSidecars(t *testing.T) {
	storage, objects, _ := newTestS3Storage(t)
	ctx := context.Background()
	// record.segment.duration also drives wall-clock file rotation, so keep it
	// far above the test runtime; the first TS sidecar segment opens on the
	// first frame regardless of the duration.
	cfg := config.RecordConfig{Format: "ts", Segment: config.SegmentConfig{Duration: time.Minute}}
	writer, err := newFileWriterWithStorage("live/tscam", cfg, storage, "live/tscam/rec.ts", nil)
	if err != nil {
		t.Fatal(err)
	}
	writer.SetExpectedTracks(avframe.CodecH264, avframe.CodecAAC)
	for _, frame := range append(rotationSequenceHeaders(), rotationMediaFrames(0)...) {
		if err = writer.WriteFrame(frame); err != nil {
			t.Fatal(err)
		}
	}
	if err = writer.CloseWithError(nil); err != nil {
		t.Fatal(err)
	}
	keys := objects.keys()
	var playlist, segment string
	for _, key := range keys {
		switch {
		case strings.HasSuffix(key, ".m3u8"):
			playlist = key
		case strings.HasSuffix(key, ".segment_00000.ts"):
			segment = key
		}
	}
	if playlist != "live/tscam/rec.ts.m3u8" || segment != "live/tscam/rec.ts.segment_00000.ts" {
		t.Fatalf("ts objects = %v", keys)
	}
	if got := objects.get(t, playlist); !strings.Contains(got, "rec.ts.segment_00000.ts") {
		t.Fatalf("playlist = %q", got)
	}
	if got := objects.get(t, segment); len(got) == 0 {
		t.Fatal("empty ts segment")
	}

	items, err := storage.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ID != "live/tscam/rec.ts" || items[0].State != RecordingCompleted {
		t.Fatalf("list = %+v", items)
	}
	if err := storage.Delete(ctx, "live/tscam/rec.ts"); err != nil {
		t.Fatal(err)
	}
	if keys := objects.keys(); len(keys) != 0 {
		t.Fatalf("objects left after ts delete: %v", keys)
	}
}

func TestS3StorageUploadFailureKeepsStagingAndRecovers(t *testing.T) {
	storage, objects, stagingRoot := newTestS3Storage(t)
	ctx := context.Background()

	object, err := storage.Create(ctx, "live/cam/retry.mp4", RecordingInfo{StreamKey: "live/cam", Format: "mp4"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = object.Write([]byte("retry-data")); err != nil {
		t.Fatal(err)
	}
	objects.putErr = errors.New("s3 unavailable")
	if _, err = object.Complete(ctx, RecordingInfo{DurationSec: 2}); err == nil {
		t.Fatal("Complete succeeded while object store was failing")
	}
	if _, err = os.Stat(filepath.Join(stagingRoot, "live/cam/retry.mp4")); err != nil {
		t.Fatalf("staged file removed after failed upload: %v", err)
	}
	items, err := storage.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("list while upload failed = %+v", items)
	}

	objects.putErr = nil
	storage.recoverStaging(ctx)
	if got := objects.get(t, "live/cam/retry.mp4"); got != "retry-data" {
		t.Fatalf("recovered data = %q", got)
	}
	if _, err = os.Stat(filepath.Join(stagingRoot, "live/cam/retry.mp4")); !os.IsNotExist(err) {
		t.Fatalf("staged file kept after recovery: %v", err)
	}
	items, err = storage.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ID != "live/cam/retry.mp4" {
		t.Fatalf("list after recovery = %+v", items)
	}
}

func TestS3StorageHealth(t *testing.T) {
	storage, objects, _ := newTestS3Storage(t)
	ctx := context.Background()
	health := storage.Health(ctx)
	if !health.Healthy || health.Backend != "s3" || health.Error != "" {
		t.Fatalf("health = %+v", health)
	}
	objects.listErr = errors.New("access denied")
	health = storage.Health(ctx)
	if health.Healthy || !strings.Contains(health.Error, "access denied") {
		t.Fatalf("unhealthy = %+v", health)
	}
}

func TestS3StorageRejectsInvalidIDs(t *testing.T) {
	storage, _, _ := newTestS3Storage(t)
	ctx := context.Background()
	for _, id := range []string{"", "../escape.mp4", "/abs.mp4"} {
		if _, err := storage.Create(ctx, id, RecordingInfo{}); !errors.Is(err, ErrInvalidRecordingID) {
			t.Fatalf("Create(%q) = %v", id, err)
		}
		if _, err := storage.Stat(ctx, id); !errors.Is(err, ErrInvalidRecordingID) {
			t.Fatalf("Stat(%q) = %v", id, err)
		}
	}
	if _, _, err := storage.Open(ctx, "live/cam/missing.mp4"); !errors.Is(err, ErrRecordingNotFound) {
		t.Fatalf("Open missing = %v", err)
	}
	if err := storage.Delete(ctx, "live/cam/missing.mp4"); !errors.Is(err, ErrRecordingNotFound) {
		t.Fatalf("Delete missing = %v", err)
	}
}

func TestNewStorageForConfigSelectsS3Backend(t *testing.T) {
	t.Setenv("LIVEFORGE_TEST_S3_KEY", "key")
	t.Setenv("LIVEFORGE_TEST_S3_SECRET", "secret")
	root := t.TempDir()
	storage, template, err := newStorageForConfig(config.RecordConfig{
		Storage: "s3",
		Format:  "fmp4",
		Path:    filepath.Join(root, "{stream_key}", "{date}_{time}.{ext}"),
	}, config.S3Config{
		Endpoint:     "http://127.0.0.1:9000",
		Bucket:       "recordings",
		AccessKeyEnv: "LIVEFORGE_TEST_S3_KEY",
		SecretKeyEnv: "LIVEFORGE_TEST_S3_SECRET",
		PathStyle:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = closeRecordStorage(storage) }()
	s3, ok := storage.(*S3Storage)
	if !ok {
		t.Fatalf("storage = %T, want *S3Storage", storage)
	}
	if template != "{stream_key}/{date}_{time}.{ext}" {
		t.Fatalf("template = %q", template)
	}
	wantRoot, err := filepath.EvalSymlinks(filepath.Join(root, ".spool"))
	if err != nil {
		t.Fatal(err)
	}
	if s3.Root() != wantRoot {
		t.Fatalf("staging root = %q, want %q", s3.Root(), wantRoot)
	}
	if s3.Backend() != "s3" {
		t.Fatalf("backend = %q", s3.Backend())
	}
}

func TestNewStorageForConfigS3RequiresObjectStoreConfig(t *testing.T) {
	if _, _, err := newStorageForConfig(config.RecordConfig{Storage: "s3"}, config.S3Config{}); err == nil {
		t.Fatal("s3 record storage accepted an empty storage.s3 configuration")
	}
	if _, _, err := newStorageForConfig(config.RecordConfig{Enabled: true, Storage: "gcs"}, config.S3Config{}); err == nil {
		t.Fatal("record storage accepted an unknown backend")
	}
}

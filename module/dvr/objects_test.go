package dvr

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/internal/objectstore"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

type dvrTestObject struct {
	data        []byte
	contentType string
	modTime     time.Time
}

type dvrTestObjects struct {
	mu         sync.Mutex
	items      map[string]dvrTestObject
	putErr     error
	listErr    error
	deleteErr  error
	putCalls   int
	putEntered chan struct{}
	putRelease chan struct{}
}

func newDVRTestObjects() *dvrTestObjects {
	return &dvrTestObjects{items: make(map[string]dvrTestObject)}
}

func (f *dvrTestObjects) Put(_ context.Context, key string, reader io.ReadSeeker, size int64, contentType string) (objectstore.Info, error) {
	f.mu.Lock()
	f.putCalls++
	entered, release := f.putEntered, f.putRelease
	f.mu.Unlock()
	if entered != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
	}
	if release != nil {
		<-release
	}
	f.mu.Lock()
	defer f.mu.Unlock()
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
	f.items[key] = dvrTestObject{data: append([]byte(nil), data...), contentType: contentType, modTime: now}
	return objectstore.Info{Key: key, Size: size, ModTime: now, ContentType: contentType}, nil
}

func (f *dvrTestObjects) Open(_ context.Context, key string) (objectstore.ReadSeekCloser, objectstore.Info, error) {
	f.mu.Lock()
	item, ok := f.items[key]
	f.mu.Unlock()
	if !ok {
		return nil, objectstore.Info{}, objectstore.ErrNotFound
	}
	return &dvrTestReader{Reader: bytes.NewReader(item.data)}, objectstore.Info{
		Key: key, Size: int64(len(item.data)), ModTime: item.modTime, ContentType: item.contentType,
	}, nil
}

func (f *dvrTestObjects) Stat(_ context.Context, key string) (objectstore.Info, error) {
	f.mu.Lock()
	item, ok := f.items[key]
	f.mu.Unlock()
	if !ok {
		return objectstore.Info{}, objectstore.ErrNotFound
	}
	return objectstore.Info{Key: key, Size: int64(len(item.data)), ModTime: item.modTime, ContentType: item.contentType}, nil
}

func (f *dvrTestObjects) Delete(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return f.deleteErr
	}
	if _, ok := f.items[key]; !ok {
		return objectstore.ErrNotFound
	}
	delete(f.items, key)
	return nil
}

func (f *dvrTestObjects) List(_ context.Context, prefix string) ([]objectstore.Info, error) {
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

func (f *dvrTestObjects) Backend() string { return "s3" }
func (f *dvrTestObjects) Close() error    { return nil }

func (f *dvrTestObjects) put(key string, data []byte, modTime time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.items[key] = dvrTestObject{data: append([]byte(nil), data...), contentType: dvrSegmentContentType, modTime: modTime}
}

func (f *dvrTestObjects) keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	keys := make([]string, 0, len(f.items))
	for key := range f.items {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func (f *dvrTestObjects) get(t *testing.T, key string) []byte {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	item, ok := f.items[key]
	if !ok {
		t.Fatalf("object %q missing; have %v", key, f.keysLocked())
	}
	return append([]byte(nil), item.data...)
}

func (f *dvrTestObjects) keysLocked() []string {
	keys := make([]string, 0, len(f.items))
	for key := range f.items {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

type dvrTestReader struct {
	*bytes.Reader
}

func (r *dvrTestReader) Close() error { return nil }

func newTestDVRS3Storage(t *testing.T, pathTemplate string, objects *dvrTestObjects) *dvrStorage {
	t.Helper()
	storage, err := newDVRStorage(pathTemplate)
	if err != nil {
		t.Fatal(err)
	}
	storage.objects = newDVRObjectStore(objects)
	t.Cleanup(func() { _ = storage.Close() })
	return storage
}

func newDVRS3TestSession(t *testing.T, storage *dvrStorage, pathTemplate, streamKey string) (*Session, *core.Stream) {
	t.Helper()
	hub := core.NewStreamHub(config.StreamConfig{RingBufferSize: 16}, config.LimitsConfig{}, core.NewEventBus())
	stream, err := hub.GetOrCreate(streamKey)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DVRConfig{Path: pathTemplate, SegmentDuration: 4 * time.Second}
	session, err := newSessionWithStorage(streamKey, stream, stream.StartupSnapshot(), cfg, nil, 0, nil, storage, nil)
	if err != nil {
		t.Fatal(err)
	}
	return session, stream
}

func writeDVRTestKeyframe(session *Session) {
	session.processFrame(&avframe.AVFrame{
		MediaType: avframe.MediaTypeVideo,
		Codec:     avframe.CodecH264,
		FrameType: avframe.FrameTypeKeyframe,
		Payload:   []byte{1, 2, 3},
	})
}

func TestDVRS3UploadsFinalizedSegmentAndServesFromObjectStore(t *testing.T) {
	dir := t.TempDir()
	pathTemplate := filepath.Join(dir, "{stream_key}")
	objects := newDVRTestObjects()
	storage := newTestDVRS3Storage(t, pathTemplate, objects)
	session, _ := newDVRS3TestSession(t, storage, pathTemplate, "live/cam")

	writeDVRTestKeyframe(session)
	session.closeSegment(false)
	session.uploadWG.Wait()

	segments := session.Index().Segments()
	if len(segments) != 1 || segments[0].Filename != "seg_000000.ts" {
		t.Fatalf("segments = %+v", segments)
	}
	key := "dvr/live/cam/seg_000000.ts"
	keys := objects.keys()
	if len(keys) != 1 || keys[0] != key {
		t.Fatalf("objects = %v, want [%s]", keys, key)
	}
	body := objects.get(t, key)
	if len(body) == 0 {
		t.Fatal("uploaded segment is empty")
	}
	if _, err := os.Stat(filepath.Join(resolvePath(pathTemplate, "live/cam"), "seg_000000.ts")); !os.IsNotExist(err) {
		t.Fatalf("local staging file still present after upload: %v", err)
	}
	reader, modTime, err := session.openIndexedSegment(context.Background(), segments[0])
	if err != nil {
		t.Fatal(err)
	}
	data, readErr := io.ReadAll(reader)
	_ = reader.Close()
	if readErr != nil || !bytes.Equal(data, body) {
		t.Fatalf("remote segment data=%q err=%v, want %q", data, readErr, body)
	}
	if modTime.IsZero() {
		t.Fatal("remote segment mod time is zero")
	}
}

func TestDVRS3MediaRouteServesRemoteSegmentWithRange(t *testing.T) {
	t.Setenv("LIVEFORGE_TEST_S3_KEY", "key")
	t.Setenv("LIVEFORGE_TEST_S3_SECRET", "secret")
	cfg := config.Defaults()
	cfg.Server.DrainTimeout = time.Second
	cfg.DVR.Enabled = true
	cfg.DVR.Listen = "127.0.0.1:0"
	cfg.DVR.Path = filepath.Join(t.TempDir(), "{stream_key}")
	cfg.DVR.Storage = "s3"
	cfg.Storage.S3 = config.S3Config{
		Endpoint:     "http://127.0.0.1:9000",
		Bucket:       "dvr",
		AccessKeyEnv: "LIVEFORGE_TEST_S3_KEY",
		SecretKeyEnv: "LIVEFORGE_TEST_S3_SECRET",
		PathStyle:    true,
	}
	server := core.NewServer(cfg)
	module := NewModule()
	server.RegisterModule(module)
	if err := initDVRRouteServer(server); err != nil {
		shutdownDVRRouteServer(t, server)
		t.Fatalf("init DVR server: %v", err)
	}
	t.Cleanup(func() { shutdownDVRRouteServer(t, server) })
	storage, ok := module.storage.(*dvrStorage)
	if !ok || storage.objects == nil || storage.objects.Backend() != "s3" {
		t.Fatalf("module storage = %#v, want s3 object backend", module.storage)
	}
	objects := newDVRTestObjects()
	original := storage.objects
	storage.objects = newDVRObjectStore(objects)
	t.Cleanup(func() { _ = original.Close() })

	stream, err := server.StreamHub().GetOrCreate("live/camera")
	if err != nil {
		t.Fatal(err)
	}
	session, err := newSessionWithStorage("live/camera", stream, stream.StartupSnapshot(), module.Policy(), nil, 0, &module.metrics, module.storage, nil)
	if err != nil {
		t.Fatal(err)
	}
	writeDVRTestKeyframe(session)
	session.closeSegment(false)
	session.uploadWG.Wait()
	session.finish()
	module.mu.Lock()
	module.sessions["live/camera"] = session
	module.mu.Unlock()

	baseURL := "http://" + module.listener.Addr().String()
	client := &http.Client{Timeout: time.Second}
	playlist := getDVRRoute(t, client, baseURL+"/dvr/live/camera.m3u8")
	if playlist.status != http.StatusOK || !strings.Contains(playlist.body, "camera/seg_000000.ts") {
		t.Fatalf("playlist status=%d body=%q", playlist.status, playlist.body)
	}
	remote := objects.get(t, "dvr/live/camera/seg_000000.ts")
	segment := getDVRRoute(t, client, baseURL+"/dvr/live/camera/seg_000000.ts")
	if segment.status != http.StatusOK || segment.body != string(remote) {
		t.Fatalf("segment status=%d body=%q, want %q", segment.status, segment.body, remote)
	}

	req, err := http.NewRequest(http.MethodGet, baseURL+"/dvr/live/camera/seg_000000.ts", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Range", "bytes=0-2")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	partial, readErr := io.ReadAll(resp.Body)
	resp.Body.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if resp.StatusCode != http.StatusPartialContent || string(partial) != string(remote[:3]) {
		t.Fatalf("range status=%d body=%q, want 206 %q", resp.StatusCode, partial, remote[:3])
	}
}

func TestDVRS3RestartRebuildsIndexFromObjectStore(t *testing.T) {
	dir := t.TempDir()
	pathTemplate := filepath.Join(dir, "{stream_key}")
	objects := newDVRTestObjects()
	now := time.Now().UTC()
	objects.put("dvr/live/cam/seg_000001.ts", []byte("one"), now.Add(-2*time.Minute))
	objects.put("dvr/live/cam/seg_000002.ts", []byte("two"), now.Add(-time.Minute))
	objects.put("dvr/live/cam/notes.txt", []byte("ignore"), now)
	objects.put("dvr/live/cam2/seg_000009.ts", []byte("other"), now)
	storage := newTestDVRS3Storage(t, pathTemplate, objects)

	session, _ := newDVRS3TestSession(t, storage, pathTemplate, "live/cam")
	segments := session.Index().Segments()
	if len(segments) != 2 || segments[0].SeqNum != 1 || segments[1].SeqNum != 2 {
		t.Fatalf("rebuilt segments = %+v, want sequences [1 2]", segments)
	}
	if segments[0].Size != 3 || segments[0].Filename != "seg_000001.ts" {
		t.Fatalf("rebuilt segment = %+v", segments[0])
	}

	writeDVRTestKeyframe(session)
	session.closeSegment(false)
	session.uploadWG.Wait()
	last, ok := session.Index().Last()
	if !ok || last.SeqNum != 3 {
		t.Fatalf("new segment after restart = %+v, want sequence 3", last)
	}
	if _, err := os.Stat(filepath.Join(resolvePath(pathTemplate, "live/cam"), "seg_000003.ts")); !os.IsNotExist(err) {
		t.Fatalf("new segment was not uploaded and removed locally: %v", err)
	}
}

func TestDVRS3UploadFailureKeepsLocalAndRetriesAfterRestart(t *testing.T) {
	dir := t.TempDir()
	pathTemplate := filepath.Join(dir, "{stream_key}")
	objects := newDVRTestObjects()
	objects.putErr = errors.New("s3 down")
	storage := newTestDVRS3Storage(t, pathTemplate, objects)
	session, stream := newDVRS3TestSession(t, storage, pathTemplate, "live/cam")

	writeDVRTestKeyframe(session)
	session.closeSegment(false)
	session.uploadWG.Wait()

	status := session.Status()
	if status.Metrics.UploadFailures != 1 || status.LastError == "" {
		t.Fatalf("status after failed upload = %+v", status)
	}
	if len(objects.keys()) != 0 {
		t.Fatalf("objects after failed upload = %v", objects.keys())
	}
	localPath := filepath.Join(resolvePath(pathTemplate, "live/cam"), "seg_000000.ts")
	localData, err := os.ReadFile(localPath)
	if err != nil {
		t.Fatalf("local fallback segment missing: %v", err)
	}
	segment, ok := session.Index().SegmentBySeqNum(0)
	if !ok {
		t.Fatal("segment missing from index after failed upload")
	}
	reader, _, err := session.openIndexedSegment(context.Background(), segment)
	if err != nil {
		t.Fatalf("local fallback open: %v", err)
	}
	data, readErr := io.ReadAll(reader)
	_ = reader.Close()
	if readErr != nil || !bytes.Equal(data, localData) {
		t.Fatalf("local fallback data=%q err=%v, want %q", data, readErr, localData)
	}

	objects.mu.Lock()
	objects.putErr = nil
	objects.mu.Unlock()
	restarted, err := newSessionWithStorage("live/cam", stream, stream.StartupSnapshot(), config.DVRConfig{Path: pathTemplate}, nil, 0, nil, storage, nil)
	if err != nil {
		t.Fatal(err)
	}
	restarted.uploadWG.Wait()
	if keys := objects.keys(); len(keys) != 1 || keys[0] != "dvr/live/cam/seg_000000.ts" {
		t.Fatalf("objects after restart recovery = %v", keys)
	}
	if _, err := os.Stat(localPath); !os.IsNotExist(err) {
		t.Fatalf("local segment still present after recovery upload: %v", err)
	}
}

func TestDVRS3CleanupRemovesRemoteSegmentsAndRetainsFailures(t *testing.T) {
	dir := t.TempDir()
	pathTemplate := filepath.Join(dir, "{stream_key}")
	objects := newDVRTestObjects()
	objects.put("dvr/live/cam/seg_000000.ts", []byte("old"), time.Now().Add(-time.Hour))
	objects.put("dvr/live/cam/seg_000001.ts", []byte("fresh"), time.Now())
	storage := newTestDVRS3Storage(t, pathTemplate, objects)
	session, _ := newDVRS3TestSession(t, storage, pathTemplate, "live/cam")

	result := session.cleanBefore(time.Now().Add(-time.Minute))
	if result.Deleted != 1 || result.Failures != 0 {
		t.Fatalf("cleanup result = %+v", result)
	}
	if keys := objects.keys(); len(keys) != 1 || keys[0] != "dvr/live/cam/seg_000001.ts" {
		t.Fatalf("objects after cleanup = %v", keys)
	}
	if remaining := session.Index().Segments(); len(remaining) != 1 || remaining[0].SeqNum != 1 {
		t.Fatalf("remaining segments = %+v", remaining)
	}

	objects.mu.Lock()
	objects.deleteErr = errors.New("access denied")
	objects.mu.Unlock()
	result = session.cleanBefore(time.Now().Add(time.Hour))
	if result.Deleted != 0 || result.Failures != 1 {
		t.Fatalf("failed cleanup result = %+v", result)
	}
	if session.Index().Len() != 1 {
		t.Fatalf("segment removed from index after failed remote delete: %+v", session.Index().Segments())
	}
}

func TestDVRS3ExpiredDuringUploadRemovesUploadedCopy(t *testing.T) {
	dir := t.TempDir()
	pathTemplate := filepath.Join(dir, "{stream_key}")
	objects := newDVRTestObjects()
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	objects.putEntered = entered
	objects.putRelease = release
	storage := newTestDVRS3Storage(t, pathTemplate, objects)
	session, _ := newDVRS3TestSession(t, storage, pathTemplate, "live/cam")

	writeDVRTestKeyframe(session)
	session.closeSegment(false)
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("segment upload did not start")
	}
	result := session.cleanBefore(time.Now().Add(time.Hour))
	if result.Deleted != 1 || result.Failures != 0 {
		t.Fatalf("cleanup during upload = %+v", result)
	}
	close(release)
	session.uploadWG.Wait()
	if keys := objects.keys(); len(keys) != 0 {
		t.Fatalf("expired segment uploaded copy leaked: %v", keys)
	}
}

func TestModuleDVRStatusReportsObjectStorageBackend(t *testing.T) {
	dir := t.TempDir()
	pathTemplate := filepath.Join(dir, "{stream_key}")
	objects := newDVRTestObjects()
	storage := newTestDVRS3Storage(t, pathTemplate, objects)
	m := NewModule()
	m.storage = storage
	m.storePolicy(config.DVRConfig{Path: pathTemplate, Storage: "s3"})

	status := m.DVRStatus()
	if status.Storage.Backend != "s3" || !status.Storage.Healthy || status.Storage.Error != "" {
		t.Fatalf("storage health = %+v, want healthy s3 backend", status.Storage)
	}
	objects.mu.Lock()
	objects.listErr = errors.New("probe failed")
	objects.mu.Unlock()
	status = m.DVRStatus()
	if status.Storage.Healthy || !strings.Contains(status.Storage.Error, "probe failed") {
		t.Fatalf("storage health after probe failure = %+v", status.Storage)
	}
}

func TestNewDVRStorageForConfigSelectsS3Backend(t *testing.T) {
	t.Setenv("LIVEFORGE_TEST_S3_KEY", "key")
	t.Setenv("LIVEFORGE_TEST_S3_SECRET", "secret")
	dir := t.TempDir()
	pathTemplate := filepath.Join(dir, "{stream_key}")
	s3 := config.S3Config{
		Endpoint:     "http://127.0.0.1:9000",
		Bucket:       "dvr",
		AccessKeyEnv: "LIVEFORGE_TEST_S3_KEY",
		SecretKeyEnv: "LIVEFORGE_TEST_S3_SECRET",
		PathStyle:    true,
	}
	storage, err := newDVRStorageForConfig(config.DVRConfig{Enabled: true, Path: pathTemplate, Storage: "s3"}, s3)
	if err != nil {
		t.Fatal(err)
	}
	if storage.objects == nil || storage.objects.Backend() != "s3" {
		t.Fatalf("objects = %#v, want s3 backend", storage.objects)
	}
	_ = storage.Close()

	local, err := newDVRStorageForConfig(config.DVRConfig{Enabled: true, Path: pathTemplate}, config.S3Config{})
	if err != nil {
		t.Fatal(err)
	}
	if local.objects != nil {
		t.Fatalf("local storage unexpectedly has object backend %#v", local.objects)
	}
	_ = local.Close()

	if _, err := newDVRStorageForConfig(config.DVRConfig{Enabled: true, Path: pathTemplate, Storage: "s3"}, config.S3Config{}); err == nil {
		t.Fatal("s3 dvr storage accepted an empty storage.s3 configuration")
	}
	if _, err := newDVRStorageForConfig(config.DVRConfig{Enabled: true, Path: pathTemplate, Storage: "gcs"}, s3); err == nil {
		t.Fatal("unknown dvr storage backend was accepted")
	}
}

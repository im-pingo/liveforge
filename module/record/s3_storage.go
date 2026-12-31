package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/internal/localfs"
	"github.com/im-pingo/liveforge/internal/objectstore"
)

const (
	s3RecordStagingDir   = ".spool"
	recordUploadTimeout  = 30 * time.Minute
	recordHealthProbeKey = ".liveforge-health"
	recordMetadataLimit  = 1 << 20
)

// S3Storage stages recordings on the local filesystem and publishes completed
// objects to an S3-compatible object store. Recording IDs are object keys
// relative to the configured object store prefix.
type S3Storage struct {
	staging   *LocalStorage
	objects   objectstore.Store
	listIndex recordingListIndex
}

// NewS3Storage wraps a local staging area and an object store. The staging
// storage must be dedicated to spool files so its root does not mix with
// published recordings.
func NewS3Storage(staging *LocalStorage, objects objectstore.Store) (*S3Storage, error) {
	if staging == nil {
		return nil, errors.New("record s3 storage: staging storage is nil")
	}
	if objects == nil {
		return nil, errors.New("record s3 storage: object store is nil")
	}
	return &S3Storage{staging: staging, objects: objects}, nil
}

// Root returns the local staging directory.
func (s *S3Storage) Root() string { return s.staging.Root() }

// Backend identifies the object storage backend.
func (s *S3Storage) Backend() string { return s.objects.Backend() }

// Close releases the staging area and object store resources.
func (s *S3Storage) Close() error {
	s.listIndex.close()
	return errors.Join(s.staging.Close(), s.objects.Close())
}

func (s *S3Storage) invalidateList() { s.listIndex.invalidate() }

// Create reserves a staged recording object. The returned WriteObject writes
// locally and uploads the finalized recording when Complete or Fail runs.
func (s *S3Storage) Create(ctx context.Context, id string, info RecordingInfo) (WriteObject, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cleanID, err := cleanRecordingID(id)
	if err != nil {
		return nil, err
	}
	local, err := s.staging.Create(ctx, cleanID, info)
	if err != nil {
		return nil, err
	}
	s.listIndex.invalidate()
	return &s3WriteObject{storage: s, local: local, id: cleanID}, nil
}

// List returns finalized recordings stored in the object backend.
func (s *S3Storage) List(ctx context.Context) ([]RecordingInfo, error) {
	items, err := s.listIndex.list(ctx, s.scanRecordings)
	if err != nil {
		return nil, fmt.Errorf("list recordings: %w", err)
	}
	return items, nil
}

func (s *S3Storage) scanRecordings(ctx context.Context) ([]RecordingInfo, error) {
	objects, err := s.objects.List(ctx, "")
	if err != nil {
		return nil, err
	}
	metadata := make(map[string]struct{}, len(objects))
	for _, object := range objects {
		if strings.HasSuffix(object.Key, metadataSuffix) {
			metadata[strings.TrimSuffix(object.Key, metadataSuffix)] = struct{}{}
		}
	}
	items := make([]RecordingInfo, 0, len(objects))
	for _, object := range objects {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		key := object.Key
		if strings.HasSuffix(key, metadataSuffix) || strings.HasSuffix(key, ".partial") {
			continue
		}
		if isInternalRecordPath(key) || isTSPlaybackArtifact(key) {
			continue
		}
		var info RecordingInfo
		if _, ok := metadata[key]; ok {
			info = s.readMetadata(ctx, key)
		}
		info.ID = key
		info.Size = object.Size
		if info.StartedAt.IsZero() {
			info.StartedAt = object.ModTime.UTC()
		}
		if info.State == "" {
			info.State = RecordingCompleted
			if strings.HasSuffix(key, ".failed") {
				info.State = RecordingFailed
			}
		}
		items = append(items, info)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].StartedAt.Equal(items[j].StartedAt) {
			return items[i].ID < items[j].ID
		}
		return items[i].StartedAt.After(items[j].StartedAt)
	})
	return items, nil
}

// Stat returns metadata for one recording object.
func (s *S3Storage) Stat(ctx context.Context, id string) (RecordingInfo, error) {
	if err := ctx.Err(); err != nil {
		return RecordingInfo{}, err
	}
	cleanID, err := cleanRecordingID(id)
	if err != nil {
		return RecordingInfo{}, err
	}
	object, err := s.objects.Stat(ctx, cleanID)
	if err != nil {
		return RecordingInfo{}, mapObjectError(err)
	}
	info := s.readMetadata(ctx, cleanID)
	info.ID = cleanID
	info.Size = object.Size
	if info.StartedAt.IsZero() {
		info.StartedAt = object.ModTime.UTC()
	}
	if strings.HasSuffix(cleanID, ".partial") {
		info.State = RecordingActive
	} else if info.State == "" {
		info.State = RecordingCompleted
		if strings.HasSuffix(cleanID, ".failed") {
			info.State = RecordingFailed
		}
	}
	return info, nil
}

// Open returns a seekable reader for one finalized recording object.
func (s *S3Storage) Open(ctx context.Context, id string) (ReadSeekCloser, RecordingInfo, error) {
	info, err := s.Stat(ctx, id)
	if err != nil {
		return nil, RecordingInfo{}, err
	}
	if info.State == RecordingActive {
		return nil, RecordingInfo{}, ErrRecordingNotReady
	}
	cleanID, err := cleanRecordingID(id)
	if err != nil {
		return nil, RecordingInfo{}, err
	}
	if !isRecordingMediaID(cleanID) {
		return nil, RecordingInfo{}, ErrInvalidRecordingID
	}
	reader, _, err := s.objects.Open(ctx, cleanID)
	if err != nil {
		return nil, RecordingInfo{}, fmt.Errorf("open recording: %w", mapObjectError(err))
	}
	return reader, info, nil
}

// Delete removes one recording, its metadata, and owned TS playback sidecars
// from the object backend.
func (s *S3Storage) Delete(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cleanID, err := cleanRecordingID(id)
	if err != nil {
		return err
	}
	defer s.listIndex.invalidate()
	if _, err := s.objects.Stat(ctx, cleanID); err != nil {
		return mapObjectError(err)
	}
	if strings.HasSuffix(cleanID, ".partial") {
		return ErrRecordingNotReady
	}
	dir := path.Dir(cleanID)
	base := path.Base(cleanID)
	if ownerBase, hasTSSidecars := tsSidecarOwnerBase(base); hasTSSidecars {
		objects, err := s.objects.List(ctx, dir)
		if err != nil {
			return fmt.Errorf("list recording sidecars: %w", err)
		}
		for _, object := range objects {
			if path.Dir(object.Key) != dir {
				continue
			}
			entryBase := path.Base(object.Key)
			if entryBase == base || !isOwnedTSPlaybackArtifact(entryBase, ownerBase) {
				continue
			}
			if err := s.objects.Delete(ctx, object.Key); err != nil && !errors.Is(err, objectstore.ErrNotFound) {
				return fmt.Errorf("delete recording sidecar: %w", err)
			}
		}
	}
	if err := s.objects.Delete(ctx, cleanID+metadataSuffix); err != nil && !errors.Is(err, objectstore.ErrNotFound) {
		return fmt.Errorf("delete recording metadata: %w", err)
	}
	if err := s.objects.Delete(ctx, cleanID); err != nil {
		return fmt.Errorf("delete recording: %w", mapObjectError(err))
	}
	return nil
}

// Health reports object backend reachability and local staging capacity.
func (s *S3Storage) Health(ctx context.Context) StorageHealth {
	local := s.staging.Health(ctx)
	health := StorageHealth{
		Backend:        s.objects.Backend(),
		Root:           s.staging.Root(),
		TotalBytes:     local.TotalBytes,
		AvailableBytes: local.AvailableBytes,
		LowSpace:       local.LowSpace,
	}
	if local.Error != "" {
		health.Error = local.Error
		return health
	}
	if err := ctx.Err(); err != nil {
		health.Error = err.Error()
		return health
	}
	if _, err := s.objects.List(ctx, recordHealthProbeKey); err != nil {
		health.Error = err.Error()
		return health
	}
	health.Healthy = true
	return health
}

// recoverStaging uploads finalized recordings left in the staging directory by
// a previous process, then removes their local copies. Failures are logged and
// the local files are kept for a later attempt.
func (s *S3Storage) recoverStaging(ctx context.Context) {
	entries, err := s.staging.fs.List(ctx, "")
	if err != nil {
		slog.Warn("record staging scan failed", "module", "record", "error", err)
		return
	}
	byDir := make(map[string][]string)
	for _, entry := range entries {
		if strings.HasSuffix(entry.RelPath, metadataSuffix) || strings.HasSuffix(entry.RelPath, ".partial") {
			continue
		}
		if isTSPlaybackArtifact(entry.RelPath) {
			continue
		}
		if !isRecordingMediaID(entry.RelPath) {
			continue
		}
		dir := path.Dir(entry.RelPath)
		byDir[dir] = append(byDir[dir], entry.RelPath)
	}
	dirs := make([]string, 0, len(byDir))
	for dir := range byDir {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	for _, dir := range dirs {
		for _, mediaID := range byDir[dir] {
			if err := s.publishStaged(ctx, mediaID); err != nil {
				slog.Warn("record staging recovery failed", "module", "record", "id", mediaID, "error", err)
			}
		}
	}
}

// publishStaged uploads the finalized media object, its owned TS sidecars and
// its metadata object, then removes the local staging files. Upload order puts
// metadata last so readers never observe metadata without its media object.
func (s *S3Storage) publishStaged(ctx context.Context, mediaID string) error {
	cleanID, err := cleanRecordingID(mediaID)
	if err != nil {
		return err
	}
	dir := path.Dir(cleanID)
	base := path.Base(cleanID)
	entries, err := s.staging.fs.List(ctx, dir)
	if err != nil {
		return fmt.Errorf("list staged recording: %w", mapStorageError(err))
	}
	ownerBase, hasTSSidecars := tsSidecarOwnerBase(base)
	var media, metadata string
	var sidecars []string
	for _, entry := range entries {
		if path.Dir(entry.RelPath) != dir {
			continue
		}
		entryBase := path.Base(entry.RelPath)
		switch {
		case entry.RelPath == cleanID:
			media = entry.RelPath
		case entry.RelPath == cleanID+metadataSuffix:
			metadata = entry.RelPath
		case hasTSSidecars && isOwnedTSPlaybackArtifact(entryBase, ownerBase):
			sidecars = append(sidecars, entry.RelPath)
		}
	}
	if media == "" {
		return fmt.Errorf("staged recording %q: %w", cleanID, ErrRecordingNotFound)
	}
	sort.Strings(sidecars)
	order := append([]string{media}, sidecars...)
	if metadata != "" {
		order = append(order, metadata)
	}
	uploadCtx, cancel := context.WithTimeout(ctx, recordUploadTimeout)
	defer cancel()
	for _, key := range order {
		if err := s.uploadStaged(uploadCtx, key); err != nil {
			return err
		}
	}
	for _, key := range order {
		if err := s.staging.fs.Remove(key); err != nil && !errors.Is(err, localfs.ErrNotFound) {
			slog.Warn("record staging cleanup failed", "module", "record", "key", key, "error", err)
		}
	}
	s.listIndex.invalidate()
	return nil
}

func (s *S3Storage) uploadStaged(ctx context.Context, key string) error {
	file, info, err := s.staging.fs.Open(key)
	if err != nil {
		return fmt.Errorf("open staged recording %q: %w", key, mapStorageError(err))
	}
	defer file.Close()
	if _, err := s.objects.Put(ctx, key, file, info.Size(), recordContentType(key)); err != nil {
		return fmt.Errorf("upload recording %q: %w", key, err)
	}
	return nil
}

func (s *S3Storage) readMetadata(ctx context.Context, id string) RecordingInfo {
	reader, _, err := s.objects.Open(ctx, id+metadataSuffix)
	if err != nil {
		return RecordingInfo{}
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, recordMetadataLimit))
	if err != nil {
		return RecordingInfo{}
	}
	var info RecordingInfo
	if json.Unmarshal(data, &info) != nil {
		return RecordingInfo{}
	}
	return info
}

func mapObjectError(err error) error {
	if errors.Is(err, objectstore.ErrNotFound) {
		return ErrRecordingNotFound
	}
	return err
}

func recordContentType(key string) string {
	base := path.Base(key)
	for _, suffix := range []string{".failed", ".partial"} {
		base = strings.TrimSuffix(base, suffix)
	}
	if marker := strings.LastIndex(base, ".orphan-"); marker > 0 {
		base = base[:marker]
	}
	if strings.HasSuffix(key, metadataSuffix) {
		return "application/json"
	}
	switch strings.ToLower(filepath.Ext(base)) {
	case ".mp4", ".m4v", ".m4s":
		return "video/mp4"
	case ".flv":
		return "video/x-flv"
	case ".ts":
		return "video/mp2t"
	case ".m3u8":
		return "application/vnd.apple.mpegurl"
	default:
		return "application/octet-stream"
	}
}

type s3WriteObject struct {
	storage *S3Storage
	local   WriteObject
	id      string
}

func (o *s3WriteObject) Write(p []byte) (int, error) { return o.local.Write(p) }
func (o *s3WriteObject) Seek(offset int64, whence int) (int64, error) {
	return o.local.Seek(offset, whence)
}
func (o *s3WriteObject) Name() string { return o.id + ".partial" }
func (o *s3WriteObject) Sync() error  { return o.local.Sync() }

func (o *s3WriteObject) CreateSidecar(base string, perm os.FileMode) (sidecarWriteObject, error) {
	provider, ok := o.local.(sidecarMediaFile)
	if !ok {
		return nil, errors.New("record storage does not support sidecar objects")
	}
	return provider.CreateSidecar(base, perm)
}

func (o *s3WriteObject) WriteSidecarAtomic(base string, data []byte, perm os.FileMode) error {
	provider, ok := o.local.(sidecarMediaFile)
	if !ok {
		return errors.New("record storage does not support sidecar objects")
	}
	return provider.WriteSidecarAtomic(base, data, perm)
}

func (o *s3WriteObject) Complete(ctx context.Context, update RecordingInfo) (RecordingInfo, error) {
	info, completeErr := o.local.Complete(ctx, update)
	if completeErr != nil {
		if info.ID == "" {
			return info, completeErr
		}
		if uploadErr := o.storage.publishStaged(ctx, info.ID); uploadErr != nil {
			return info, errors.Join(completeErr, uploadErr)
		}
		return info, completeErr
	}
	if err := o.storage.publishStaged(ctx, info.ID); err != nil {
		return info, err
	}
	return info, nil
}

func (o *s3WriteObject) Fail(ctx context.Context, cause error) (RecordingInfo, error) {
	info, failErr := o.local.Fail(ctx, cause)
	if failErr != nil {
		return info, failErr
	}
	if err := o.storage.publishStaged(ctx, info.ID); err != nil {
		return info, err
	}
	return info, nil
}

var _ Storage = (*S3Storage)(nil)
var _ sidecarMediaFile = (*s3WriteObject)(nil)

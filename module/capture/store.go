package capture

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/internal/objectstore"
)

// ArtifactKind identifies the type of a captured artifact.
type ArtifactKind string

const (
	KindSnapshot ArtifactKind = "snapshot"
	KindClip     ArtifactKind = "clip"
)

// ArtifactState is the lifecycle state of one capture artifact.
type ArtifactState string

const (
	StateRunning ArtifactState = "running"
	StateReady   ArtifactState = "ready"
	StateFailed  ArtifactState = "failed"
)

// Artifact is the management representation of one capture. The file path is
// deliberately not serialized: callers address artifacts by ID.
type Artifact struct {
	ID           string                    `json:"id"`
	Kind         ArtifactKind              `json:"kind"`
	StreamKey    string                    `json:"stream_key"`
	State        ArtifactState             `json:"state"`
	ContentType  string                    `json:"content_type,omitempty"`
	SizeBytes    int64                     `json:"size_bytes"`
	DurationMS   int64                     `json:"duration_ms,omitempty"`
	Truncated    bool                      `json:"truncated,omitempty"`
	AudioOmitted string                    `json:"audio_omitted,omitempty"`
	CreatedAt    time.Time                 `json:"created_at"`
	CompletedAt  *time.Time                `json:"completed_at,omitempty"`
	AIGC         *core.AIGCState           `json:"aigc,omitempty"`
	GB45438      *core.AIGCGB45438Document `json:"AIGC,omitempty"`
	Error        string                    `json:"error,omitempty"`

	path string
}

// Store owns captured artifacts on the local filesystem. Metadata is kept in
// memory; artifacts that outlive a process restart are reaped by retention.
type Store struct {
	root         string
	maxArtifacts int
	retention    time.Duration
	objects      objectstore.Store
	// onReady observes successful publications for cost accounting. It runs
	// after the store lock is released.
	onReady func(Artifact)

	mu    sync.Mutex
	items map[string]*Artifact
	order []string
}

const (
	artifactIDPrefix     = "cap_"
	artifactIDBytes      = 8
	remoteRateTimeout    = 10 * time.Second
	captureUploadTimeout = 2 * time.Minute
)

// NewStore creates the capture root if needed and removes local staging files
// older than the retention window. A non-nil object store uploads completed
// artifacts and serves them from the remote backend.
func NewStore(root string, maxArtifacts int, retention time.Duration, objects objectstore.Store) (*Store, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("capture output directory is empty")
	}
	if maxArtifacts <= 0 {
		return nil, errors.New("capture max artifacts must be positive")
	}
	if retention <= 0 {
		return nil, errors.New("capture retention must be positive")
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("create capture directory: %w", err)
	}
	s := &Store{
		root:         root,
		maxArtifacts: maxArtifacts,
		retention:    retention,
		objects:      objects,
		items:        make(map[string]*Artifact),
	}
	s.removeStaleFiles(time.Now(), true)
	return s, nil
}

// Root returns the local artifact directory.
func (s *Store) Root() string { return s.root }

// create reserves a new artifact ID and metadata record.
func (s *Store) create(kind ArtifactKind, streamKey string) (*Artifact, error) {
	id, err := newArtifactID()
	if err != nil {
		return nil, err
	}
	artifact := &Artifact{
		ID:        id,
		Kind:      kind,
		StreamKey: streamKey,
		State:     StateRunning,
		CreatedAt: time.Now().UTC(),
	}
	artifact.path = s.finalPath(id, kind)

	s.mu.Lock()
	victims := s.evictLocked()
	s.items[id] = artifact
	s.order = append(s.order, id)
	s.mu.Unlock()
	s.deleteArtifacts(context.Background(), victims)
	return cloneArtifact(artifact), nil
}

func (s *Store) finalPath(id string, kind ArtifactKind) string {
	return filepath.Join(s.root, artifactObjectKey(id, kind))
}

// artifactObjectKey is the storage key shared by local files and remote
// objects.
func artifactObjectKey(id string, kind ArtifactKind) string {
	ext := ".bin"
	switch kind {
	case KindSnapshot:
		ext = ".jpg"
	case KindClip:
		ext = ".mp4"
	}
	return id + ext
}

func (s *Store) tempPath(id string) string {
	return filepath.Join(s.root, id+".part")
}

// get returns a copy of one artifact record.
func (s *Store) get(id string) (Artifact, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	artifact, ok := s.items[id]
	if !ok {
		return Artifact{}, false
	}
	return *cloneArtifact(artifact), true
}

// list returns newest-first artifacts, up to limit.
func (s *Store) list(limit int) []Artifact {
	if limit <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Artifact, 0, min(limit, len(s.order)))
	for i := len(s.order) - 1; i >= 0 && len(out) < limit; i-- {
		if artifact, ok := s.items[s.order[i]]; ok {
			out = append(out, *cloneArtifact(artifact))
		}
	}
	return out
}

// writeFile atomically publishes a complete artifact body. With a remote
// backend the body is uploaded and the local staging file is removed.
func (s *Store) writeFile(ctx context.Context, artifact *Artifact, data []byte) error {
	if artifact == nil {
		return errors.New("nil artifact")
	}
	if int64(len(data)) == 0 {
		return errors.New("empty artifact")
	}
	temp := s.tempPath(artifact.ID)
	if err := os.WriteFile(temp, data, 0o600); err != nil {
		return fmt.Errorf("write capture: %w", err)
	}
	if err := os.Rename(temp, artifact.path); err != nil { // #nosec G703 -- artifact.path and temp are built from generated cap_ IDs under the configured capture root.
		_ = os.Remove(temp)
		return fmt.Errorf("publish capture: %w", err)
	}
	if s.objects != nil {
		if err := s.uploadArtifact(ctx, artifact.ID, artifact.Kind, artifact.path, int64(len(data)), "image/jpeg"); err != nil {
			_ = os.Remove(artifact.path) // #nosec G703 -- artifact.path is built from a generated cap_ ID under the configured capture root.
			s.fail(artifact.ID, err)
			return err
		}
		_ = os.Remove(artifact.path) // #nosec G703 -- artifact.path is built from a generated cap_ ID under the configured capture root.
	}
	s.complete(artifact.ID, int64(len(data)), 0, "image/jpeg", false)
	return nil
}

// commitFile publishes a temporary file written by a clip worker.
func (s *Store) commitFile(ctx context.Context, id string, size int64, duration time.Duration, truncated bool) error {
	s.mu.Lock()
	artifact, ok := s.items[id]
	if !ok {
		s.mu.Unlock()
		return errors.New("capture artifact was removed")
	}
	kind := artifact.Kind
	final := artifact.path
	s.mu.Unlock()

	if err := os.Rename(s.tempPath(id), final); err != nil {
		return fmt.Errorf("publish capture: %w", err)
	}
	if s.objects != nil {
		if err := s.uploadArtifact(ctx, id, kind, final, size, "video/mp4"); err != nil {
			_ = os.Remove(final)
			s.fail(id, err)
			return err
		}
		_ = os.Remove(final)
	}
	s.complete(id, size, duration, "video/mp4", truncated)
	return nil
}

// complete records a successful artifact publication and notifies the ready
// observer without holding the store lock.
func (s *Store) complete(id string, size int64, duration time.Duration, contentType string, truncated bool) {
	now := time.Now().UTC()
	s.mu.Lock()
	artifact, ok := s.items[id]
	if !ok {
		s.mu.Unlock()
		return
	}
	artifact.State = StateReady
	artifact.SizeBytes = size
	artifact.ContentType = contentType
	artifact.Truncated = truncated
	if duration > 0 {
		artifact.DurationMS = duration.Milliseconds()
	}
	artifact.CompletedAt = &now
	snapshot := *artifact
	s.mu.Unlock()
	if s.onReady != nil {
		s.onReady(snapshot)
	}
}

// fail records a failed capture and removes any partial file.
func (s *Store) fail(id string, err error) {
	_ = os.Remove(s.tempPath(id))
	now := time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	artifact, ok := s.items[id]
	if !ok {
		return
	}
	artifact.State = StateFailed
	artifact.Error = boundedError(err)
	artifact.CompletedAt = &now
}

// setAIGC records the stream's AIGC state at capture creation so the
// artifact carries the AI content label alongside the media.
func (s *Store) setAIGC(id string, state *core.AIGCState) {
	if state == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if artifact, ok := s.items[id]; ok {
		artifact.AIGC = state
		artifact.GB45438 = state.GB45438Document()
	}
}

// setAudioOmitted records why a clip carries no audio track.
func (s *Store) setAudioOmitted(id, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if artifact, ok := s.items[id]; ok {
		artifact.AudioOmitted = reason
	}
}

// removeArtifact deletes one artifact and its file.
func (s *Store) remove(id string) error {
	s.mu.Lock()
	artifact, ok := s.items[id]
	if !ok {
		s.mu.Unlock()
		return os.ErrNotExist
	}
	if artifact.State == StateRunning {
		s.mu.Unlock()
		return errors.New("capture is still running")
	}
	delete(s.items, id)
	s.order = removeID(s.order, id)
	path := artifact.path
	kind := artifact.Kind
	partial := s.tempPath(id)
	s.mu.Unlock()

	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_ = os.Remove(partial)
	if s.objects != nil {
		deleteCtx, cancel := context.WithTimeout(context.Background(), remoteRateTimeout)
		err := s.objects.Delete(deleteCtx, artifactObjectKey(id, kind))
		cancel()
		if err != nil && !errors.Is(err, objectstore.ErrNotFound) {
			slog.Warn("capture object delete failed", "module", "capture", "id", id, "error", err)
		}
	}
	return nil
}

// open returns the artifact body for HTTP delivery.
func (s *Store) open(ctx context.Context, id string) (io.ReadSeekCloser, Artifact, bool) {
	s.mu.Lock()
	artifact, ok := s.items[id]
	if !ok || artifact.State != StateReady {
		s.mu.Unlock()
		return nil, Artifact{}, false
	}
	snapshot := *cloneArtifact(artifact)
	path := artifact.path
	kind := artifact.Kind
	objects := s.objects
	s.mu.Unlock()

	if objects != nil {
		reader, _, err := objects.Open(ctx, artifactObjectKey(id, kind))
		if err != nil {
			return nil, Artifact{}, false
		}
		return reader, snapshot, true
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, Artifact{}, false
	}
	return file, snapshot, true
}

// cleanup removes completed artifacts past the retention window.
func (s *Store) cleanup(now time.Time) {
	type expired struct {
		id   string
		kind ArtifactKind
		path string
	}
	var remove []expired

	s.mu.Lock()
	for id, artifact := range s.items {
		if artifact.State == StateRunning {
			continue
		}
		reference := artifact.CreatedAt
		if artifact.CompletedAt != nil {
			reference = *artifact.CompletedAt
		}
		if now.Sub(reference) < s.retention {
			continue
		}
		remove = append(remove, expired{id: id, kind: artifact.Kind, path: artifact.path})
		delete(s.items, id)
		s.order = removeID(s.order, id)
	}
	s.mu.Unlock()

	for _, item := range remove {
		_ = os.Remove(item.path)
		_ = os.Remove(s.tempPath(item.id))
		if s.objects != nil {
			deleteCtx, cancel := context.WithTimeout(context.Background(), remoteRateTimeout)
			err := s.objects.Delete(deleteCtx, artifactObjectKey(item.id, item.kind))
			cancel()
			if err != nil && !errors.Is(err, objectstore.ErrNotFound) {
				slog.Warn("capture object delete failed", "module", "capture", "id", item.id, "error", err)
			}
		}
	}
	s.removeStaleFiles(now, false)
}

// removeStaleFiles reaps files left by a previous process. Only names that
// match this store's generated IDs are touched. Partial files are removed only
// at startup, when no capture job can still own one.
func (s *Store) removeStaleFiles(now time.Time, includePartial bool) {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		partial := strings.HasSuffix(name, ".part")
		if partial && !includePartial {
			continue
		}
		id := strings.TrimSuffix(strings.TrimSuffix(name, ".part"), filepath.Ext(name))
		if !validArtifactID(id) {
			continue
		}
		info, statErr := entry.Info()
		if statErr != nil {
			continue
		}
		if now.Sub(info.ModTime()) >= s.retention {
			_ = os.Remove(filepath.Join(s.root, name))
		}
	}
}

// evictLocked removes the oldest completed artifact records when the count is
// over the configured bound. Running artifacts are never evicted. The caller
// deletes the returned artifacts' files after releasing the lock.
func (s *Store) evictLocked() []Artifact {
	var victims []Artifact
	for len(s.order) >= s.maxArtifacts {
		victim := ""
		for _, id := range s.order {
			if artifact, ok := s.items[id]; ok && artifact.State != StateRunning {
				victim = id
				break
			}
		}
		if victim == "" {
			return victims
		}
		artifact := s.items[victim]
		victims = append(victims, *cloneArtifact(artifact))
		delete(s.items, victim)
		s.order = removeID(s.order, victim)
	}
	return victims
}

// deleteArtifacts removes local files and remote objects after metadata
// eviction.
func (s *Store) deleteArtifacts(ctx context.Context, artifacts []Artifact) {
	deleteCtx, cancel := context.WithTimeout(ctx, remoteRateTimeout)
	defer cancel()
	for _, artifact := range artifacts {
		_ = os.Remove(artifact.path)
		_ = os.Remove(s.tempPath(artifact.ID))
		if s.objects == nil {
			continue
		}
		key := artifactObjectKey(artifact.ID, artifact.Kind)
		if err := s.objects.Delete(deleteCtx, key); err != nil && !errors.Is(err, objectstore.ErrNotFound) {
			slog.Warn("capture object delete failed", "module", "capture", "id", artifact.ID, "error", err)
		}
	}
}

// uploadArtifact streams one completed file into the remote backend.
func (s *Store) uploadArtifact(ctx context.Context, id string, kind ArtifactKind, path string, size int64, contentType string) error {
	uploadCtx, cancel := context.WithTimeout(ctx, captureUploadTimeout)
	defer cancel()
	file, err := os.Open(path) // #nosec G703 -- path is built from a generated cap_ ID under the configured capture root.
	if err != nil {
		return fmt.Errorf("open capture for upload: %w", err)
	}
	defer file.Close()
	if _, err := s.objects.Put(uploadCtx, artifactObjectKey(id, kind), file, size, contentType); err != nil {
		return fmt.Errorf("upload capture: %w", err)
	}
	return nil
}

// ReapObjects deletes remote objects older than the retention window. Artifact
// metadata is in memory, so objects left by a previous process are only
// discoverable by listing the configured prefix.
func (s *Store) ReapObjects(ctx context.Context, now time.Time) {
	if s.objects == nil {
		return
	}
	items, err := s.objects.List(ctx, "")
	if err != nil {
		slog.Warn("capture object list failed", "module", "capture", "backend", s.objects.Backend(), "error", err)
		return
	}
	for _, item := range items {
		if now.Sub(item.ModTime) < s.retention {
			continue
		}
		if err := s.objects.Delete(ctx, item.Key); err != nil && !errors.Is(err, objectstore.ErrNotFound) {
			slog.Warn("capture object reap failed", "module", "capture", "key", item.Key, "error", err)
		}
	}
}

func removeID(ids []string, target string) []string {
	for i, id := range ids {
		if id == target {
			return append(ids[:i], ids[i+1:]...)
		}
	}
	return ids
}

func cloneArtifact(artifact *Artifact) *Artifact {
	copied := *artifact
	return &copied
}

func newArtifactID() (string, error) {
	var raw [artifactIDBytes]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate capture id: %w", err)
	}
	return artifactIDPrefix + hex.EncodeToString(raw[:]), nil
}

// validArtifactID constrains every path element derived from an ID.
func validArtifactID(id string) bool {
	if !strings.HasPrefix(id, artifactIDPrefix) {
		return false
	}
	rest := id[len(artifactIDPrefix):]
	if len(rest) != artifactIDBytes*2 {
		return false
	}
	for _, char := range rest {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

func boundedError(err error) string {
	if err == nil {
		return ""
	}
	message := err.Error()
	if len(message) > 512 {
		message = message[:512]
	}
	return message
}

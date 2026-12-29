package dvr

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/internal/localfs"
	"github.com/im-pingo/liveforge/internal/objectstore"
)

type dvrStorage struct {
	root     *localfs.Root
	basePath string
	objects  dvrObjectBackend
	once     sync.Once
}

type dvrDirectoryStore interface {
	openStreamDir(pathTemplate, streamKey string) (*localfs.Dir, string, error)
}

type dvrStorageBoundary interface {
	dvrDirectoryStore
	Close() error
}

type dvrObjectProvider interface {
	dvrObjects() dvrObjectBackend
}

func newDVRStorage(pathTemplate string) (*dvrStorage, error) {
	basePath, err := filepath.Abs(dvrStorageRoot(pathTemplate))
	if err != nil {
		return nil, err
	}
	root, err := localfs.OpenRoot(basePath)
	if err != nil {
		return nil, fmt.Errorf("dvr: open storage root: %w", err)
	}
	return &dvrStorage{root: root, basePath: filepath.Clean(basePath)}, nil
}

// newDVRStorageForConfig opens the local segment directory and, when
// dvr.storage selects s3, attaches the object store backend. Local files act
// as the write staging area before segments are uploaded.
func newDVRStorageForConfig(cfg config.DVRConfig, s3 config.S3Config) (*dvrStorage, error) {
	if err := config.ValidateDVRStorage(cfg, s3); err != nil {
		return nil, err
	}
	if !isDVRStorageS3(cfg.Storage) {
		return newDVRStorage(cfg.Path)
	}
	store, err := objectstore.NewS3Store(s3)
	if err != nil {
		return nil, fmt.Errorf("dvr.storage: %w", err)
	}
	storage, err := newDVRStorage(cfg.Path)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	storage.objects = newDVRObjectStore(store)
	return storage, nil
}

func isDVRStorageS3(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), "s3")
}

func (s *dvrStorage) dvrObjects() dvrObjectBackend { return s.objects }

func (s *dvrStorage) openStreamDir(pathTemplate, streamKey string) (*localfs.Dir, string, error) {
	target := resolvePath(pathTemplate, streamKey)
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return nil, "", err
	}
	rel, err := filepath.Rel(s.basePath, absTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, "", fmt.Errorf("dvr: stream path escapes storage root")
	}
	dir, err := s.root.OpenDir(filepath.ToSlash(rel), true)
	if err != nil {
		return nil, "", fmt.Errorf("dvr: open stream directory: %w", err)
	}
	return dir, filepath.Clean(target), nil
}

func (s *dvrStorage) Close() error {
	var err error
	s.once.Do(func() {
		err = s.root.Close()
		if s.objects != nil {
			err = errors.Join(err, s.objects.Close())
		}
	})
	return err
}

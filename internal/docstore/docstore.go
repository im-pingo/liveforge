// Package docstore provides small durable JSON document storage for modules
// that persist bounded records such as privacy consent decisions, transcript
// segments, and moderation hits. Documents are addressed by a bounded key and
// stored either as files below a local directory or as objects in the shared
// S3 backend. Keys are hashed for file and object names, so arbitrary stream
// keys are safe to use.
package docstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/internal/localfs"
	"github.com/im-pingo/liveforge/internal/objectstore"
)

const (
	// MaxKeyBytes bounds one document key.
	MaxKeyBytes = 512
	// MaxDocBytes bounds one document payload.
	MaxDocBytes = 4 << 20

	maxNamespaceBytes = 128
	docSuffix         = ".json"
	envelopeSlack     = 1024
)

// Doc is one stored JSON document. Data is the raw JSON payload.
type Doc struct {
	Key     string
	Data    []byte
	ModTime time.Time
}

// Store persists JSON documents addressed by a bounded key.
type Store interface {
	// Put stores or replaces one document.
	Put(ctx context.Context, key string, data []byte) error
	// Get returns one document. ok is false when the key is not stored.
	Get(ctx context.Context, key string) (doc Doc, ok bool, err error)
	// Delete removes one document. Removing a missing key is not an error.
	Delete(ctx context.Context, key string) error
	// Load returns every stored document.
	Load(ctx context.Context) ([]Doc, error)
	// Backend identifies the storage backend: "file" or "s3".
	Backend() string
	// Close releases backend resources.
	Close() error
}

// envelope wraps the key with the JSON payload so Load can rebuild documents
// from names that only carry the key hash.
type envelope struct {
	Key  string          `json:"key"`
	Data json.RawMessage `json:"data"`
}

// Open returns a store for the configured persistence backend. A disabled
// section returns nil, nil. namespace separates module records inside one
// shared S3 prefix and is ignored by the file backend.
func Open(cfg config.PersistConfig, s3 config.S3Config, namespace string) (Store, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	if err := validateNamespace(namespace); err != nil {
		return nil, err
	}
	switch config.PersistStorageName(cfg) {
	case "file":
		return newFileStore(cfg.Path)
	case "s3":
		objects, err := objectstore.NewS3Store(s3)
		if err != nil {
			return nil, err
		}
		return &s3Store{objects: objects, namespace: namespace}, nil
	default:
		return nil, fmt.Errorf("docstore: unsupported storage %q", cfg.Storage)
	}
}

// newS3StoreWithObjects adapts an existing object store, used by tests.
func newS3StoreWithObjects(objects objectstore.Store, namespace string) (*s3Store, error) {
	if err := validateNamespace(namespace); err != nil {
		return nil, err
	}
	return &s3Store{objects: objects, namespace: namespace}, nil
}

func validateKey(key string) error {
	if key == "" || len(key) > MaxKeyBytes || !utf8.ValidString(key) || strings.ContainsRune(key, 0) {
		return fmt.Errorf("docstore: key must be 1-%d valid UTF-8 bytes", MaxKeyBytes)
	}
	return nil
}

func validateNamespace(namespace string) error {
	if namespace == "" || len(namespace) > maxNamespaceBytes {
		return fmt.Errorf("docstore: namespace must be 1-%d bytes", maxNamespaceBytes)
	}
	for _, r := range namespace {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '/' || r == '-' || r == '_' {
			continue
		}
		return fmt.Errorf("docstore: namespace %q must use lowercase letters, digits, '/', '-', or '_'", namespace)
	}
	if strings.HasPrefix(namespace, "/") || strings.HasSuffix(namespace, "/") ||
		strings.Contains(namespace, "//") || strings.Contains(namespace, "..") {
		return fmt.Errorf("docstore: namespace %q must be a clean prefix", namespace)
	}
	return nil
}

// docBase returns the hashed file or object base name for one key.
func docBase(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:]) + docSuffix
}

func encode(key string, data []byte) ([]byte, error) {
	if err := validateKey(key); err != nil {
		return nil, err
	}
	label := truncateKey(key)
	if len(data) == 0 || len(data) > MaxDocBytes {
		return nil, fmt.Errorf("docstore: document %q must be 1-%d bytes", label, MaxDocBytes)
	}
	if !json.Valid(data) {
		return nil, fmt.Errorf("docstore: document %q must be valid JSON", label)
	}
	payload, err := json.Marshal(envelope{Key: key, Data: json.RawMessage(data)})
	if err != nil {
		return nil, fmt.Errorf("docstore: encode %q: %w", label, err)
	}
	return payload, nil
}

// decode validates one envelope read from base (the hashed file name) and
// returns the document payload.
func decode(base string, payload []byte) (Doc, error) {
	var env envelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return Doc{}, fmt.Errorf("docstore: decode %s: %w", base, err)
	}
	if err := validateKey(env.Key); err != nil {
		return Doc{}, fmt.Errorf("docstore: decode %s: %w", base, err)
	}
	if docBase(env.Key) != base {
		return Doc{}, fmt.Errorf("docstore: %s does not match its stored key", base)
	}
	if len(env.Data) == 0 || len(env.Data) > MaxDocBytes {
		return Doc{}, fmt.Errorf("docstore: %s payload is empty or too large", base)
	}
	return Doc{Key: env.Key, Data: []byte(env.Data)}, nil
}

func readDocument(reader io.Reader) ([]byte, error) {
	payload, err := io.ReadAll(io.LimitReader(reader, MaxDocBytes+envelopeSlack))
	if err != nil {
		return nil, fmt.Errorf("docstore: read document: %w", err)
	}
	if len(payload) > MaxDocBytes+envelopeSlack {
		return nil, errors.New("docstore: document exceeds the maximum size")
	}
	return payload, nil
}

func truncateKey(key string) string {
	const limit = 64
	if len(key) <= limit {
		return key
	}
	cut := limit
	for cut > 0 && (key[cut]&0xC0) == 0x80 {
		cut--
	}
	return key[:cut]
}

// fileStore keeps one file per document below a pinned local directory.
type fileStore struct {
	root *localfs.Root
}

func newFileStore(rawPath string) (*fileStore, error) {
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" {
		return nil, errors.New("docstore: file path must not be blank")
	}
	resolved, err := config.ResolveUserPath(rawPath)
	if err != nil {
		return nil, fmt.Errorf("docstore: %w", err)
	}
	if resolved == "" || filepath.Clean(resolved) == "." {
		return nil, errors.New("docstore: file path must name a directory")
	}
	root, err := localfs.OpenRoot(resolved)
	if err != nil {
		return nil, fmt.Errorf("docstore: open %s: %w", resolved, err)
	}
	return &fileStore{root: root}, nil
}

func (s *fileStore) Backend() string { return "file" }

func (s *fileStore) Close() error { return s.root.Close() }

func (s *fileStore) Put(ctx context.Context, key string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	payload, err := encode(key, data)
	if err != nil {
		return err
	}
	name := docBase(key)
	// WriteFileAtomic publishes with a hard link, which refuses to replace an
	// existing file. Replacing one document removes the old file first; a
	// concurrent reader that loses the race treats the document as absent.
	err = s.root.WriteFileAtomic(name, payload, 0600)
	if errors.Is(err, localfs.ErrExists) {
		if removeErr := s.root.Remove(name); removeErr != nil && !errors.Is(removeErr, localfs.ErrNotFound) {
			return fmt.Errorf("docstore: replace %q: %w", truncateKey(key), removeErr)
		}
		err = s.root.WriteFileAtomic(name, payload, 0600)
	}
	if err != nil {
		return fmt.Errorf("docstore: write %q: %w", truncateKey(key), err)
	}
	return nil
}

func (s *fileStore) Get(ctx context.Context, key string) (Doc, bool, error) {
	if err := ctx.Err(); err != nil {
		return Doc{}, false, err
	}
	if err := validateKey(key); err != nil {
		return Doc{}, false, err
	}
	name := docBase(key)
	payload, err := s.root.ReadFile(name)
	if errors.Is(err, localfs.ErrNotFound) {
		return Doc{}, false, nil
	}
	if err != nil {
		return Doc{}, false, fmt.Errorf("docstore: read %q: %w", truncateKey(key), err)
	}
	doc, err := decode(name, payload)
	if err != nil {
		return Doc{}, false, err
	}
	if info, statErr := s.root.Stat(name); statErr == nil {
		doc.ModTime = info.ModTime()
	}
	return doc, true, nil
}

func (s *fileStore) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateKey(key); err != nil {
		return err
	}
	err := s.root.Remove(docBase(key))
	if err != nil && !errors.Is(err, localfs.ErrNotFound) {
		return fmt.Errorf("docstore: delete %q: %w", truncateKey(key), err)
	}
	return nil
}

func (s *fileStore) Load(ctx context.Context) ([]Doc, error) {
	entries, err := s.root.List(ctx, "")
	if err != nil {
		return nil, fmt.Errorf("docstore: list: %w", err)
	}
	docs := make([]Doc, 0, len(entries))
	for _, entry := range entries {
		if strings.Contains(entry.RelPath, "/") || !strings.HasSuffix(entry.RelPath, docSuffix) {
			continue
		}
		payload, err := s.root.ReadFile(entry.RelPath)
		if errors.Is(err, localfs.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("docstore: read %s: %w", entry.RelPath, err)
		}
		doc, err := decode(entry.RelPath, payload)
		if err != nil {
			return nil, err
		}
		doc.ModTime = entry.ModTime
		docs = append(docs, doc)
	}
	return docs, nil
}

// s3Store keeps one object per document under a namespace inside the shared
// S3 prefix.
type s3Store struct {
	objects   objectstore.Store
	namespace string
}

func (s *s3Store) Backend() string { return "s3" }

func (s *s3Store) Close() error { return s.objects.Close() }

func (s *s3Store) objectKey(key string) string {
	return s.namespace + "/" + docBase(key)
}

func (s *s3Store) Put(ctx context.Context, key string, data []byte) error {
	payload, err := encode(key, data)
	if err != nil {
		return err
	}
	_, err = s.objects.Put(ctx, s.objectKey(key), bytes.NewReader(payload), int64(len(payload)), "application/json")
	if err != nil {
		return fmt.Errorf("docstore: put %q: %w", truncateKey(key), err)
	}
	return nil
}

func (s *s3Store) Get(ctx context.Context, key string) (Doc, bool, error) {
	if err := validateKey(key); err != nil {
		return Doc{}, false, err
	}
	name := s.objectKey(key)
	reader, info, err := s.objects.Open(ctx, name)
	if errors.Is(err, objectstore.ErrNotFound) {
		return Doc{}, false, nil
	}
	if err != nil {
		return Doc{}, false, fmt.Errorf("docstore: get %q: %w", truncateKey(key), err)
	}
	defer reader.Close()
	payload, err := readDocument(reader)
	if err != nil {
		return Doc{}, false, err
	}
	doc, err := decode(path.Base(name), payload)
	if err != nil {
		return Doc{}, false, err
	}
	doc.ModTime = info.ModTime
	return doc, true, nil
}

func (s *s3Store) Delete(ctx context.Context, key string) error {
	if err := validateKey(key); err != nil {
		return err
	}
	err := s.objects.Delete(ctx, s.objectKey(key))
	if err != nil && !errors.Is(err, objectstore.ErrNotFound) {
		return fmt.Errorf("docstore: delete %q: %w", truncateKey(key), err)
	}
	return nil
}

func (s *s3Store) Load(ctx context.Context) ([]Doc, error) {
	infos, err := s.objects.List(ctx, s.namespace)
	if err != nil {
		return nil, fmt.Errorf("docstore: list: %w", err)
	}
	docs := make([]Doc, 0, len(infos))
	for _, info := range infos {
		if !strings.HasSuffix(info.Key, docSuffix) {
			continue
		}
		reader, opened, err := s.objects.Open(ctx, info.Key)
		if errors.Is(err, objectstore.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("docstore: get %s: %w", info.Key, err)
		}
		payload, readErr := readDocument(reader)
		_ = reader.Close()
		if readErr != nil {
			return nil, readErr
		}
		doc, err := decode(path.Base(info.Key), payload)
		if err != nil {
			return nil, err
		}
		doc.ModTime = opened.ModTime
		docs = append(docs, doc)
	}
	return docs, nil
}

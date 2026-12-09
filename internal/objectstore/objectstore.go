// Package objectstore provides the shared object storage contract used by
// modules that export artifacts to S3-compatible stores.
package objectstore

import (
	"context"
	"errors"
	"io"
	"time"
)

// ErrNotFound reports a missing object.
var ErrNotFound = errors.New("object not found")

// Info describes one stored object.
type Info struct {
	Key         string
	Size        int64
	ModTime     time.Time
	ContentType string
}

// ReadSeekCloser matches what http.ServeContent needs from a file.
type ReadSeekCloser interface {
	io.Reader
	io.Seeker
	io.Closer
}

// Store is the object storage contract. Keys are relative to the backend's
// configured prefix.
type Store interface {
	Put(ctx context.Context, key string, reader io.ReadSeeker, size int64, contentType string) (Info, error)
	Open(ctx context.Context, key string) (ReadSeekCloser, Info, error)
	Stat(ctx context.Context, key string) (Info, error)
	Delete(ctx context.Context, key string) error
	List(ctx context.Context, prefix string) ([]Info, error)
	Backend() string
	Close() error
}

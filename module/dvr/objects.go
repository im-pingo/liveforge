package dvr

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"time"

	"github.com/im-pingo/liveforge/internal/objectstore"
)

const (
	dvrObjectPrefix       = "dvr"
	dvrObjectHealthProbe  = "dvr/.liveforge-health"
	dvrSegmentContentType = "video/mp2t"
	dvrObjectOpTimeout    = 30 * time.Second
	dvrObjectListTimeout  = 10 * time.Second
)

// dvrObjectBackend stores finalized DVR segments outside the local disk.
type dvrObjectBackend interface {
	putSegment(ctx context.Context, streamKey, filename string, reader io.ReadSeeker, size int64) error
	openSegment(ctx context.Context, streamKey, filename string) (objectstore.ReadSeekCloser, time.Time, error)
	removeSegment(ctx context.Context, streamKey, filename string) error
	listSegments(ctx context.Context, streamKey string) ([]objectstore.Info, error)
	probe(ctx context.Context) error
	Backend() string
	Close() error
}

type dvrObjectStore struct {
	store objectstore.Store
}

func newDVRObjectStore(store objectstore.Store) *dvrObjectStore {
	return &dvrObjectStore{store: store}
}

func dvrObjectKey(streamKey, filename string) string {
	return path.Join(dvrObjectPrefix, streamKey, filename)
}

func (o *dvrObjectStore) putSegment(ctx context.Context, streamKey, filename string, reader io.ReadSeeker, size int64) error {
	if _, err := o.store.Put(ctx, dvrObjectKey(streamKey, filename), reader, size, dvrSegmentContentType); err != nil {
		return fmt.Errorf("dvr: upload segment %s: %w", filename, err)
	}
	return nil
}

func (o *dvrObjectStore) openSegment(ctx context.Context, streamKey, filename string) (objectstore.ReadSeekCloser, time.Time, error) {
	reader, info, err := o.store.Open(ctx, dvrObjectKey(streamKey, filename))
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("dvr: open segment %s: %w", filename, err)
	}
	return reader, info.ModTime, nil
}

func (o *dvrObjectStore) removeSegment(ctx context.Context, streamKey, filename string) error {
	err := o.store.Delete(ctx, dvrObjectKey(streamKey, filename))
	if errors.Is(err, objectstore.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("dvr: delete segment %s: %w", filename, err)
	}
	return nil
}

func (o *dvrObjectStore) listSegments(ctx context.Context, streamKey string) ([]objectstore.Info, error) {
	dir := path.Join(dvrObjectPrefix, streamKey)
	infos, err := o.store.List(ctx, dir+"/")
	if err != nil {
		return nil, fmt.Errorf("dvr: list segments: %w", err)
	}
	segments := make([]objectstore.Info, 0, len(infos))
	for _, info := range infos {
		if path.Dir(info.Key) != dir {
			continue
		}
		if parseSeqNum(path.Base(info.Key)) < 0 {
			continue
		}
		segments = append(segments, info)
	}
	return segments, nil
}

func (o *dvrObjectStore) probe(ctx context.Context) error {
	if _, err := o.store.List(ctx, dvrObjectHealthProbe); err != nil {
		return fmt.Errorf("dvr: object storage probe: %w", err)
	}
	return nil
}

func (o *dvrObjectStore) Backend() string { return o.store.Backend() }

func (o *dvrObjectStore) Close() error { return o.store.Close() }

var _ dvrObjectBackend = (*dvrObjectStore)(nil)

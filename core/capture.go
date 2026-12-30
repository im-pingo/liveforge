package core

import (
	"context"
	"errors"
	"time"
)

// ErrRewindUnavailable is wrapped by CaptureRewindService errors when DVR is
// not enabled or no retained DVR segment covers the requested range, so callers
// can fall back to a live clip without retrying other failures.
var ErrRewindUnavailable = errors.New("rewind range is unavailable")

// CaptureArtifact describes one snapshot or clip produced by the capture
// module for an in-process consumer.
type CaptureArtifact struct {
	ID          string               `json:"id"`
	Kind        string               `json:"kind"`
	StreamKey   string               `json:"stream_key"`
	State       string               `json:"state"`
	ContentType string               `json:"content_type,omitempty"`
	SizeBytes   int64                `json:"size_bytes,omitempty"`
	DurationMS  int64                `json:"duration_ms,omitempty"`
	ContentPath string               `json:"content_path"`
	AIGC        *AIGCState           `json:"aigc,omitempty"`
	GB45438     *AIGCGB45438Document `json:"AIGC,omitempty"`
	Error       string               `json:"error,omitempty"`
	// Truncated reports that the clip covers less than the requested range,
	// for example because the publisher stopped or DVR had not retained it.
	Truncated bool `json:"truncated,omitempty"`
}

// CaptureService lets a module request capture artifacts without importing the
// capture module or calling the management HTTP API.
type CaptureService interface {
	Snapshot(ctx context.Context, streamKey string) (CaptureArtifact, error)
	Clip(ctx context.Context, streamKey string, duration time.Duration) (CaptureArtifact, error)
}

// CaptureRewindService lets a module request a clip of a retained DVR range
// expressed in the stream's media DTS milliseconds, without importing the
// capture module. Errors caused by missing DVR coverage wrap
// ErrRewindUnavailable; when ctx ends before the clip finishes, the queued
// clip job is cancelled.
type CaptureRewindService interface {
	RewindClip(ctx context.Context, streamKey string, fromMS, toMS int64) (CaptureArtifact, error)
}

// CaptureCatalog exposes retained capture artifacts to the management plane
// without importing the capture module.
type CaptureCatalog interface {
	CaptureArtifacts(limit int) []CaptureArtifact
}

// CaptureContentReader reads stored bytes for a ready capture artifact on
// behalf of an in-process consumer such as the MCP control plane. The reader
// must refuse to return more than maxBytes and report the artifact metadata.
type CaptureContentReader interface {
	CaptureContent(ctx context.Context, id string, maxBytes int64) ([]byte, CaptureArtifact, error)
}

// CaptureLookup resolves one retained capture artifact by ID.
type CaptureLookup interface {
	CaptureArtifact(id string) (CaptureArtifact, bool)
}

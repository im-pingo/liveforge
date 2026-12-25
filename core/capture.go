package core

import (
	"context"
	"time"
)

// CaptureArtifact describes one snapshot or clip produced by the capture
// module for an in-process consumer.
type CaptureArtifact struct {
	ID          string     `json:"id"`
	Kind        string     `json:"kind"`
	StreamKey   string     `json:"stream_key"`
	State       string     `json:"state"`
	ContentType string     `json:"content_type,omitempty"`
	SizeBytes   int64      `json:"size_bytes,omitempty"`
	DurationMS  int64      `json:"duration_ms,omitempty"`
	ContentPath string     `json:"content_path"`
	AIGC        *AIGCState `json:"aigc,omitempty"`
	Error       string     `json:"error,omitempty"`
}

// CaptureService lets a module request capture artifacts without importing the
// capture module or calling the management HTTP API.
type CaptureService interface {
	Snapshot(ctx context.Context, streamKey string) (CaptureArtifact, error)
	Clip(ctx context.Context, streamKey string, duration time.Duration) (CaptureArtifact, error)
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

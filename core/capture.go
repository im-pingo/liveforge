package core

import (
	"context"
	"time"
)

// CaptureArtifact describes one snapshot or clip produced by the capture
// module for an in-process consumer.
type CaptureArtifact struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	State       string `json:"state"`
	ContentType string `json:"content_type,omitempty"`
	SizeBytes   int64  `json:"size_bytes,omitempty"`
	DurationMS  int64  `json:"duration_ms,omitempty"`
	ContentPath string `json:"content_path"`
	Error       string `json:"error,omitempty"`
}

// CaptureService lets a module request capture artifacts without importing the
// capture module or calling the management HTTP API.
type CaptureService interface {
	Snapshot(ctx context.Context, streamKey string) (CaptureArtifact, error)
	Clip(ctx context.Context, streamKey string, duration time.Duration) (CaptureArtifact, error)
}

package capture

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/im-pingo/liveforge/core"
)

// Snapshot captures one JPEG for streamKey and waits for the artifact to
// complete. It implements core.CaptureService for in-process consumers.
func (m *Module) Snapshot(ctx context.Context, streamKey string) (core.CaptureArtifact, error) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled || m.store == nil {
		return core.CaptureArtifact{}, errDisabled
	}
	stream, ok := m.server.StreamHub().Find(streamKey)
	if !ok || stream.State() == core.StreamStateDestroying {
		return core.CaptureArtifact{}, fmt.Errorf("stream %q not found", streamKey)
	}
	if err := m.allowCapture(streamKey); err != nil {
		return core.CaptureArtifact{}, err
	}
	wait := 2 * time.Second
	if cfg.SnapshotTimeout < wait {
		wait = cfg.SnapshotTimeout / 2
	}
	slotCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	select {
	case m.snapshotSlots <- struct{}{}:
		defer func() { <-m.snapshotSlots }()
	case <-slotCtx.Done():
		m.rejected.Add(1)
		return core.CaptureArtifact{}, errors.New("capture capacity is exhausted")
	}

	started := time.Now()
	artifact, err := m.store.create(KindSnapshot, streamKey)
	if err != nil {
		m.observeSnapshot(time.Since(started), err)
		return core.CaptureArtifact{}, err
	}
	m.store.setAIGC(artifact.ID, stream.AIGCState())
	if err := m.captureSnapshot(ctx, stream, artifact); err != nil {
		m.observeSnapshot(time.Since(started), err)
		m.failArtifact(artifact.ID, err)
		failed, _ := m.store.get(artifact.ID)
		return captureArtifact(failed), err
	}
	m.observeSnapshot(time.Since(started), nil)
	m.snapshots.Add(1)
	ready, _ := m.store.get(artifact.ID)
	return captureArtifact(ready), nil
}

// Clip remuxes a bounded clip for streamKey and waits for the worker to finish
// or the context to expire. It implements core.CaptureService.
func (m *Module) Clip(ctx context.Context, streamKey string, duration time.Duration) (core.CaptureArtifact, error) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled || m.store == nil || m.clips == nil {
		return core.CaptureArtifact{}, errDisabled
	}
	stream, ok := m.server.StreamHub().Find(streamKey)
	if !ok || stream.State() == core.StreamStateDestroying {
		return core.CaptureArtifact{}, fmt.Errorf("stream %q not found", streamKey)
	}
	if err := m.allowCapture(streamKey); err != nil {
		return core.CaptureArtifact{}, err
	}
	if duration <= 0 {
		duration = cfg.DefaultClipDuration
	}
	if duration > cfg.MaxClipDuration {
		return core.CaptureArtifact{}, fmt.Errorf("clip duration must not exceed %s", cfg.MaxClipDuration)
	}
	artifact, err := m.store.create(KindClip, streamKey)
	if err != nil {
		return core.CaptureArtifact{}, err
	}
	m.store.setAIGC(artifact.ID, stream.AIGCState())
	request := &clipRequest{artifact: artifact, stream: stream, duration: duration, waiter: ctx}
	select {
	case m.clips <- request:
	default:
		m.rejected.Add(1)
		m.store.fail(artifact.ID, errors.New("capture queue is full"))
		failed, _ := m.store.get(artifact.ID)
		return captureArtifact(failed), errors.New("capture queue is full")
	}
	return m.waitClip(ctx, artifact.ID)
}

// RewindClip remuxes a bounded range of retained DVR segments for streamKey
// and waits for the worker to finish or the context to expire. It implements
// core.CaptureRewindService. The range is expressed in the stream's media DTS
// milliseconds, matching analysis event windows.
func (m *Module) RewindClip(ctx context.Context, streamKey string, fromMS, toMS int64) (core.CaptureArtifact, error) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled || m.store == nil || m.clips == nil {
		return core.CaptureArtifact{}, errDisabled
	}
	if !matchPattern(cfg.StreamPattern, streamKey) {
		return core.CaptureArtifact{}, fmt.Errorf("stream %q is not enabled for capture", streamKey)
	}
	if fromMS < 0 || toMS <= fromMS {
		return core.CaptureArtifact{}, errors.New("rewind range must be a non-negative increasing DTS range")
	}
	window := clipRange{from: clipPoint{dts: fromMS}, to: clipPoint{dts: toMS}}
	if toMS-fromMS > cfg.MaxClipDuration.Milliseconds() {
		return core.CaptureArtifact{}, fmt.Errorf("clip range must not exceed %.0f seconds", cfg.MaxClipDuration.Seconds())
	}
	if _, err := m.resolveRewindClip(streamKey, window); err != nil {
		if errors.Is(err, errDVRUnavailable) || errors.Is(err, errClipRangeUnavailable) {
			return core.CaptureArtifact{}, fmt.Errorf("%w: %w", core.ErrRewindUnavailable, err)
		}
		return core.CaptureArtifact{}, err
	}
	if err := m.allowCapture(streamKey); err != nil {
		return core.CaptureArtifact{}, err
	}
	artifact, err := m.store.create(KindClip, streamKey)
	if err != nil {
		return core.CaptureArtifact{}, err
	}
	if stream, ok := m.server.StreamHub().Find(streamKey); ok {
		m.store.setAIGC(artifact.ID, stream.AIGCState())
	}
	request := &clipRequest{artifact: artifact, streamKey: streamKey, rewind: &window, waiter: ctx}
	select {
	case m.clips <- request:
	default:
		m.rejected.Add(1)
		m.store.fail(artifact.ID, errors.New("capture queue is full"))
		failed, _ := m.store.get(artifact.ID)
		return captureArtifact(failed), errors.New("capture queue is full")
	}
	return m.waitClip(ctx, artifact.ID)
}

// waitClip polls one queued clip artifact until it is ready, failed, or the
// context expires.
func (m *Module) waitClip(ctx context.Context, id string) (core.CaptureArtifact, error) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		current, ok := m.store.get(id)
		if !ok {
			return core.CaptureArtifact{ID: id}, errors.New("capture artifact no longer exists")
		}
		switch current.State {
		case StateReady:
			return captureArtifact(current), nil
		case StateFailed:
			if current.Error != "" {
				return captureArtifact(current), errors.New(current.Error)
			}
			return captureArtifact(current), errors.New("capture failed")
		}
		select {
		case <-ctx.Done():
			return captureArtifact(current), ctx.Err()
		case <-ticker.C:
		}
	}
}

func captureArtifact(artifact Artifact) core.CaptureArtifact {
	return core.CaptureArtifact{
		ID:          artifact.ID,
		Kind:        string(artifact.Kind),
		StreamKey:   artifact.StreamKey,
		State:       string(artifact.State),
		ContentType: artifact.ContentType,
		SizeBytes:   artifact.SizeBytes,
		DurationMS:  artifact.DurationMS,
		ContentPath: apiPrefix + "/" + artifact.ID + "/content",
		AIGC:        artifact.AIGC,
		GB45438:     artifact.GB45438,
		Error:       artifact.Error,
		Truncated:   artifact.Truncated,
	}
}

// CaptureArtifacts returns retained artifacts newest-first for the management
// plane. It implements core.CaptureCatalog.
func (m *Module) CaptureArtifacts(limit int) []core.CaptureArtifact {
	if m.store == nil {
		return nil
	}
	if limit <= 0 {
		limit = defaultListLimit
	} else if limit > maxListLimit {
		limit = maxListLimit
	}
	stored := m.store.list(limit)
	out := make([]core.CaptureArtifact, 0, len(stored))
	for _, artifact := range stored {
		out = append(out, captureArtifact(artifact))
	}
	return out
}

// CaptureContent returns the bytes of a ready capture artifact up to maxBytes.
// It implements core.CaptureContentReader for in-process consumers.
func (m *Module) CaptureContent(ctx context.Context, id string, maxBytes int64) ([]byte, core.CaptureArtifact, error) {
	if m.store == nil {
		return nil, core.CaptureArtifact{}, errDisabled
	}
	if maxBytes <= 0 {
		return nil, core.CaptureArtifact{}, errors.New("capture content byte limit must be positive")
	}
	reader, artifact, ok := m.store.open(ctx, id)
	if !ok {
		return nil, core.CaptureArtifact{}, fmt.Errorf("capture artifact %q not found", id)
	}
	defer reader.Close()
	converted := captureArtifact(artifact)
	if artifact.SizeBytes > maxBytes {
		return nil, converted, fmt.Errorf("capture artifact %q is %d bytes, exceeding the %d byte limit", id, artifact.SizeBytes, maxBytes)
	}
	data, err := io.ReadAll(io.LimitReader(reader, maxBytes+1))
	if err != nil {
		return nil, converted, fmt.Errorf("read capture artifact %q: %w", id, err)
	}
	if int64(len(data)) > maxBytes {
		return nil, converted, fmt.Errorf("capture artifact %q exceeds the %d byte limit", id, maxBytes)
	}
	return data, converted, nil
}

// CaptureArtifact returns one retained capture artifact by ID. It implements
// core.CaptureLookup.
func (m *Module) CaptureArtifact(id string) (core.CaptureArtifact, bool) {
	if m.store == nil {
		return core.CaptureArtifact{}, false
	}
	artifact, ok := m.store.get(id)
	if !ok {
		return core.CaptureArtifact{}, false
	}
	return captureArtifact(artifact), true
}

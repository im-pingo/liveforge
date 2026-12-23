package capture

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

const (
	defaultListLimit = 50
	maxListLimit     = 200
	maxClipBodyBytes = 8 << 10
)

// registerAPI binds the capture endpoints. Creating artifacts is stream
// consumption, so viewers may snapshot and clip streams they can already read.
func registerAPI(s *core.Server, m *Module) {
	s.RegisterAPIHandler("POST "+apiPrefix+"/snapshot/{stream_key...}",
		core.WithAPIPermission("streams:read", http.HandlerFunc(m.handleSnapshot)))
	s.RegisterAPIHandler("POST "+apiPrefix+"/clips/{stream_key...}",
		core.WithAPIPermission("streams:read", http.HandlerFunc(m.handleCreateClip)))
	s.RegisterAPIHandler("GET "+apiPrefix,
		core.WithAPIPermission("streams:read", http.HandlerFunc(m.handleList)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/status",
		core.WithAPIPermission("server:read", http.HandlerFunc(m.handleStatus)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/{capture_id}",
		core.WithAPIPermission("streams:read", http.HandlerFunc(m.handleGet)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/{capture_id}/content",
		core.WithAPIPermission("streams:read", http.HandlerFunc(m.handleContent)))
}

func (m *Module) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled || m.store == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errDisabled.Error()})
		return
	}
	stream, ok := m.lookupStream(w, r, cfg)
	if !ok {
		return
	}
	key := streamKeyFromRequest(r)
	if err := m.allowCapture(key); err != nil {
		writeJSON(w, captureHTTPStatus(err), map[string]string{"error": err.Error()})
		return
	}

	wait := 2 * time.Second
	if cfg.SnapshotTimeout < wait {
		wait = cfg.SnapshotTimeout / 2
	}
	slotCtx, cancel := context.WithTimeout(r.Context(), wait)
	defer cancel()
	select {
	case m.snapshotSlots <- struct{}{}:
		defer func() { <-m.snapshotSlots }()
	case <-slotCtx.Done():
		m.rejected.Add(1)
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "capture capacity is exhausted"})
		return
	}

	artifact, err := m.store.create(KindSnapshot, key)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	m.store.setAIGC(artifact.ID, stream.AIGCState())
	if err := m.captureSnapshot(r.Context(), stream, artifact); err != nil {
		m.failArtifact(artifact.ID, err)
		failed, _ := m.store.get(artifact.ID)
		writeJSON(w, captureHTTPStatus(err), failed)
		return
	}
	m.snapshots.Add(1)
	ready, _ := m.store.get(artifact.ID)
	writeJSON(w, http.StatusOK, ready)
}

func (m *Module) handleCreateClip(w http.ResponseWriter, r *http.Request) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled || m.store == nil || m.clips == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errDisabled.Error()})
		return
	}
	stream, ok := m.lookupStream(w, r, cfg)
	if !ok {
		return
	}

	duration, err := clipDuration(r, w, cfg)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	key := streamKeyFromRequest(r)
	if quotaErr := m.allowCapture(key); quotaErr != nil {
		writeJSON(w, captureHTTPStatus(quotaErr), map[string]string{"error": quotaErr.Error()})
		return
	}
	artifact, err := m.store.create(KindClip, key)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	m.store.setAIGC(artifact.ID, stream.AIGCState())
	request := &clipRequest{artifact: artifact, stream: stream, duration: duration}
	select {
	case m.clips <- request:
		writeJSON(w, http.StatusAccepted, artifact)
	default:
		m.rejected.Add(1)
		m.store.fail(artifact.ID, errors.New("capture queue is full"))
		failed, _ := m.store.get(artifact.ID)
		writeJSON(w, http.StatusTooManyRequests, failed)
	}
}

func (m *Module) handleList(w http.ResponseWriter, r *http.Request) {
	if m.store == nil {
		writeJSON(w, http.StatusOK, map[string]any{"captures": []Artifact{}})
		return
	}
	limit := defaultListLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 || parsed > maxListLimit {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": fmt.Sprintf("limit must be between 1 and %d", maxListLimit),
			})
			return
		}
		limit = parsed
	}
	writeJSON(w, http.StatusOK, map[string]any{"captures": m.store.list(limit)})
}

func (m *Module) handleGet(w http.ResponseWriter, r *http.Request) {
	artifact, ok := m.lookupArtifact(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, artifact)
}

func (m *Module) handleContent(w http.ResponseWriter, r *http.Request) {
	artifact, ok := m.lookupArtifact(w, r)
	if !ok {
		return
	}
	switch artifact.State {
	case StateRunning:
		writeJSON(w, http.StatusConflict, map[string]string{"error": "capture is still running"})
		return
	case StateFailed:
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": artifact.Error})
		return
	}
	file, ready, ok := m.store.open(r.Context(), artifact.ID)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "capture content is unavailable"})
		return
	}
	defer file.Close()

	modTime := ready.CreatedAt
	if ready.CompletedAt != nil {
		modTime = *ready.CompletedAt
	}
	w.Header().Set("Content-Type", ready.ContentType)
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename=%q", artifactFilename(ready)))
	http.ServeContent(w, r, artifactFilename(ready), modTime, file)
}

func (m *Module) lookupStream(w http.ResponseWriter, r *http.Request, cfg *config.CaptureConfig) (*core.Stream, bool) {
	key := streamKeyFromRequest(r)
	if key == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing stream key"})
		return nil, false
	}
	if !matchPattern(cfg.StreamPattern, key) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "stream is not enabled for capture"})
		return nil, false
	}
	stream, found := m.server.StreamHub().Find(key)
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "stream not found"})
		return nil, false
	}
	if stream.State() != core.StreamStatePublishing {
		writeJSON(w, http.StatusConflict, map[string]string{"error": errStreamNotPublishing.Error()})
		return nil, false
	}
	return stream, true
}

func (m *Module) lookupArtifact(w http.ResponseWriter, r *http.Request) (Artifact, bool) {
	id := r.PathValue("capture_id")
	if !validArtifactID(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid capture id"})
		return Artifact{}, false
	}
	if m.store == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "capture not found"})
		return Artifact{}, false
	}
	artifact, ok := m.store.get(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "capture not found"})
		return Artifact{}, false
	}
	return artifact, true
}

func streamKeyFromRequest(r *http.Request) string {
	key := strings.TrimPrefix(r.PathValue("stream_key"), "/")
	return strings.TrimSpace(key)
}

type clipBody struct {
	DurationSeconds float64 `json:"duration_seconds"`
}

func clipDuration(r *http.Request, w http.ResponseWriter, cfg *config.CaptureConfig) (time.Duration, error) {
	var body clipBody
	if r.Body != nil {
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxClipBodyBytes))
		if err := decoder.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			return 0, errors.New("invalid clip request body")
		}
	}
	duration := cfg.DefaultClipDuration
	if body.DurationSeconds != 0 {
		if math.IsNaN(body.DurationSeconds) || math.IsInf(body.DurationSeconds, 0) || body.DurationSeconds <= 0 {
			return 0, errors.New("duration_seconds must be a positive number")
		}
		if body.DurationSeconds > cfg.MaxClipDuration.Seconds() {
			return 0, fmt.Errorf("duration_seconds must not exceed %.0f", cfg.MaxClipDuration.Seconds())
		}
		duration = time.Duration(body.DurationSeconds * float64(time.Second))
	}
	if duration < time.Second {
		return 0, errors.New("duration_seconds must be at least 1")
	}
	if duration > cfg.MaxClipDuration {
		return 0, fmt.Errorf("duration_seconds must not exceed %.0f", cfg.MaxClipDuration.Seconds())
	}
	return duration, nil
}

func captureHTTPStatus(err error) int {
	switch {
	case errors.Is(err, errDisabled):
		return http.StatusServiceUnavailable
	case errors.Is(err, errStreamNotPublishing):
		return http.StatusConflict
	case errors.Is(err, errNoVideo), errors.Is(err, errNoMedia),
		errors.Is(err, errUnsupportedVideo), errors.Is(err, errArtifactTooLarge):
		return http.StatusUnprocessableEntity
	case errors.Is(err, errSnapshotTimeout):
		return http.StatusGatewayTimeout
	case errors.Is(err, errCapacity), errors.Is(err, core.ErrQuotaExceeded):
		return http.StatusTooManyRequests
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, os.ErrNotExist):
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

func artifactFilename(artifact Artifact) string {
	name := strings.NewReplacer("/", "_", "\\", "_", "\"", "", "\r", "", "\n", "").Replace(artifact.StreamKey)
	if name == "" {
		name = "capture"
	}
	if len(name) > 64 {
		name = name[:64]
	}
	ext := ".bin"
	switch artifact.Kind {
	case KindSnapshot:
		ext = ".jpg"
	case KindClip:
		ext = ".mp4"
	}
	return name + "-" + artifact.ID + ext
}

func writeJSON(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}

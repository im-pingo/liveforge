package capture

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os/exec"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/internal/objectstore"
)

const (
	apiPrefix       = "/api/v1/captures"
	cleanupInterval = 10 * time.Minute
)

var errDisabled = errors.New("capture is disabled")

// Module implements the optional on-demand snapshot and clip API. Snapshots
// are decoded by an external ffmpeg process; clips are remuxed in-process
// from the stream's encoded frames. LiveForge never runs a model or a video
// decoder in-process.
type Module struct {
	server  *core.Server
	cfg     atomic.Pointer[config.CaptureConfig]
	store   *Store
	command commandFunc
	metrics *captureMetrics

	ctx    context.Context
	cancel context.CancelFunc

	clips      chan *clipRequest
	workers    sync.WaitGroup
	closing    atomic.Bool
	activeJobs atomic.Int64

	snapshotSlots chan struct{}

	snapshots atomic.Uint64
	clipsDone atomic.Uint64
	failed    atomic.Uint64
	rejected  atomic.Uint64
	quotaHits atomic.Uint64
	lastError atomic.Value
}

// Status is the bounded operator view of the capture module.
type Status struct {
	Enabled       bool   `json:"enabled"`
	OutputDir     string `json:"output_dir,omitempty"`
	StreamPattern string `json:"stream_pattern"`
	ActiveJobs    int64  `json:"active_jobs"`
	Snapshots     uint64 `json:"snapshots"`
	Clips         uint64 `json:"clips"`
	Failed        uint64 `json:"failed"`
	Rejected      uint64 `json:"rejected"`
	QuotaRejects  uint64 `json:"quota_rejects"`
	LastError     string `json:"last_error,omitempty"`
}

// NewModule creates a new capture module.
func NewModule() *Module {
	ctx, cancel := context.WithCancel(context.Background())
	m := &Module{
		ctx:     ctx,
		cancel:  cancel,
		command: exec.CommandContext,
		metrics: newCaptureMetrics(),
		clips:   make(chan *clipRequest),
	}
	m.lastError.Store("")
	return m
}

// Name returns the module name.
func (m *Module) Name() string { return "capture" }

// Init stores capture policy, binds the artifact directory, and starts the
// clip workers and status endpoint.
func (m *Module) Init(s *core.Server) error {
	m.server = s
	cfg := s.Config().Capture
	m.cfg.Store(&cfg)
	m.snapshotSlots = make(chan struct{}, positive(cfg.MaxConcurrent, 1))

	registerAPI(s, m)

	if !cfg.Enabled {
		slog.Info("disabled", "module", "capture")
		return nil
	}
	root, err := captureRoot(cfg)
	if err != nil {
		return err
	}
	var objects objectstore.Store
	if strings.EqualFold(strings.TrimSpace(cfg.Storage), "s3") {
		s3Store, storeErr := objectstore.NewS3Store(s.Config().Storage.S3)
		if storeErr != nil {
			return fmt.Errorf("capture storage: %w", storeErr)
		}
		objects = s3Store
	}
	store, err := NewStore(root, cfg.MaxArtifacts, cfg.Retention, objects)
	if err != nil {
		return err
	}
	m.store = store
	m.store.onReady = m.onArtifactReady
	if objects != nil {
		reapCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		store.ReapObjects(reapCtx, time.Now())
		cancel()
	}
	m.clips = make(chan *clipRequest, cfg.QueueSize)
	for range cfg.MaxConcurrent {
		m.workers.Add(1)
		go m.clipWorker()
	}
	m.workers.Add(1)
	go m.cleanupLoop()
	storageBackend := "local"
	if objects != nil {
		storageBackend = objects.Backend()
	}
	slog.Info("enabled", "module", "capture", "pattern", cfg.StreamPattern,
		"output_dir", root, "storage", storageBackend, "ffmpeg", cfg.FFmpegPath, "workers", cfg.MaxConcurrent)
	return nil
}

// Hooks returns no hooks: capture is strictly on demand.
func (m *Module) Hooks() []core.HookRegistration { return nil }

// PrepareReload validates candidate policy. Enabled state, the artifact
// directory, and worker pool bounds are process lifecycle settings and stay
// at their Init values; every other field applies to new requests.
func (m *Module) PrepareReload(s *core.Server) (func(), error) {
	cfg := s.Config().Capture
	if current := m.cfg.Load(); current != nil {
		cfg.Enabled = current.Enabled
		cfg.Storage = current.Storage
		cfg.OutputDir = current.OutputDir
		cfg.MaxConcurrent = current.MaxConcurrent
		cfg.QueueSize = current.QueueSize
		cfg.MaxArtifacts = current.MaxArtifacts
	}
	return func() { m.cfg.Store(&cfg) }, nil
}

// OnReload applies capture policy to new requests.
func (m *Module) OnReload(s *core.Server) error {
	commit, err := m.PrepareReload(s)
	if err != nil {
		return err
	}
	commit()
	return nil
}

// Close stops workers and rejects queued clip requests. A running clip
// finalizes the frames it already wrote.
func (m *Module) Close() error {
	if m.closing.Swap(true) {
		return nil
	}
	m.cancel()
	if m.clips != nil {
		for {
			select {
			case req := <-m.clips:
				if req != nil && m.store != nil {
					m.store.fail(req.artifact.ID, errDisabled)
				}
			default:
				m.workers.Wait()
				return nil
			}
		}
	}
	m.workers.Wait()
	return nil
}

func (m *Module) clipWorker() {
	defer m.workers.Done()
	for {
		select {
		case <-m.ctx.Done():
			return
		case req, ok := <-m.clips:
			if !ok || req == nil {
				return
			}
			m.activeJobs.Add(1)
			m.runClip(m.ctx, req)
			m.activeJobs.Add(-1)
		}
	}
}

func (m *Module) cleanupLoop() {
	defer m.workers.Done()
	ticker := time.NewTicker(cleanupInterval)
	defer ticker.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case now := <-ticker.C:
			if m.store != nil {
				m.store.cleanup(now.UTC())
			}
		}
	}
}

func (m *Module) failArtifact(id string, err error) {
	m.failed.Add(1)
	m.setLastError(err.Error())
	if m.store != nil {
		m.store.fail(id, err)
	}
	slog.Warn("capture failed", "module", "capture", "id", id, "error", err)
}

func (m *Module) setLastError(message string) {
	if len(message) > 512 {
		message = message[:512]
	}
	m.lastError.Store(message)
}

// quotaService resolves the optional tenant quota module.
func (m *Module) quotaService() core.QuotaService {
	if m == nil || m.server == nil {
		return nil
	}
	service, _ := m.server.ModuleByName("quota").(core.QuotaService)
	return service
}

// allowCapture applies the tenant capture byte budget before creating an
// artifact. Recorded artifact bytes keep the budget authoritative.
func (m *Module) allowCapture(streamKey string) error {
	quota := m.quotaService()
	if quota == nil {
		return nil
	}
	if err := quota.AllowCapture(streamKey); err != nil {
		m.quotaHits.Add(1)
		return err
	}
	return nil
}

// onArtifactReady records completed artifact bytes and publishes the capture
// event consumed by control-plane subscriptions and metrics.
func (m *Module) onArtifactReady(artifact Artifact) {
	m.recordArtifactBytes(artifact)
	if m.server == nil {
		return
	}
	if err := m.server.GetEventBus().Emit(core.EventCapture, &core.EventContext{
		StreamKey: artifact.StreamKey,
		Extra: map[string]any{
			"capture_id": artifact.ID,
			"kind":       string(artifact.Kind),
		},
	}); err != nil {
		slog.Error("capture event admission failed", "module", "capture", "id", artifact.ID, "error", err)
	}
}

// recordArtifactBytes accounts completed artifact bytes against the tenant's
// rolling cost window.
func (m *Module) recordArtifactBytes(artifact Artifact) {
	if artifact.SizeBytes <= 0 || artifact.StreamKey == "" {
		return
	}
	if quota := m.quotaService(); quota != nil {
		quota.RecordCaptureBytes(artifact.StreamKey, artifact.SizeBytes)
	}
}

func (m *Module) status() Status {
	cfg := m.cfg.Load()
	st := Status{ActiveJobs: m.activeJobs.Load()}
	if cfg != nil {
		st.Enabled = cfg.Enabled
		st.OutputDir = cfg.OutputDir
		st.StreamPattern = cfg.StreamPattern
	}
	st.Snapshots = m.snapshots.Load()
	st.Clips = m.clipsDone.Load()
	st.Failed = m.failed.Load()
	st.Rejected = m.rejected.Load()
	st.QuotaRejects = m.quotaHits.Load()
	if value, ok := m.lastError.Load().(string); ok {
		st.LastError = value
	}
	return st
}

func (m *Module) handleStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, m.status())
}

func captureRoot(cfg config.CaptureConfig) (string, error) {
	return config.ResolveUserPath(cfg.OutputDir)
}

// matchPattern applies the same complete-key glob semantics as record,
// DVR, analyze, and moderation.
func matchPattern(pattern, key string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" || pattern == "*" {
		return true
	}
	matched, err := path.Match(pattern, key)
	return err == nil && matched
}

func positive(value, fallback int) int {
	if value > 0 {
		return value
	}
	return fallback
}

var (
	_ core.Reloadable     = (*Module)(nil)
	_ core.ReloadPreparer = (*Module)(nil)
)

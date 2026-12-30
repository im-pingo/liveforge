package quota

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

const (
	quotaStateVersion           = 1
	quotaStateFileMaxBytes      = 1 << 20
	defaultQuotaPersistInterval = 30 * time.Second
	quotaPersistErrorMaxBytes   = 512
)

// persistedQuotaState is the on-disk quota usage state. Live attachment counts
// are instantaneous and never persisted; counters and the rolling-window
// buckets are.
type persistedQuotaState struct {
	Version     int                        `json:"version"`
	SavedAt     time.Time                  `json:"saved_at"`
	BucketNanos int64                      `json:"bucket_nanos,omitempty"`
	Tenants     map[string]persistedTenant `json:"tenants"`
}

type persistedTenant struct {
	Counters core.QuotaCounters `json:"counters"`
	Buckets  []persistedBucket  `json:"buckets,omitempty"`
}

type persistedBucket struct {
	Slot         int64 `json:"slot"`
	CaptureBytes int64 `json:"capture_bytes,omitempty"`
	AnalyzeBytes int64 `json:"analyze_bytes,omitempty"`
	VoiceSeconds int64 `json:"voice_seconds,omitempty"`
}

// quotaPersister owns the quota state file. Writes go through a temp file and
// an atomic rename, are serialized, and are performed on the flush interval
// and once more on Close.
type quotaPersister struct {
	root *os.Root
	name string

	mu        sync.Mutex
	healthy   bool
	lastSaved time.Time
	lastError string

	stop chan struct{}
	done chan struct{}

	once     sync.Once
	closeErr error
}

// newQuotaPersister opens the state directory and restores any existing state
// file. A missing file starts empty; an unreadable, corrupt, or unsupported
// file is an error so persistence is never silently disabled.
func newQuotaPersister(cfg config.QuotaPersistConfig) (*quotaPersister, *persistedQuotaState, error) {
	path, err := config.ResolveUserPath(cfg.Path)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve quota persist path: %w", err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, nil, fmt.Errorf("create quota persist directory: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("open quota persist directory: %w", err)
	}
	p := &quotaPersister{
		root:    root,
		name:    filepath.Base(path),
		healthy: true,
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	state, err := p.load()
	if err != nil {
		_ = root.Close()
		return nil, nil, err
	}
	if state != nil {
		p.lastSaved = state.SavedAt
	}
	return p, state, nil
}

func (p *quotaPersister) load() (*persistedQuotaState, error) {
	info, err := p.root.Lstat(p.name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect quota state file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("quota state file must be a regular file")
	}
	if info.Size() > quotaStateFileMaxBytes {
		return nil, fmt.Errorf("quota state file exceeds %d bytes", quotaStateFileMaxBytes)
	}
	file, err := p.root.OpenFile(p.name, os.O_RDONLY, 0)
	if err != nil {
		return nil, fmt.Errorf("open quota state file: %w", err)
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat quota state file: %w", err)
	}
	linked, err := p.root.Lstat(p.name)
	if err != nil || !linked.Mode().IsRegular() || !os.SameFile(opened, linked) {
		return nil, errors.New("quota state file must be a regular file and must not be replaced while reading")
	}
	data, err := io.ReadAll(io.LimitReader(file, quotaStateFileMaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read quota state file: %w", err)
	}
	if len(data) > quotaStateFileMaxBytes {
		return nil, fmt.Errorf("quota state file exceeds %d bytes", quotaStateFileMaxBytes)
	}
	var state persistedQuotaState
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, fmt.Errorf("decode quota state file: %w", err)
	}
	if state.Version != quotaStateVersion {
		return nil, fmt.Errorf("unsupported quota state version %d", state.Version)
	}
	if err := validatePersistedState(&state); err != nil {
		return nil, err
	}
	return &state, nil
}

func validatePersistedState(state *persistedQuotaState) error {
	for name, tenant := range state.Tenants {
		seen := make(map[int64]struct{}, len(tenant.Buckets))
		for i, bucket := range tenant.Buckets {
			if bucket.CaptureBytes < 0 || bucket.AnalyzeBytes < 0 || bucket.VoiceSeconds < 0 {
				return fmt.Errorf("quota state tenant %q bucket %d has negative metrics", name, i)
			}
			if _, duplicate := seen[bucket.Slot]; duplicate {
				return fmt.Errorf("quota state tenant %q contains duplicate bucket slot %d", name, bucket.Slot)
			}
			seen[bucket.Slot] = struct{}{}
		}
	}
	return nil
}

// save snapshots the module state and writes the state file. Failures are
// recorded in the status rather than stopping the ticker, so a transient disk
// error recovers on the next attempt.
func (p *quotaPersister) save(m *Module) error {
	state := m.snapshotPersistedState()
	data, err := json.Marshal(state)
	if err != nil {
		p.recordFailure(err)
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.write(data); err != nil {
		p.healthy = false
		p.lastError = truncatePersistError(err)
		slog.Warn("quota state save failed", "module", "quota", "error", err)
		return err
	}
	p.healthy = true
	p.lastError = ""
	p.lastSaved = state.SavedAt
	return nil
}

func (p *quotaPersister) recordFailure(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.healthy = false
	p.lastError = truncatePersistError(err)
	slog.Warn("quota state save failed", "module", "quota", "error", err)
}

func (p *quotaPersister) write(data []byte) error {
	if info, err := p.root.Lstat(p.name); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("quota state file must be a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect quota state file: %w", err)
	}
	tmp := p.name + ".tmp"
	if info, err := p.root.Lstat(tmp); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("quota state temp file must be a regular file")
		}
		if err := p.root.Remove(tmp); err != nil {
			return fmt.Errorf("remove stale quota state temp file: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect quota state temp file: %w", err)
	}
	file, err := p.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return fmt.Errorf("create quota state temp file: %w", err)
	}
	if _, err := file.Write(data); err != nil {
		return errors.Join(fmt.Errorf("write quota state temp file: %w", err), file.Close(), p.root.Remove(tmp))
	}
	if err := file.Sync(); err != nil {
		return errors.Join(fmt.Errorf("sync quota state temp file: %w", err), file.Close(), p.root.Remove(tmp))
	}
	if err := file.Close(); err != nil {
		return errors.Join(fmt.Errorf("close quota state temp file: %w", err), p.root.Remove(tmp))
	}
	if err := p.root.Rename(tmp, p.name); err != nil {
		return errors.Join(fmt.Errorf("replace quota state file: %w", err), p.root.Remove(tmp))
	}
	return nil
}

func (p *quotaPersister) run(m *Module, interval time.Duration) {
	defer close(p.done)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-ticker.C:
			_ = p.save(m)
		}
	}
}

// close stops the flush ticker, writes a final state file, and releases the
// directory handle. Repeated calls return the first result.
func (p *quotaPersister) close(m *Module) error {
	p.once.Do(func() {
		close(p.stop)
		<-p.done
		saveErr := p.save(m)
		p.mu.Lock()
		closeErr := p.root.Close()
		p.mu.Unlock()
		p.closeErr = errors.Join(saveErr, closeErr)
	})
	return p.closeErr
}

func (p *quotaPersister) status() *core.QuotaPersistStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	st := &core.QuotaPersistStatus{Enabled: true, Healthy: p.healthy, LastError: p.lastError}
	if !p.lastSaved.IsZero() {
		saved := p.lastSaved
		st.LastSavedAt = &saved
	}
	return st
}

// snapshotPersistedState copies tenant counters and live rolling-window
// buckets. Buckets outside the current window are dropped.
func (m *Module) snapshotPersistedState() persistedQuotaState {
	now := m.now()
	state := persistedQuotaState{Version: quotaStateVersion, SavedAt: now, Tenants: make(map[string]persistedTenant)}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, tenant := range m.tenants.tenants {
		st := m.states[tenant.limits.Name]
		if st == nil {
			continue
		}
		saved := persistedTenant{
			Counters: core.QuotaCounters{
				AdmittedPublishers:  st.admittedPublishers,
				AdmittedSubscribers: st.admittedSubscribers,
				RejectedPublishers:  st.rejectedPublishers,
				RejectedSubscribers: st.rejectedSubscribers,
				RejectedAnalyze:     st.rejectedAnalyze,
				RejectedVoice:       st.rejectedVoice,
				RejectedCapture:     st.rejectedCapture,
				RejectedRestream:    st.rejectedRestream,
			},
		}
		if st.window != nil && st.window.bucketNanos > 0 {
			state.BucketNanos = st.window.bucketNanos
			slot := now.UnixNano() / st.window.bucketNanos
			oldest := slot - int64(len(st.window.buckets)) + 1
			for _, b := range st.window.buckets {
				if b.slot < oldest || b.slot > slot {
					continue
				}
				if b.captureBytes == 0 && b.analyzeBytes == 0 && b.voiceSeconds == 0 {
					continue
				}
				saved.Buckets = append(saved.Buckets, persistedBucket{
					Slot:         b.slot,
					CaptureBytes: b.captureBytes,
					AnalyzeBytes: b.analyzeBytes,
					VoiceSeconds: b.voiceSeconds,
				})
			}
		}
		state.Tenants[tenant.limits.Name] = saved
	}
	return state
}

// restorePersistedState applies saved counters to the configured tenants and,
// when the window geometry is unchanged, restores rolling-window buckets that
// are still inside the current window. Tenants no longer configured are
// ignored.
func (m *Module) restorePersistedState(state *persistedQuotaState) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	for _, tenant := range m.tenants.tenants {
		saved, ok := state.Tenants[tenant.limits.Name]
		if !ok {
			continue
		}
		st := m.states[tenant.limits.Name]
		if st == nil {
			continue
		}
		c := saved.Counters
		st.admittedPublishers = c.AdmittedPublishers
		st.admittedSubscribers = c.AdmittedSubscribers
		st.rejectedPublishers = c.RejectedPublishers
		st.rejectedSubscribers = c.RejectedSubscribers
		st.rejectedAnalyze = c.RejectedAnalyze
		st.rejectedVoice = c.RejectedVoice
		st.rejectedCapture = c.RejectedCapture
		st.rejectedRestream = c.RejectedRestream
		if st.window == nil || st.window.bucketNanos <= 0 || state.BucketNanos != st.window.bucketNanos {
			continue
		}
		slot := now.UnixNano() / st.window.bucketNanos
		count := int64(len(st.window.buckets))
		oldest := slot - count + 1
		for _, b := range saved.Buckets {
			if b.Slot < oldest || b.Slot > slot {
				continue
			}
			idx := ((b.Slot % count) + count) % count
			st.window.buckets[idx] = metricBucket{
				slot:         b.Slot,
				captureBytes: b.CaptureBytes,
				analyzeBytes: b.AnalyzeBytes,
				voiceSeconds: b.VoiceSeconds,
			}
		}
	}
}

func truncatePersistError(err error) string {
	text := err.Error()
	if len(text) <= quotaPersistErrorMaxBytes {
		return text
	}
	cut := quotaPersistErrorMaxBytes
	for cut > 0 && (text[cut]&0xC0) == 0x80 {
		cut--
	}
	return text[:cut]
}

package billing

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

const (
	billingStateVersion         = 1
	billingStateFileMaxBytes    = 4 << 20
	billingPersistErrorMaxBytes = 512
)

// persistedBillingState is the on-disk billing state: the open period with
// each tenant's accrued usage and the retained closed periods.
type persistedBillingState struct {
	Version int                          `json:"version"`
	SavedAt time.Time                    `json:"saved_at"`
	Period  string                       `json:"period"`
	Usage   map[string]core.BillingUsage `json:"usage,omitempty"`
	History []persistedBillingPeriod     `json:"history,omitempty"`
}

type persistedBillingPeriod struct {
	Period  string                       `json:"period"`
	Tenants map[string]core.BillingUsage `json:"tenants"`
}

// billingPersister owns the billing state file. Writes go through a temp file
// and an atomic rename, are serialized, and are performed on the flush interval
// and once more on Close.
type billingPersister struct {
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

func newBillingPersister(cfg config.BillingPersistConfig) (*billingPersister, *persistedBillingState, error) {
	path, err := config.ResolveUserPath(cfg.Path)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve billing persist path: %w", err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, nil, fmt.Errorf("create billing persist directory: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("open billing persist directory: %w", err)
	}
	p := &billingPersister{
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

// startPersist opens the state file, restores saved usage, and starts the
// flush ticker.
func (m *Module) startPersist(cfg config.BillingConfig) error {
	persister, state, err := newBillingPersister(cfg.Persist)
	if err != nil {
		return fmt.Errorf("billing persist: %w", err)
	}
	if state != nil {
		m.restorePersistedState(state)
	}
	m.persist = persister
	interval := cfg.Persist.Interval
	if interval <= 0 {
		interval = config.BillingDefaultPersistInterval
	}
	go persister.run(m, interval)
	return nil
}

func (p *billingPersister) load() (*persistedBillingState, error) {
	info, err := p.root.Lstat(p.name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect billing state file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("billing state file must be a regular file")
	}
	if info.Size() > billingStateFileMaxBytes {
		return nil, fmt.Errorf("billing state file exceeds %d bytes", billingStateFileMaxBytes)
	}
	file, err := p.root.OpenFile(p.name, os.O_RDONLY, 0)
	if err != nil {
		return nil, fmt.Errorf("open billing state file: %w", err)
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat billing state file: %w", err)
	}
	linked, err := p.root.Lstat(p.name)
	if err != nil || !linked.Mode().IsRegular() || !os.SameFile(opened, linked) {
		return nil, errors.New("billing state file must be a regular file and must not be replaced while reading")
	}
	data, err := io.ReadAll(io.LimitReader(file, billingStateFileMaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read billing state file: %w", err)
	}
	if len(data) > billingStateFileMaxBytes {
		return nil, fmt.Errorf("billing state file exceeds %d bytes", billingStateFileMaxBytes)
	}
	var state persistedBillingState
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, fmt.Errorf("decode billing state file: %w", err)
	}
	if state.Version != billingStateVersion {
		return nil, fmt.Errorf("unsupported billing state version %d", state.Version)
	}
	if err := validatePersistedBillingState(&state); err != nil {
		return nil, err
	}
	return &state, nil
}

func validatePersistedBillingState(state *persistedBillingState) error {
	if !validPeriod(state.Period) {
		return fmt.Errorf("billing state period %q must use YYYY-MM format", state.Period)
	}
	if err := validatePersistedUsage(state.Usage); err != nil {
		return err
	}
	seen := make(map[string]struct{}, len(state.History))
	for i, entry := range state.History {
		if !validPeriod(entry.Period) {
			return fmt.Errorf("billing state history[%d] period %q must use YYYY-MM format", i, entry.Period)
		}
		if _, duplicate := seen[entry.Period]; duplicate {
			return fmt.Errorf("billing state history contains duplicate period %q", entry.Period)
		}
		seen[entry.Period] = struct{}{}
		if err := validatePersistedUsage(entry.Tenants); err != nil {
			return err
		}
	}
	return nil
}

func validatePersistedUsage(usage map[string]core.BillingUsage) error {
	for tenant, u := range usage {
		if strings.TrimSpace(tenant) == "" {
			return errors.New("billing state contains an empty tenant name")
		}
		if tenant != strings.TrimSpace(tenant) {
			return fmt.Errorf("billing state tenant name %q has surrounding whitespace", tenant)
		}
		if u.PublisherSeconds < 0 || u.SubscriberSeconds < 0 || u.VoiceSeconds < 0 || u.AnalyzeBytes < 0 || u.CaptureBytes < 0 {
			return fmt.Errorf("billing state tenant %q has negative usage", tenant)
		}
	}
	return nil
}

// save snapshots the module state and writes the state file. Failures are
// recorded in the status rather than stopping the ticker, so a transient disk
// error recovers on the next attempt.
func (p *billingPersister) save(m *Module) error {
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
		p.lastError = truncateBillingPersistError(err)
		slog.Warn("billing state save failed", "module", "billing", "error", err)
		return err
	}
	p.healthy = true
	p.lastError = ""
	p.lastSaved = state.SavedAt
	return nil
}

func (p *billingPersister) recordFailure(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.healthy = false
	p.lastError = truncateBillingPersistError(err)
	slog.Warn("billing state save failed", "module", "billing", "error", err)
}

func (p *billingPersister) write(data []byte) error {
	if info, err := p.root.Lstat(p.name); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("billing state file must be a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect billing state file: %w", err)
	}
	tmp := p.name + ".tmp"
	if info, err := p.root.Lstat(tmp); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("billing state temp file must be a regular file")
		}
		if err := p.root.Remove(tmp); err != nil {
			return fmt.Errorf("remove stale billing state temp file: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect billing state temp file: %w", err)
	}
	file, err := p.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return fmt.Errorf("create billing state temp file: %w", err)
	}
	if _, err := file.Write(data); err != nil {
		return errors.Join(fmt.Errorf("write billing state temp file: %w", err), file.Close(), p.root.Remove(tmp))
	}
	if err := file.Sync(); err != nil {
		return errors.Join(fmt.Errorf("sync billing state temp file: %w", err), file.Close(), p.root.Remove(tmp))
	}
	if err := file.Close(); err != nil {
		return errors.Join(fmt.Errorf("close billing state temp file: %w", err), p.root.Remove(tmp))
	}
	if err := p.root.Rename(tmp, p.name); err != nil {
		return errors.Join(fmt.Errorf("replace billing state file: %w", err), p.root.Remove(tmp))
	}
	return nil
}

func (p *billingPersister) run(m *Module, interval time.Duration) {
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
func (p *billingPersister) close(m *Module) error {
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

func (p *billingPersister) status() *core.BillingPersistStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	st := &core.BillingPersistStatus{Enabled: true, Healthy: p.healthy, LastError: p.lastError}
	if !p.lastSaved.IsZero() {
		saved := p.lastSaved
		st.LastSavedAt = &saved
	}
	return st
}

// snapshotPersistedState freezes the current period's accrued usage and the
// retained history after accruing live meters up to the snapshot time.
func (m *Module) snapshotPersistedState() persistedBillingState {
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.enabled() {
		m.accrueLocked(now)
	}
	state := persistedBillingState{Version: billingStateVersion, SavedAt: now, Period: m.period}
	usage := make(map[string]core.BillingUsage, len(m.meters))
	for tenant, meter := range m.meters {
		if meter.usage != (core.BillingUsage{}) {
			usage[tenant] = meter.usage
		}
	}
	if len(usage) > 0 {
		state.Usage = usage
	}
	for _, period := range m.historyOrder {
		tenants, ok := m.history[period]
		if !ok || len(tenants) == 0 {
			continue
		}
		state.History = append(state.History, persistedBillingPeriod{Period: period, Tenants: tenants})
	}
	return state
}

// restorePersistedState applies saved usage to the open period, moves usage
// from an ended saved period into history, drops history entries at or after
// the current period, and trims to the retention limit.
func (m *Module) restorePersistedState(state *persistedBillingState) {
	m.mu.Lock()
	defer m.mu.Unlock()
	nonZero := func(usage map[string]core.BillingUsage) map[string]core.BillingUsage {
		out := make(map[string]core.BillingUsage)
		for tenant, u := range usage {
			if u != (core.BillingUsage{}) {
				out[tenant] = u
			}
		}
		return out
	}
	for _, entry := range state.History {
		if entry.Period >= m.period {
			continue
		}
		if tenants := nonZero(entry.Tenants); len(tenants) > 0 {
			m.history[entry.Period] = tenants
		}
	}
	switch {
	case state.Period == m.period:
		for tenant, u := range state.Usage {
			if u == (core.BillingUsage{}) {
				continue
			}
			m.meterLocked(tenant).usage = u
		}
	case state.Period < m.period:
		if tenants := nonZero(state.Usage); len(tenants) > 0 {
			m.history[state.Period] = tenants
		}
	}
	m.trimHistoryLocked()
}

func truncateBillingPersistError(err error) string {
	text := err.Error()
	if len(text) <= billingPersistErrorMaxBytes {
		return text
	}
	cut := billingPersistErrorMaxBytes
	for cut > 0 && (text[cut]&0xC0) == 0x80 {
		cut--
	}
	return text[:cut]
}

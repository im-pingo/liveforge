package moderation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/internal/docstore"
)

const (
	moderationNamespace = "moderation/hits"
	persistTimeout      = 10 * time.Second
	minSweepInterval    = time.Second
	maxSweepInterval    = 5 * time.Minute
)

var errHitPersist = errors.New("moderation persistence failed")

// openDocStore is the document store constructor; tests replace it to inject
// backend failures.
var openDocStore = docstore.Open

// PersistStatus is the operator view of durable moderation hit storage.
type PersistStatus struct {
	Enabled   bool   `json:"enabled"`
	Backend   string `json:"backend,omitempty"`
	Retention string `json:"retention,omitempty"`
	Restored  int    `json:"restored,omitempty"`
	Expired   uint64 `json:"expired,omitempty"`
	LastError string `json:"last_error,omitempty"`
}

func (m *Module) setPersistError(message string) {
	m.lastPersist.Store(truncateText(message, 512))
}

func (m *Module) persistStatus() PersistStatus {
	st := PersistStatus{Enabled: m.persistCfg.Enabled, Restored: m.restored, Expired: m.expired.Load()}
	if m.docs != nil {
		st.Backend = m.docs.Backend()
	}
	if m.persistCfg.Enabled && m.persistCfg.Retention > 0 {
		st.Retention = m.persistCfg.Retention.String()
	}
	if value, ok := m.lastPersist.Load().(string); ok {
		st.LastError = value
	}
	return st
}

// openPersist opens the durable hit store, restores persisted hits and review
// state, and starts the retention sweeper. A store that cannot be opened or
// read fails Init so persistence is never silently disabled.
func (m *Module) openPersist(s *core.Server, cfg config.PersistConfig) error {
	docs, err := openDocStore(cfg, s.Config().Storage.S3, moderationNamespace)
	if err != nil {
		return fmt.Errorf("moderation persist: %w", err)
	}
	m.docs = docs
	m.persistCfg = cfg
	if err := m.restore(); err != nil {
		_ = docs.Close()
		m.docs = nil
		m.persistCfg = config.PersistConfig{}
		return fmt.Errorf("moderation persist: %w", err)
	}
	m.startSweeper()
	return nil
}

func (m *Module) restore() error {
	ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
	defer cancel()
	docs, err := m.docs.Load(ctx)
	if err != nil {
		return fmt.Errorf("load moderation hits: %w", err)
	}
	hits := make([]Hit, 0, len(docs))
	for _, doc := range docs {
		var hit Hit
		if err := json.Unmarshal(doc.Data, &hit); err != nil {
			m.setPersistError("decode moderation hit: " + err.Error())
			slog.Error("moderation persistence skipped corrupt document", "module", "moderation", "error", err)
			continue
		}
		if hit.ID == "" || hit.ID != doc.Key {
			m.setPersistError("moderation document does not match its key")
			slog.Error("moderation persistence skipped mismatched document", "module", "moderation")
			continue
		}
		cleaned, ok := restoredHit(hit, doc.ModTime)
		if !ok {
			m.setPersistError("invalid moderation hit " + truncateText(hit.ID, 32))
			slog.Error("moderation persistence skipped invalid document", "module", "moderation", "hit_id", hit.ID)
			continue
		}
		hits = append(hits, cleaned)
	}
	cutoff := time.Time{}
	if m.persistCfg.Retention > 0 {
		cutoff = time.Now().UTC().Add(-m.persistCfg.Retention)
	}
	kept := make([]Hit, 0, len(hits))
	for _, hit := range hits {
		if !cutoff.IsZero() && hit.Time.Before(cutoff) {
			m.expired.Add(1)
			m.deletePersistedHit(ctx, hit.ID)
			continue
		}
		kept = append(kept, hit)
	}
	count, dropped := m.hits.restore(kept)
	for _, hit := range dropped {
		m.deletePersistedHit(ctx, hit.ID)
	}
	m.restored = count
	return nil
}

// restoredHit validates one persisted hit against the current review rules.
func restoredHit(hit Hit, fallback time.Time) (Hit, bool) {
	status := strings.ToLower(strings.TrimSpace(hit.Status))
	if status == "" {
		status = statusOpen
	}
	switch status {
	case statusOpen, statusAcknowledged, statusResolved:
	default:
		return Hit{}, false
	}
	hit.Status = status
	if hit.Time.IsZero() {
		hit.Time = fallback.UTC()
	}
	if hit.Time.IsZero() {
		hit.Time = time.Now().UTC()
	}
	hit.Time = hit.Time.UTC()
	if len(hit.Note) > maxReviewNoteBytes {
		return Hit{}, false
	}
	hit.Note = strings.TrimSpace(hit.Note)
	if hit.ReviewedAt != nil {
		reviewed := hit.ReviewedAt.UTC()
		hit.ReviewedAt = &reviewed
	}
	return hit, true
}

// deletePersistedHit removes one document during restore, where no other
// persistence writer is active yet.
func (m *Module) deletePersistedHit(ctx context.Context, id string) {
	if m.docs == nil {
		return
	}
	_ = m.deleteHitDocLocked(ctx, id)
}

// recordHit retains a new hit and stores it durably, removing the document of
// the hit evicted by the history budget. Persistence is best-effort for new
// hits: failures are logged and surfaced in status because the moderation
// action has already been applied.
func (m *Module) recordHit(hit Hit) (Hit, *Hit) {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	added, evicted := m.hits.addWithEvicted(hit)
	if m.docs == nil {
		return added, evicted
	}
	ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
	defer cancel()
	_ = m.persistHitLocked(ctx, added)
	if evicted != nil && evicted.ID != "" && evicted.ID != added.ID {
		_ = m.deleteHitDocLocked(ctx, evicted.ID)
	}
	return added, evicted
}

func (m *Module) persistHitLocked(ctx context.Context, hit Hit) error {
	data, err := json.Marshal(hit)
	if err != nil {
		m.setPersistError("encode moderation hit: " + err.Error())
		slog.Error("moderation persistence failed", "module", "moderation", "stage", "encode", "error", err)
		return fmt.Errorf("%w: encode hit", errHitPersist)
	}
	if err := m.docs.Put(ctx, hit.ID, data); err != nil {
		m.setPersistError("put moderation hit: " + err.Error())
		slog.Error("moderation persistence failed", "module", "moderation", "stage", "put", "hit_id", hit.ID, "error", err)
		return fmt.Errorf("%w: store hit", errHitPersist)
	}
	return nil
}

func (m *Module) deleteHitDocLocked(ctx context.Context, id string) error {
	if err := m.docs.Delete(ctx, id); err != nil {
		m.setPersistError("delete moderation hit: " + err.Error())
		slog.Error("moderation persistence delete failed", "module", "moderation", "hit_id", id, "error", err)
		return fmt.Errorf("%w: delete hit", errHitPersist)
	}
	return nil
}

// eraseHit removes one hit from memory and durable storage. It reports whether
// the hit existed; a failed delete leaves both copies in place.
func (m *Module) eraseHit(id string) (bool, error) {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	_, err := m.hits.get(id)
	exists := err == nil
	if m.docs != nil {
		ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
		defer cancel()
		if err := m.deleteHitDocLocked(ctx, id); err != nil {
			return false, err
		}
	}
	if !exists {
		return false, nil
	}
	if _, err := m.hits.remove(id); err != nil {
		return false, err
	}
	return true, nil
}

// eraseAllHits removes every retained hit and every document in the hit store.
func (m *Module) eraseAllHits() (int, error) {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	hits := m.hits.snapshot()
	if m.docs != nil {
		ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
		defer cancel()
		docs, err := m.docs.Load(ctx)
		if err != nil {
			m.setPersistError("list moderation hits: " + err.Error())
			slog.Error("moderation persistence list failed", "module", "moderation", "error", err)
			return 0, fmt.Errorf("%w: list hits", errHitPersist)
		}
		ids := make(map[string]bool, len(hits)+len(docs))
		for _, hit := range hits {
			ids[hit.ID] = true
		}
		for _, doc := range docs {
			ids[doc.Key] = true
		}
		ordered := make([]string, 0, len(ids))
		for id := range ids {
			ordered = append(ordered, id)
		}
		sort.Strings(ordered)
		for _, id := range ordered {
			if err := m.deleteHitDocLocked(ctx, id); err != nil {
				return 0, err
			}
		}
	}
	m.hits.clear()
	return len(hits), nil
}

// sweep removes hits older than the persistence retention window from memory
// and storage.
func (m *Module) sweep() {
	if m.docs == nil || m.persistCfg.Retention <= 0 {
		return
	}
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	cutoff := time.Now().UTC().Add(-m.persistCfg.Retention)
	removed := m.hits.pruneBefore(cutoff)
	if len(removed) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
	defer cancel()
	for _, hit := range removed {
		m.expired.Add(1)
		_ = m.deleteHitDocLocked(ctx, hit.ID)
	}
}

func (m *Module) startSweeper() {
	if m.persistCfg.Retention <= 0 {
		return
	}
	interval := m.persistCfg.Retention / 2
	if interval < minSweepInterval {
		interval = minSweepInterval
	}
	if interval > maxSweepInterval {
		interval = maxSweepInterval
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.sweepCancel = cancel
	m.sweepDone = make(chan struct{})
	go func() {
		defer close(m.sweepDone)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				m.sweep()
			}
		}
	}()
}

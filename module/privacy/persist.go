package privacy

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
	consentNamespace = "privacy/consent"
	persistTimeout   = 10 * time.Second
)

var errConsentPersist = errors.New("consent persistence failed")

// openDocStore is the document store constructor; tests replace it to inject
// backend failures.
var openDocStore = docstore.Open

// consentDoc is the persisted form of one explicit consent decision. The
// document key is the stream key.
type consentDoc struct {
	StreamKey string    `json:"stream_key"`
	Status    string    `json:"status"`
	Purposes  []string  `json:"purposes"`
	UpdatedAt time.Time `json:"updated_at"`
	UpdatedBy string    `json:"updated_by"`
	Note      string    `json:"note"`
}

// PersistStatus is the operator view of durable consent storage.
type PersistStatus struct {
	Enabled   bool   `json:"enabled"`
	Backend   string `json:"backend,omitempty"`
	Retention string `json:"retention,omitempty"`
	Restored  int    `json:"restored,omitempty"`
	Expired   uint64 `json:"expired,omitempty"`
	LastError string `json:"last_error,omitempty"`
}

// openPersist opens the durable consent registry and restores its records.
// Expired records are pruned on load so a stale denial or grant cannot survive
// a restart past the configured retention window.
func (m *Module) openPersist(s *core.Server, cfg config.PersistConfig) error {
	store, err := openDocStore(cfg, s.Config().Storage.S3, consentNamespace)
	if err != nil {
		return fmt.Errorf("privacy consent persist: %w", err)
	}
	m.store = store
	m.persistCfg = cfg
	if err := m.restore(); err != nil {
		_ = store.Close()
		m.store = nil
		m.persistCfg = config.PersistConfig{}
		return fmt.Errorf("privacy consent persist: %w", err)
	}
	return nil
}

func (m *Module) restore() error {
	ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
	defer cancel()
	docs, err := m.store.Load(ctx)
	if err != nil {
		return err
	}
	type restoredRecord struct {
		key   string
		entry consentEntry
	}
	entries := make([]restoredRecord, 0, len(docs))
	for _, doc := range docs {
		persisted, err := decodeConsentDoc(doc.Data)
		if err != nil {
			return fmt.Errorf("restore consent record: %w", err)
		}
		if persisted.StreamKey != doc.Key {
			return fmt.Errorf("consent record %q does not match its stored key", truncateKey(doc.Key))
		}
		entry, err := entryFromConsentDoc(persisted)
		if err != nil {
			return fmt.Errorf("invalid consent record: %w", err)
		}
		if entry.updatedAt.IsZero() && !doc.ModTime.IsZero() {
			entry.updatedAt = doc.ModTime.UTC()
		}
		entries = append(entries, restoredRecord{key: persisted.StreamKey, entry: entry})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].entry.updatedAt.Equal(entries[j].entry.updatedAt) {
			return entries[i].key < entries[j].key
		}
		return entries[i].entry.updatedAt.Before(entries[j].entry.updatedAt)
	})
	now := m.now().UTC()
	cutoff := time.Time{}
	if retention := m.persistCfg.Retention; retention > 0 {
		cutoff = now.Add(-retention)
	}
	drop := len(entries) - maxConsentRecords
	if drop < 0 {
		drop = 0
	}
	kept := make([]restoredRecord, 0, len(entries)-drop)
	for _, item := range entries[drop:] {
		if !cutoff.IsZero() && item.entry.updatedAt.Before(cutoff) {
			m.expired.Add(1)
			m.deletePersistedKey(ctx, item.key)
			continue
		}
		kept = append(kept, item)
	}
	for _, item := range entries[:drop] {
		m.deletePersistedKey(ctx, item.key)
	}
	m.mu.Lock()
	if m.records == nil {
		m.records = make(map[string]consentEntry)
	}
	for _, item := range kept {
		m.records[item.key] = item.entry
		m.restored++
	}
	m.mu.Unlock()
	return nil
}

func decodeConsentDoc(data []byte) (consentDoc, error) {
	var persisted consentDoc
	if err := json.Unmarshal(data, &persisted); err != nil {
		return consentDoc{}, err
	}
	return persisted, nil
}

func entryFromConsentDoc(persisted consentDoc) (consentEntry, error) {
	streamKey := strings.TrimSpace(persisted.StreamKey)
	if streamKey == "" || len(streamKey) > maxStreamKeyBytes || streamKey != persisted.StreamKey {
		return consentEntry{}, errInvalidStreamKey
	}
	status := strings.ToLower(strings.TrimSpace(persisted.Status))
	if status != core.ConsentStatusGranted && status != core.ConsentStatusDenied {
		return consentEntry{}, errInvalidConsentStatus
	}
	purposes := make([]string, 0, len(persisted.Purposes))
	seen := make(map[string]bool, len(persisted.Purposes))
	for _, raw := range persisted.Purposes {
		purpose := strings.ToLower(strings.TrimSpace(raw))
		if !core.ValidConsentPurpose(core.ConsentPurpose(purpose)) {
			return consentEntry{}, errInvalidConsentPurpose
		}
		if seen[purpose] {
			continue
		}
		seen[purpose] = true
		purposes = append(purposes, purpose)
	}
	if status == core.ConsentStatusDenied {
		purposes = nil
	}
	note := strings.TrimSpace(persisted.Note)
	if len(note) > maxConsentNoteBytes {
		return consentEntry{}, errConsentNote
	}
	operator := strings.TrimSpace(persisted.UpdatedBy)
	if operator == "" {
		operator = "api"
	}
	return consentEntry{
		status:    status,
		purposes:  purposes,
		updatedAt: persisted.UpdatedAt.UTC(),
		updatedBy: operator,
		note:      note,
	}, nil
}

func (m *Module) persistBackend() string {
	if m.store == nil {
		return ""
	}
	return m.store.Backend()
}

func (m *Module) persistStatus() PersistStatus {
	st := PersistStatus{Enabled: m.persistCfg.Enabled, Backend: m.persistBackend(), Restored: m.restored, Expired: m.expired.Load()}
	if m.persistCfg.Enabled && m.persistCfg.Retention > 0 {
		st.Retention = m.persistCfg.Retention.String()
	}
	if value, ok := m.lastPersist.Load().(string); ok {
		st.LastError = value
	}
	return st
}

func (m *Module) setPersistError(message string) {
	if len(message) > 512 {
		message = message[:512]
	}
	m.lastPersist.Store(message)
}

// persistEntry writes one consent decision. When persistence is disabled it
// is a no-op.
func (m *Module) persistEntry(streamKey string, entry consentEntry) error {
	if m.store == nil {
		return nil
	}
	doc := consentDoc{
		StreamKey: streamKey,
		Status:    entry.status,
		Purposes:  append([]string{}, entry.purposes...),
		UpdatedAt: entry.updatedAt,
		UpdatedBy: entry.updatedBy,
		Note:      entry.note,
	}
	if doc.Purposes == nil {
		doc.Purposes = []string{}
	}
	data, err := json.Marshal(doc)
	if err != nil {
		m.setPersistError("encode consent record: " + err.Error())
		slog.Error("privacy consent persistence failed", "module", "privacy", "stage", "encode", "error", err)
		return fmt.Errorf("%w: encode record", errConsentPersist)
	}
	ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
	defer cancel()
	if err := m.store.Put(ctx, streamKey, data); err != nil {
		m.setPersistError("put consent record: " + err.Error())
		slog.Error("privacy consent persistence failed", "module", "privacy", "stage", "put", "error", err)
		return fmt.Errorf("%w: store record", errConsentPersist)
	}
	return nil
}

// deletePersistedKey removes one persisted consent record. A delete failure
// is recorded for the operator and logged; callers that need to report the
// error use erasePersistedKey instead.
func (m *Module) deletePersistedKey(ctx context.Context, streamKey string) {
	if m.store == nil {
		return
	}
	if err := m.store.Delete(ctx, streamKey); err != nil {
		m.setPersistError("delete consent record: " + err.Error())
		slog.Error("privacy consent persistence delete failed", "module", "privacy", "error", err)
	}
}

// eraseConsent removes the explicit consent record for streamKey from memory
// and durable storage. After erasure the configured default applies again.
func (m *Module) eraseConsent(streamKey string) (bool, error) {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	m.mu.Lock()
	_, exists := m.records[streamKey]
	m.mu.Unlock()
	if !exists {
		// The store may still hold a document if a previous delete failed.
		if m.store != nil {
			ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
			defer cancel()
			if err := m.store.Delete(ctx, streamKey); err != nil {
				m.setPersistError("delete consent record: " + err.Error())
				slog.Error("privacy consent persistence delete failed", "module", "privacy", "error", err)
				return false, fmt.Errorf("%w: delete record", errConsentPersist)
			}
		}
		return false, nil
	}
	if m.store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
		defer cancel()
		if err := m.store.Delete(ctx, streamKey); err != nil {
			m.setPersistError("delete consent record: " + err.Error())
			slog.Error("privacy consent persistence delete failed", "module", "privacy", "error", err)
			return false, fmt.Errorf("%w: delete record", errConsentPersist)
		}
	}
	m.mu.Lock()
	delete(m.records, streamKey)
	m.mu.Unlock()
	return true, nil
}

// eraseAllConsent removes every explicit consent record.
func (m *Module) eraseAllConsent() (int, error) {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	m.mu.Lock()
	keys := make([]string, 0, len(m.records))
	for key := range m.records {
		keys = append(keys, key)
	}
	m.mu.Unlock()
	sort.Strings(keys)
	if m.store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
		defer cancel()
		for _, key := range keys {
			if err := m.store.Delete(ctx, key); err != nil {
				m.setPersistError("delete consent record: " + err.Error())
				slog.Error("privacy consent persistence delete failed", "module", "privacy", "error", err)
				return 0, fmt.Errorf("%w: delete record", errConsentPersist)
			}
		}
	}
	m.mu.Lock()
	for _, key := range keys {
		delete(m.records, key)
	}
	m.mu.Unlock()
	return len(keys), nil
}

// pruneExpired drops explicit records older than the configured retention
// window from memory and storage. It is called before each write and when
// consent records are listed.
func (m *Module) pruneExpired() {
	retention := m.persistCfg.Retention
	if m.store == nil || retention <= 0 {
		return
	}
	cutoff := m.now().UTC().Add(-retention)
	m.mu.Lock()
	var expired []string
	for key, entry := range m.records {
		if entry.updatedAt.Before(cutoff) {
			expired = append(expired, key)
			delete(m.records, key)
		}
	}
	m.mu.Unlock()
	if len(expired) == 0 {
		return
	}
	sort.Strings(expired)
	ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
	defer cancel()
	for _, key := range expired {
		m.expired.Add(1)
		m.deletePersistedKey(ctx, key)
	}
}

// ConsentRecords returns every explicit consent record sorted by stream key.
func (m *Module) ConsentRecords() []core.ConsentRecord {
	m.pruneExpired()
	m.mu.Lock()
	records := make([]core.ConsentRecord, 0, len(m.records))
	for key, entry := range m.records {
		records = append(records, core.ConsentRecord{
			StreamKey: key,
			Status:    entry.status,
			Purposes:  append([]string{}, entry.purposes...),
			UpdatedAt: entry.updatedAt,
			UpdatedBy: entry.updatedBy,
			Note:      entry.note,
		})
	}
	m.mu.Unlock()
	sort.Slice(records, func(i, j int) bool { return records[i].StreamKey < records[j].StreamKey })
	return records
}

func truncateKey(key string) string {
	const limit = 64
	if len(key) <= limit {
		return key
	}
	return key[:limit]
}

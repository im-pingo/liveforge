package transcript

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
	transcriptNamespace = "transcript"
	persistTimeout      = 10 * time.Second
	minSweepInterval    = time.Second
	maxSweepInterval    = 5 * time.Minute
)

var errTranscriptPersist = errors.New("transcript persistence failed")

// openDocStore is the document store constructor; tests replace it to inject
// backend failures.
var openDocStore = docstore.Open

// transcriptDoc is the persisted form of one stream's rolling transcript. The
// document key is the stream key.
type transcriptDoc struct {
	StreamKey string                   `json:"stream_key"`
	Segments  []core.TranscriptSegment `json:"segments"`
}

// PersistStatus is the operator view of durable transcript storage.
type PersistStatus struct {
	Enabled   bool   `json:"enabled"`
	Backend   string `json:"backend,omitempty"`
	Retention string `json:"retention,omitempty"`
	Restored  int    `json:"restored,omitempty"`
	Expired   uint64 `json:"expired,omitempty"`
	LastError string `json:"last_error,omitempty"`
}

func (m *Module) setPersistError(message string) {
	if len(message) > 512 {
		message = message[:512]
	}
	m.lastPersist.Store(message)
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

// openPersist opens the durable transcript store, restores persisted streams
// into memory, and starts the retention sweeper. A store that cannot be opened
// or read fails Init so persistence is never silently disabled.
func (m *Module) openPersist(s *core.Server, cfg config.PersistConfig) error {
	docs, err := openDocStore(cfg, s.Config().Storage.S3, transcriptNamespace)
	if err != nil {
		return fmt.Errorf("transcript persist: %w", err)
	}
	m.docs = docs
	m.persistCfg = cfg
	if err := m.restore(); err != nil {
		_ = docs.Close()
		m.docs = nil
		m.persistCfg = config.PersistConfig{}
		return fmt.Errorf("transcript persist: %w", err)
	}
	m.startSweeper()
	return nil
}

func (m *Module) restore() error {
	cfg := m.cfg.Load()
	if cfg == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
	defer cancel()
	docs, err := m.docs.Load(ctx)
	if err != nil {
		return fmt.Errorf("load transcripts: %w", err)
	}
	type restoredStream struct {
		streamKey string
		segments  []core.TranscriptSegment
		newest    time.Time
	}
	entries := make([]restoredStream, 0, len(docs))
	for _, doc := range docs {
		var persisted transcriptDoc
		if err := json.Unmarshal(doc.Data, &persisted); err != nil {
			m.setPersistError("decode transcript: " + err.Error())
			slog.Error("transcript persistence skipped corrupt document", "module", "transcript", "error", err)
			continue
		}
		streamKey := persisted.StreamKey
		if streamKey != doc.Key || strings.TrimSpace(streamKey) == "" || len(streamKey) > 512 {
			m.setPersistError("transcript document does not match its key")
			slog.Error("transcript persistence skipped mismatched document", "module", "transcript")
			continue
		}
		segments := make([]core.TranscriptSegment, 0, len(persisted.Segments))
		for _, segment := range persisted.Segments {
			if cleaned, ok := restoredSegment(streamKey, segment, *cfg, doc.ModTime); ok {
				segments = append(segments, cleaned)
			}
		}
		if len(segments) == 0 {
			continue
		}
		newest := segments[0].ReceivedAt
		for _, segment := range segments[1:] {
			if segment.ReceivedAt.After(newest) {
				newest = segment.ReceivedAt
			}
		}
		entries = append(entries, restoredStream{streamKey: streamKey, segments: segments, newest: newest})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].newest.Equal(entries[j].newest) {
			return entries[i].streamKey < entries[j].streamKey
		}
		return entries[i].newest.Before(entries[j].newest)
	})
	// Keep the most recently active streams when the persisted set exceeds
	// MaxStreams and drop the extra documents so storage matches memory.
	if cfg.MaxStreams > 0 && len(entries) > cfg.MaxStreams {
		drop := len(entries) - cfg.MaxStreams
		for _, item := range entries[:drop] {
			m.deletePersistedDoc(ctx, item.streamKey)
		}
		entries = entries[drop:]
	}
	for _, item := range entries {
		if m.store.restore(item.streamKey, item.segments, *cfg) == 0 {
			m.expired.Add(1)
			m.deletePersistedDoc(ctx, item.streamKey)
			continue
		}
		m.restored++
	}
	return nil
}

// restoredSegment validates one persisted segment against the current bounds.
func restoredSegment(streamKey string, segment core.TranscriptSegment, cfg config.TranscriptConfig, fallback time.Time) (core.TranscriptSegment, bool) {
	text := truncateUTF8(normalizeText(segment.Text), cfg.MaxTextBytes)
	if text == "" {
		return core.TranscriptSegment{}, false
	}
	if segment.StartMS < 0 || segment.EndMS <= segment.StartMS ||
		segment.EndMS-segment.StartMS > maxSegmentDuration.Milliseconds() {
		return core.TranscriptSegment{}, false
	}
	receivedAt := segment.ReceivedAt.UTC()
	if segment.ReceivedAt.IsZero() {
		receivedAt = fallback.UTC()
	}
	return core.TranscriptSegment{
		ID:         truncateUTF8(strings.TrimSpace(segment.ID), maxIDBytes),
		StreamKey:  streamKey,
		StartMS:    segment.StartMS,
		EndMS:      segment.EndMS,
		Text:       text,
		Language:   truncateUTF8(strings.TrimSpace(segment.Language), maxLanguageBytes),
		Speaker:    truncateUTF8(strings.TrimSpace(segment.Speaker), maxSpeakerBytes),
		Confidence: clampConfidence(segment.Confidence),
		Source:     strings.TrimSpace(segment.Source),
		ReceivedAt: receivedAt,
	}, true
}

// deletePersistedDoc removes one document during restore, where no other
// persistence writer is active yet.
func (m *Module) deletePersistedDoc(ctx context.Context, streamKey string) {
	if m.docs == nil {
		return
	}
	if err := m.docs.Delete(ctx, streamKey); err != nil {
		m.setPersistError("delete transcript: " + err.Error())
		slog.Error("transcript persistence delete failed", "module", "transcript", "error", err)
	}
}

// persistAdded writes the full snapshot of streamKey after a batch was added
// and removes the persisted document of an evicted stream. Persistence is
// best-effort on ingest: failures are logged, surfaced in status, and healed
// by the next batch that rewrites the snapshot.
func (m *Module) persistAdded(streamKey, evicted string) {
	if m.docs == nil {
		return
	}
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
	defer cancel()
	if evicted != "" && evicted != streamKey && m.store.count(evicted) == 0 {
		_ = m.deleteStreamDocLocked(ctx, evicted)
	}
	_ = m.persistStreamLocked(ctx, streamKey)
}

func (m *Module) persistStreamLocked(ctx context.Context, streamKey string) error {
	segments := m.store.snapshot(streamKey)
	if len(segments) == 0 {
		return m.deleteStreamDocLocked(ctx, streamKey)
	}
	data, err := json.Marshal(transcriptDoc{StreamKey: streamKey, Segments: segments})
	if err != nil {
		m.setPersistError("encode transcript: " + err.Error())
		slog.Error("transcript persistence failed", "module", "transcript", "stage", "encode", "error", err)
		return fmt.Errorf("%w: encode transcript", errTranscriptPersist)
	}
	if err := m.docs.Put(ctx, streamKey, data); err != nil {
		m.setPersistError("put transcript: " + err.Error())
		slog.Error("transcript persistence failed", "module", "transcript", "stage", "put", "error", err)
		return fmt.Errorf("%w: store transcript", errTranscriptPersist)
	}
	return nil
}

func (m *Module) deleteStreamDocLocked(ctx context.Context, streamKey string) error {
	if err := m.docs.Delete(ctx, streamKey); err != nil {
		m.setPersistError("delete transcript: " + err.Error())
		slog.Error("transcript persistence delete failed", "module", "transcript", "error", err)
		return fmt.Errorf("%w: delete transcript", errTranscriptPersist)
	}
	return nil
}

// clearStream clears one stream from memory and durable storage. A failed
// delete leaves the stored document in place and is reported to the caller.
func (m *Module) clearStream(streamKey string) error {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	if m.docs != nil {
		ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
		defer cancel()
		if err := m.deleteStreamDocLocked(ctx, streamKey); err != nil {
			return err
		}
	}
	m.store.clear(streamKey)
	return nil
}

// eraseAllStreams removes every tracked transcript and its persisted document.
func (m *Module) eraseAllStreams() (int, error) {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	keys := m.store.keys()
	if m.docs != nil {
		ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
		defer cancel()
		for _, key := range keys {
			if err := m.deleteStreamDocLocked(ctx, key); err != nil {
				return 0, err
			}
		}
	}
	for _, key := range keys {
		m.store.clear(key)
	}
	return len(keys), nil
}

// sweep applies the transcript retention window to every stream and removes
// streams that no longer hold segments (or that outlived the persisted
// retention cap) from both memory and storage.
func (m *Module) sweep() {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled || m.docs == nil {
		return
	}
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	expireBefore := time.Time{}
	if m.persistCfg.Retention > 0 {
		expireBefore = m.store.now().UTC().Add(-m.persistCfg.Retention)
	}
	changed, dropped := m.store.pruneAll(*cfg, expireBefore)
	if len(changed) == 0 && len(dropped) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
	defer cancel()
	for _, key := range changed {
		_ = m.persistStreamLocked(ctx, key)
	}
	for _, key := range dropped {
		m.expired.Add(1)
		_ = m.deleteStreamDocLocked(ctx, key)
	}
}

func (m *Module) startSweeper() {
	cfg := m.cfg.Load()
	var interval time.Duration
	if cfg != nil && cfg.Retention > 0 {
		interval = cfg.Retention / 2
	}
	if m.persistCfg.Retention > 0 {
		persistInterval := m.persistCfg.Retention / 2
		if interval == 0 || persistInterval < interval {
			interval = persistInterval
		}
	}
	if interval <= 0 {
		return
	}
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

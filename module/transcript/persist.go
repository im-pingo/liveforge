package transcript

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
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
	Insight   *core.TranscriptInsight  `json:"insight,omitempty"`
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
		insight   *core.TranscriptInsight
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
		insight := restoredInsight(streamKey, persisted.Insight, *cfg, doc.ModTime)
		if len(segments) == 0 && insight == nil {
			continue
		}
		newest := time.Time{}
		for _, segment := range segments {
			if segment.ReceivedAt.After(newest) {
				newest = segment.ReceivedAt
			}
		}
		if insight != nil && insight.UpdatedAt.After(newest) {
			newest = insight.UpdatedAt
		}
		entries = append(entries, restoredStream{streamKey: streamKey, segments: segments, insight: insight, newest: newest})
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
		segments, hasInsight := m.store.restore(item.streamKey, item.segments, item.insight, *cfg)
		if segments == 0 && !hasInsight {
			m.expired.Add(1)
			m.deletePersistedDoc(ctx, item.streamKey)
			continue
		}
		m.restored++
	}
	return nil
}

// restoredInsight validates one persisted insight against the current bounds.
// Invalid chapters are skipped; an insight with no usable content is dropped.
func restoredInsight(streamKey string, insight *core.TranscriptInsight, cfg config.TranscriptConfig, fallback time.Time) *core.TranscriptInsight {
	if insight == nil {
		return nil
	}
	summary := truncateUTF8(normalizeText(insight.Summary), maxInsightSummaryBytes)
	chapters := make([]core.TranscriptChapter, 0, min(len(insight.Chapters), maxInsightChapters))
	for _, chapter := range insight.Chapters {
		if len(chapters) >= maxInsightChapters {
			break
		}
		title := truncateUTF8(normalizeText(chapter.Title), maxChapterTitleBytes)
		if title == "" || chapter.StartMS < 0 || chapter.EndMS <= chapter.StartMS ||
			chapter.EndMS-chapter.StartMS > maxChapterDuration.Milliseconds() {
			continue
		}
		if len(chapters) > 0 && chapter.StartMS < chapters[len(chapters)-1].EndMS {
			continue
		}
		id := truncateUTF8(strings.TrimSpace(chapter.ID), maxIDBytes)
		if id == "" {
			id = "ch_" + strconv.Itoa(len(chapters)+1)
		}
		chapters = append(chapters, core.TranscriptChapter{
			ID:      id,
			StartMS: chapter.StartMS,
			EndMS:   chapter.EndMS,
			Title:   title,
			Summary: truncateUTF8(normalizeText(chapter.Summary), maxChapterSummaryBytes),
		})
	}
	if summary == "" && len(chapters) == 0 {
		return nil
	}
	updatedAt := insight.UpdatedAt.UTC()
	if insight.UpdatedAt.IsZero() {
		updatedAt = fallback.UTC()
	}
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	return &core.TranscriptInsight{
		StreamKey: streamKey,
		Language:  truncateUTF8(strings.TrimSpace(insight.Language), maxLanguageBytes),
		Summary:   summary,
		Chapters:  chapters,
		Source:    strings.TrimSpace(insight.Source),
		UpdatedAt: updatedAt,
	}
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

// persistChanged writes the full snapshot of streamKey after a batch of
// segments or an insight changed and removes the persisted document of an
// evicted stream. Persistence is best-effort on ingest and insight updates:
// failures are logged, surfaced in status, and healed by the next write that
// rewrites the snapshot.
func (m *Module) persistChanged(streamKey, evicted string) {
	if m.docs == nil {
		return
	}
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
	defer cancel()
	if evicted != "" && evicted != streamKey && m.store.isEmpty(evicted) {
		_ = m.deleteStreamDocLocked(ctx, evicted)
	}
	_ = m.persistStreamLocked(ctx, streamKey)
}

func (m *Module) persistStreamLocked(ctx context.Context, streamKey string) error {
	segments := m.store.snapshot(streamKey)
	insight, hasInsight := m.store.snapshotInsight(streamKey)
	if len(segments) == 0 && !hasInsight {
		return m.deleteStreamDocLocked(ctx, streamKey)
	}
	if segments == nil {
		segments = []core.TranscriptSegment{}
	}
	doc := transcriptDoc{StreamKey: streamKey, Segments: segments}
	if hasInsight {
		doc.Insight = &insight
	}
	return m.putStreamDocLocked(ctx, streamKey, doc)
}

func (m *Module) putStreamDocLocked(ctx context.Context, streamKey string, doc transcriptDoc) error {
	data, err := json.Marshal(doc)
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

// removeInsight deletes one stream's insight from memory and durable storage.
// The persisted document is rewritten (or deleted for an insight-only stream)
// before memory changes, so a storage failure leaves the insight intact and is
// reported to the caller.
func (m *Module) removeInsight(streamKey string) (bool, error) {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	if _, ok := m.store.snapshotInsight(streamKey); !ok {
		return false, nil
	}
	if m.docs != nil {
		ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
		defer cancel()
		segments := m.store.snapshot(streamKey)
		if len(segments) == 0 {
			if err := m.deleteStreamDocLocked(ctx, streamKey); err != nil {
				return false, err
			}
		} else {
			if err := m.putStreamDocLocked(ctx, streamKey, transcriptDoc{StreamKey: streamKey, Segments: segments}); err != nil {
				return false, err
			}
		}
	}
	return m.store.deleteInsight(streamKey), nil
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

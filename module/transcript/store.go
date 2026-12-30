package transcript

import (
	"container/heap"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

// store retains a bounded rolling transcript per stream. Segments are kept in
// chronological order; updates with an existing ID replace the previous text.
type store struct {
	mu      sync.Mutex
	streams map[string]*streamTrack
	order   []string
	seq     uint64
	now     func() time.Time
}

type streamTrack struct {
	mu       sync.RWMutex
	segments []core.TranscriptSegment
	insight  *core.TranscriptInsight
	bytes    int
	lastSeen time.Time
}

func newStore() *store {
	return &store{streams: make(map[string]*streamTrack), now: time.Now}
}

// add merges a validated batch into one stream and reports which stream key,
// if any, was evicted to stay within MaxStreams. The caller has already
// bounded each segment.
func (s *store) add(streamKey string, incoming []core.TranscriptSegment, cfg config.TranscriptConfig) (evicted string) {
	now := s.now().UTC()

	s.mu.Lock()
	track, ok := s.streams[streamKey]
	if !ok {
		if cfg.MaxStreams > 0 && len(s.order) >= cfg.MaxStreams && len(s.order) > 0 {
			evicted = s.order[0]
			delete(s.streams, evicted)
			s.order = s.order[1:]
		}
		track = &streamTrack{}
		s.streams[streamKey] = track
		s.order = append(s.order, streamKey)
	} else {
		s.touchLocked(streamKey)
	}
	firstSeq := s.seq
	s.seq += uint64(len(incoming))
	s.mu.Unlock()

	track.mu.Lock()
	defer track.mu.Unlock()
	track.lastSeen = now
	track.pruneLocked(now, cfg.Retention)
	for i := range incoming {
		segment := incoming[i]
		if segment.ID == "" {
			segment.ID = "tr_" + strconv.FormatUint(firstSeq+uint64(i)+1, 36)
		}
		segment.StreamKey = streamKey
		segment.ReceivedAt = now
		track.upsertLocked(segment)
	}
	track.sortLocked()
	track.trimLocked(cfg)
	return evicted
}

// snapshot returns a copy of one stream's segments, or nil when the stream is
// not tracked.
func (s *store) snapshot(streamKey string) []core.TranscriptSegment {
	s.mu.Lock()
	track, ok := s.streams[streamKey]
	s.mu.Unlock()
	if !ok {
		return nil
	}
	track.mu.RLock()
	defer track.mu.RUnlock()
	if len(track.segments) == 0 {
		return nil
	}
	return append([]core.TranscriptSegment(nil), track.segments...)
}

// keys returns the tracked stream keys in access order.
func (s *store) keys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.order...)
}

// export returns a copy of one stream's segments after applying the retention
// window, or nil when nothing remains.
func (s *store) export(streamKey string, retention time.Duration) []core.TranscriptSegment {
	s.mu.Lock()
	track, ok := s.streams[streamKey]
	s.mu.Unlock()
	if !ok {
		return nil
	}
	track.mu.Lock()
	track.pruneLocked(s.now().UTC(), retention)
	segments := append([]core.TranscriptSegment(nil), track.segments...)
	track.mu.Unlock()
	if len(segments) == 0 {
		return nil
	}
	return segments
}

// setInsight replaces the stored insight of one stream and reports which
// stream key, if any, was evicted to stay within MaxStreams. The server time
// is recorded as the insight update time.
func (s *store) setInsight(streamKey string, insight core.TranscriptInsight, cfg config.TranscriptConfig) (stored core.TranscriptInsight, evicted string) {
	now := s.now().UTC()

	s.mu.Lock()
	track, ok := s.streams[streamKey]
	if !ok {
		if cfg.MaxStreams > 0 && len(s.order) >= cfg.MaxStreams && len(s.order) > 0 {
			evicted = s.order[0]
			delete(s.streams, evicted)
			s.order = s.order[1:]
		}
		track = &streamTrack{}
		s.streams[streamKey] = track
		s.order = append(s.order, streamKey)
	} else {
		s.touchLocked(streamKey)
	}
	s.mu.Unlock()

	stored = cloneInsight(insight)
	stored.UpdatedAt = now
	track.mu.Lock()
	track.pruneLocked(now, cfg.Retention)
	if stored.Chapters == nil {
		stored.Chapters = []core.TranscriptChapter{}
	}
	copied := stored
	track.insight = &copied
	track.lastSeen = now
	track.mu.Unlock()
	return stored, evicted
}

// insight returns a copy of one stream's insight after applying the retention
// window measured from its update time.
func (s *store) insight(streamKey string, retention time.Duration) (core.TranscriptInsight, bool) {
	s.mu.Lock()
	track, ok := s.streams[streamKey]
	if ok {
		s.touchLocked(streamKey)
	}
	s.mu.Unlock()
	if !ok {
		return core.TranscriptInsight{}, false
	}
	now := s.now().UTC()
	track.mu.Lock()
	defer track.mu.Unlock()
	if track.insight == nil {
		return core.TranscriptInsight{}, false
	}
	if retention > 0 && track.insight.UpdatedAt.Before(now.Add(-retention)) {
		track.insight = nil
		return core.TranscriptInsight{}, false
	}
	return cloneInsight(*track.insight), true
}

// snapshotInsight returns a copy of one stream's insight without applying the
// retention window.
func (s *store) snapshotInsight(streamKey string) (core.TranscriptInsight, bool) {
	s.mu.Lock()
	track, ok := s.streams[streamKey]
	s.mu.Unlock()
	if !ok {
		return core.TranscriptInsight{}, false
	}
	track.mu.RLock()
	defer track.mu.RUnlock()
	if track.insight == nil {
		return core.TranscriptInsight{}, false
	}
	return cloneInsight(*track.insight), true
}

// deleteInsight removes one stream's insight and drops the stream when no
// segments remain. It reports whether an insight existed.
func (s *store) deleteInsight(streamKey string) bool {
	s.mu.Lock()
	track, ok := s.streams[streamKey]
	if !ok {
		s.mu.Unlock()
		return false
	}
	track.mu.Lock()
	existed := track.insight != nil
	track.insight = nil
	empty := len(track.segments) == 0
	track.mu.Unlock()
	if empty {
		delete(s.streams, streamKey)
		s.order = removeStreamKey(s.order, streamKey)
	}
	s.mu.Unlock()
	return existed
}

func (s *store) insightCount() int {
	s.mu.Lock()
	tracks := make([]*streamTrack, 0, len(s.streams))
	for _, track := range s.streams {
		tracks = append(tracks, track)
	}
	s.mu.Unlock()
	count := 0
	for _, track := range tracks {
		track.mu.RLock()
		if track.insight != nil {
			count++
		}
		track.mu.RUnlock()
	}
	return count
}

// isEmpty reports whether a stream holds neither segments nor an insight.
func (s *store) isEmpty(streamKey string) bool {
	s.mu.Lock()
	track, ok := s.streams[streamKey]
	s.mu.Unlock()
	if !ok {
		return true
	}
	track.mu.RLock()
	defer track.mu.RUnlock()
	return len(track.segments) == 0 && track.insight == nil
}

func cloneInsight(insight core.TranscriptInsight) core.TranscriptInsight {
	insight.Chapters = append([]core.TranscriptChapter(nil), insight.Chapters...)
	if insight.Chapters == nil {
		insight.Chapters = []core.TranscriptChapter{}
	}
	return insight
}

// restore loads persisted segments and the optional insight into memory,
// applying the same retention and budget rules as live updates, and advances
// the generated ID sequence so new segments never reuse a restored
// identifier. It returns the number of retained segments and reports whether
// a non-expired insight was kept.
func (s *store) restore(streamKey string, segments []core.TranscriptSegment, insight *core.TranscriptInsight, cfg config.TranscriptConfig) (int, bool) {
	now := s.now().UTC()

	track := &streamTrack{lastSeen: now}
	for _, segment := range segments {
		segment.StreamKey = streamKey
		track.segments = append(track.segments, segment)
		track.bytes += len(segment.Text)
	}
	track.sortLocked()
	track.pruneLocked(now, cfg.Retention)
	track.trimLocked(cfg)
	if insight != nil {
		if cfg.Retention <= 0 || !insight.UpdatedAt.Before(now.Add(-cfg.Retention)) {
			copied := cloneInsight(*insight)
			track.insight = &copied
		}
	}
	if len(track.segments) == 0 && track.insight == nil {
		return 0, false
	}

	s.mu.Lock()
	for _, segment := range track.segments {
		if seq, ok := generatedSegmentSeq(segment.ID); ok && seq > s.seq {
			s.seq = seq
		}
	}
	if _, ok := s.streams[streamKey]; !ok {
		if cfg.MaxStreams > 0 && len(s.order) >= cfg.MaxStreams && len(s.order) > 0 {
			oldest := s.order[0]
			delete(s.streams, oldest)
			s.order = s.order[1:]
		}
		s.order = append(s.order, streamKey)
	}
	s.streams[streamKey] = track
	s.mu.Unlock()
	return len(track.segments), track.insight != nil
}

// generatedSegmentSeq parses the sequence number embedded in a generated
// segment ID such as tr_1a.
func generatedSegmentSeq(id string) (uint64, bool) {
	if !strings.HasPrefix(id, "tr_") {
		return 0, false
	}
	value, err := strconv.ParseUint(strings.TrimPrefix(id, "tr_"), 36, 64)
	if err != nil || value == 0 {
		return 0, false
	}
	return value, true
}

// pruneAll drops segments older than cfg.Retention and insights whose update
// time is older than the retention window from every stream, then removes
// streams whose newest segment and insight are older than expireBefore. It
// returns the stream keys that still hold data but changed, and the keys that
// became empty and were removed.
func (s *store) pruneAll(cfg config.TranscriptConfig, expireBefore time.Time) (changed, dropped []string) {
	now := s.now().UTC()
	s.mu.Lock()
	keys := append([]string(nil), s.order...)
	s.mu.Unlock()
	for _, key := range keys {
		s.mu.Lock()
		track, ok := s.streams[key]
		s.mu.Unlock()
		if !ok {
			continue
		}
		track.mu.Lock()
		before := len(track.segments)
		hadInsight := track.insight != nil
		track.pruneLocked(now, cfg.Retention)
		track.pruneInsightLocked(now, cfg.Retention)
		if !expireBefore.IsZero() {
			newest := time.Time{}
			for _, segment := range track.segments {
				if segment.ReceivedAt.After(newest) {
					newest = segment.ReceivedAt
				}
			}
			if track.insight != nil && track.insight.UpdatedAt.After(newest) {
				newest = track.insight.UpdatedAt
			}
			if !newest.IsZero() && newest.Before(expireBefore) {
				track.segments = nil
				track.bytes = 0
				track.insight = nil
			}
		}
		remaining := len(track.segments)
		hasInsight := track.insight != nil
		track.mu.Unlock()
		switch {
		case remaining == 0 && !hasInsight:
			s.clear(key)
			dropped = append(dropped, key)
		case remaining != before || hadInsight != hasInsight:
			changed = append(changed, key)
		}
	}
	sort.Strings(changed)
	sort.Strings(dropped)
	return changed, dropped
}

func (s *store) query(streamKey string, sinceMS, untilMS int64, text string, limit int, retention time.Duration) core.TranscriptResult {
	result := core.TranscriptResult{StreamKey: streamKey, Segments: []core.TranscriptSegment{}}

	s.mu.Lock()
	track, ok := s.streams[streamKey]
	if ok {
		s.touchLocked(streamKey)
	}
	s.mu.Unlock()
	if !ok {
		return result
	}

	text = strings.ToLower(strings.TrimSpace(text))
	track.mu.Lock()
	track.pruneLocked(s.now().UTC(), retention)
	matches := make([]core.TranscriptSegment, 0, len(track.segments))
	for _, segment := range track.segments {
		if sinceMS > 0 && segment.EndMS <= sinceMS {
			continue
		}
		if untilMS > 0 && segment.StartMS >= untilMS {
			continue
		}
		if text != "" && !strings.Contains(strings.ToLower(segment.Text), text) {
			continue
		}
		matches = append(matches, segment)
	}
	track.mu.Unlock()

	result.Total = len(matches)
	if limit <= 0 {
		limit = defaultQueryLimit
	}
	if len(matches) > limit {
		matches = matches[len(matches)-limit:]
		result.Truncated = true
	}
	result.Segments = matches
	return result
}

// search matches every retained stream and returns up to limit segments,
// newest first (see newerSegment). total counts every matching segment across
// streams and truncated reports that matches were dropped by limit. Only the
// limit newest matches are held while scanning.
func (s *store) search(text string, limit int, retention time.Duration) ([]core.TranscriptSegment, int, bool) {
	text = strings.ToLower(strings.TrimSpace(text))
	if text == "" {
		return nil, 0, false
	}
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	s.mu.Lock()
	keys := append([]string(nil), s.order...)
	s.mu.Unlock()
	now := s.now().UTC()
	top := make(searchHeap, 0, min(limit, defaultSearchLimit))
	total := 0
	for _, key := range keys {
		s.mu.Lock()
		track, ok := s.streams[key]
		s.mu.Unlock()
		if !ok {
			continue
		}
		track.mu.Lock()
		track.pruneLocked(now, retention)
		for _, segment := range track.segments {
			if !strings.Contains(strings.ToLower(segment.Text), text) {
				continue
			}
			total++
			if len(top) < limit {
				heap.Push(&top, segment)
			} else if newerSegment(segment, top[0]) {
				top[0] = segment
				heap.Fix(&top, 0)
			}
		}
		track.mu.Unlock()
	}
	matches := []core.TranscriptSegment(top)
	sort.Slice(matches, func(i, j int) bool { return newerSegment(matches[i], matches[j]) })
	return matches, total, total > len(matches)
}

// newerSegment orders search results: latest received first, then the later
// media position, then stream key and segment ID for a stable order.
func newerSegment(a, b core.TranscriptSegment) bool {
	if !a.ReceivedAt.Equal(b.ReceivedAt) {
		return a.ReceivedAt.After(b.ReceivedAt)
	}
	if a.StartMS != b.StartMS {
		return a.StartMS > b.StartMS
	}
	if a.StreamKey != b.StreamKey {
		return a.StreamKey < b.StreamKey
	}
	return a.ID < b.ID
}

// searchHeap is a min-heap by newerSegment: the root is the oldest retained
// match, which a newer match replaces once the heap holds limit entries.
type searchHeap []core.TranscriptSegment

func (h searchHeap) Len() int           { return len(h) }
func (h searchHeap) Less(i, j int) bool { return newerSegment(h[j], h[i]) }
func (h searchHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }

func (h *searchHeap) Push(x any) { *h = append(*h, x.(core.TranscriptSegment)) }

func (h *searchHeap) Pop() any {
	old := *h
	last := old[len(old)-1]
	*h = old[:len(old)-1]
	return last
}

func (s *store) count(streamKey string) int {
	s.mu.Lock()
	track, ok := s.streams[streamKey]
	s.mu.Unlock()
	if !ok {
		return 0
	}
	track.mu.RLock()
	defer track.mu.RUnlock()
	return len(track.segments)
}

func (s *store) clear(streamKey string) {
	s.mu.Lock()
	delete(s.streams, streamKey)
	s.order = removeStreamKey(s.order, streamKey)
	s.mu.Unlock()
}

func (s *store) stats() (streams, segments int) {
	s.mu.Lock()
	tracks := make([]*streamTrack, 0, len(s.streams))
	for _, track := range s.streams {
		tracks = append(tracks, track)
	}
	s.mu.Unlock()
	streams = len(tracks)
	for _, track := range tracks {
		track.mu.RLock()
		segments += len(track.segments)
		track.mu.RUnlock()
	}
	return streams, segments
}

func (s *store) touchLocked(streamKey string) {
	for i, key := range s.order {
		if key != streamKey {
			continue
		}
		s.order = append(s.order[:i], s.order[i+1:]...)
		s.order = append(s.order, streamKey)
		return
	}
}

func (t *streamTrack) upsertLocked(segment core.TranscriptSegment) {
	if segment.ID != "" {
		for i := range t.segments {
			if t.segments[i].ID != segment.ID {
				continue
			}
			t.bytes -= len(t.segments[i].Text)
			t.segments[i] = segment
			t.bytes += len(segment.Text)
			return
		}
	}
	t.segments = append(t.segments, segment)
	t.bytes += len(segment.Text)
}

func (t *streamTrack) sortLocked() {
	sort.SliceStable(t.segments, func(i, j int) bool {
		if t.segments[i].StartMS == t.segments[j].StartMS {
			return t.segments[i].EndMS < t.segments[j].EndMS
		}
		return t.segments[i].StartMS < t.segments[j].StartMS
	})
}

// pruneLocked drops segments older than the retention window.
func (t *streamTrack) pruneLocked(now time.Time, retention time.Duration) {
	if retention <= 0 {
		return
	}
	cutoff := now.Add(-retention)
	kept := t.segments[:0]
	for _, segment := range t.segments {
		if segment.ReceivedAt.Before(cutoff) {
			t.bytes -= len(segment.Text)
			continue
		}
		kept = append(kept, segment)
	}
	t.segments = kept
}

// pruneInsightLocked drops an insight whose update time is older than the
// retention window.
func (t *streamTrack) pruneInsightLocked(now time.Time, retention time.Duration) {
	if t.insight == nil || retention <= 0 {
		return
	}
	if t.insight.UpdatedAt.Before(now.Add(-retention)) {
		t.insight = nil
	}
}

// trimLocked enforces the segment count and byte budgets. Oldest segments are
// dropped first; the newest segment is always kept.
func (t *streamTrack) trimLocked(cfg config.TranscriptConfig) {
	if cfg.MaxSegments > 0 && len(t.segments) > cfg.MaxSegments {
		drop := len(t.segments) - cfg.MaxSegments
		for i := 0; i < drop; i++ {
			t.bytes -= len(t.segments[i].Text)
		}
		t.segments = append([]core.TranscriptSegment(nil), t.segments[drop:]...)
	}
	for cfg.MaxBytes > 0 && t.bytes > cfg.MaxBytes && len(t.segments) > 1 {
		t.bytes -= len(t.segments[0].Text)
		t.segments = t.segments[1:]
	}
}

func removeStreamKey(keys []string, target string) []string {
	for i, key := range keys {
		if key == target {
			return append(keys[:i], keys[i+1:]...)
		}
	}
	return keys
}

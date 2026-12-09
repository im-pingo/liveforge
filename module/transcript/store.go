package transcript

import (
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
}

type streamTrack struct {
	mu       sync.RWMutex
	segments []core.TranscriptSegment
	bytes    int
	lastSeen time.Time
}

func newStore() *store {
	return &store{streams: make(map[string]*streamTrack)}
}

// add merges a validated batch into one stream and reports how many segments
// were accepted. The caller has already bounded each segment.
func (s *store) add(streamKey string, incoming []core.TranscriptSegment, cfg config.TranscriptConfig) {
	now := time.Now().UTC()

	s.mu.Lock()
	track, ok := s.streams[streamKey]
	if !ok {
		if cfg.MaxStreams > 0 && len(s.order) >= cfg.MaxStreams && len(s.order) > 0 {
			oldest := s.order[0]
			delete(s.streams, oldest)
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
	track.pruneLocked(time.Now().UTC(), retention)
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

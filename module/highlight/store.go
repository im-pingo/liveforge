package highlight

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"time"
)

const (
	highlightIDPrefix = "hl_"
	highlightIDBytes  = 8
)

// Highlight lifecycle states.
const (
	StatePending = "pending"
	StateReady   = "ready"
	StateFailed  = "failed"
)

// Highlight is the management representation of one automatic highlight clip.
// WindowStartMS and WindowEndMS are the requested media DTS window of a rewind
// clip; they are omitted for live clips, including a rewind that fell back to
// a live clip. Truncated reports a ready clip that covers only part of the
// requested window.
type Highlight struct {
	ID            string     `json:"id"`
	StreamKey     string     `json:"stream_key"`
	State         string     `json:"state"`
	Trigger       string     `json:"trigger"`
	EventType     string     `json:"event_type,omitempty"`
	Label         string     `json:"label,omitempty"`
	Text          string     `json:"text,omitempty"`
	Confidence    float64    `json:"confidence,omitempty"`
	WindowStartMS int64      `json:"window_start_ms,omitempty"`
	WindowEndMS   int64      `json:"window_end_ms,omitempty"`
	CaptureID     string     `json:"capture_id,omitempty"`
	ContentPath   string     `json:"content_path,omitempty"`
	SizeBytes     int64      `json:"size_bytes,omitempty"`
	DurationMS    int64      `json:"duration_ms,omitempty"`
	Truncated     bool       `json:"truncated,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	CompletedAt   *time.Time `json:"completed_at,omitempty"`
	Error         string     `json:"error,omitempty"`
}

// store keeps a bounded, retained window of highlights in memory. Records are
// created pending and updated in place when the clip reaches a terminal state.
// Pending records are never evicted or expired, so a running job can always
// record its outcome; their number is bounded by the job queue and workers.
// Retention for terminal records counts from completion.
type store struct {
	mu        sync.Mutex
	items     map[string]*Highlight
	order     []string
	max       int
	retention time.Duration
	now       func() time.Time
}

func newStore(max int, retention time.Duration) *store {
	return &store{
		items:     make(map[string]*Highlight),
		max:       max,
		retention: retention,
		now:       time.Now,
	}
}

func newHighlightID() (string, error) {
	var raw [highlightIDBytes]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate highlight id: %w", err)
	}
	return highlightIDPrefix + hex.EncodeToString(raw[:]), nil
}

// create stores a new pending highlight and returns the stored record.
func (s *store) create(h Highlight) (Highlight, error) {
	id, err := newHighlightID()
	if err != nil {
		return Highlight{}, err
	}
	now := s.now().UTC()
	h.ID = id
	h.State = StatePending
	h.CreatedAt = now
	h.CompletedAt = nil
	h.Error = ""

	s.mu.Lock()
	s.pruneLocked(now)
	s.items[id] = &h
	s.order = append(s.order, id)
	s.trimLocked()
	s.mu.Unlock()
	return h, nil
}

// update applies fn to one record and returns the updated copy.
func (s *store) update(id string, fn func(*Highlight)) (Highlight, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.items[id]
	if !ok {
		return Highlight{}, false
	}
	fn(item)
	return *item, true
}

// get returns one retained record by ID.
func (s *store) get(id string) (Highlight, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(s.now().UTC())
	item, ok := s.items[id]
	if !ok {
		return Highlight{}, false
	}
	return *item, true
}

// list returns retained highlights newest first, optionally filtered by
// stream key and state.
func (s *store) list(streamKey, state string, limit int) []Highlight {
	if limit <= 0 {
		return []Highlight{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(s.now().UTC())
	out := make([]Highlight, 0, min(limit, len(s.order)))
	for i := len(s.order) - 1; i >= 0 && len(out) < limit; i-- {
		item, ok := s.items[s.order[i]]
		if !ok {
			continue
		}
		if streamKey != "" && item.StreamKey != streamKey {
			continue
		}
		if state != "" && item.State != state {
			continue
		}
		out = append(out, *item)
	}
	return out
}

// count returns the number of retained highlights after applying retention.
func (s *store) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(s.now().UTC())
	return len(s.items)
}

func (s *store) setRetention(retention time.Duration) {
	s.mu.Lock()
	s.retention = retention
	s.mu.Unlock()
}

// pruneLocked drops terminal records whose completion (or creation, when no
// completion time is set) is older than the retention window. Callers hold mu.
func (s *store) pruneLocked(now time.Time) {
	if s.retention <= 0 || len(s.order) == 0 {
		return
	}
	cutoff := now.Add(-s.retention)
	kept := s.order[:0]
	for _, id := range s.order {
		item, ok := s.items[id]
		if !ok {
			continue
		}
		if item.State != StatePending && retainedSince(item).Before(cutoff) {
			delete(s.items, id)
			continue
		}
		kept = append(kept, id)
	}
	clear(s.order[len(kept):])
	s.order = kept
}

// trimLocked evicts the oldest terminal records beyond the configured bound.
// Pending records stay until their job finishes. Callers hold mu.
func (s *store) trimLocked() {
	excess := len(s.order) - s.max
	if excess <= 0 {
		return
	}
	kept := s.order[:0]
	for _, id := range s.order {
		item, ok := s.items[id]
		if !ok {
			continue
		}
		if excess > 0 && item.State != StatePending {
			delete(s.items, id)
			excess--
			continue
		}
		kept = append(kept, id)
	}
	clear(s.order[len(kept):])
	s.order = kept
}

func retainedSince(item *Highlight) time.Time {
	if item.CompletedAt != nil {
		return *item.CompletedAt
	}
	return item.CreatedAt
}

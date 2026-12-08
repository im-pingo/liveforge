package moderation

import (
	"strconv"
	"sync"
	"time"
)

// Hit is one retained moderation match.
type Hit struct {
	ID          string    `json:"id"`
	Time        time.Time `json:"time"`
	StreamKey   string    `json:"stream_key"`
	PublisherID string    `json:"publisher_id,omitempty"`
	Rule        string    `json:"rule"`
	Label       string    `json:"label,omitempty"`
	EventType   string    `json:"event_type,omitempty"`
	Confidence  float64   `json:"confidence,omitempty"`
	Text        string    `json:"text,omitempty"`
	Action      string    `json:"action"`
	Kicked      bool      `json:"kicked"`
}

// hitStore retains recent moderation matches in a bounded ring.
type hitStore struct {
	mu      sync.RWMutex
	max     int
	seq     uint64
	entries []Hit
	start   int
}

func newHitStore(max int) *hitStore {
	if max <= 0 {
		max = 1
	}
	return &hitStore{max: max}
}

// add assigns an ID and retains the hit, evicting the oldest entry.
func (s *hitStore) add(hit Hit) Hit {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	hit.ID = strconv.FormatUint(s.seq, 10)
	if hit.Time.IsZero() {
		hit.Time = time.Now().UTC()
	}
	if len(s.entries) < s.max {
		s.entries = append(s.entries, hit)
		return hit
	}
	s.entries[s.start] = hit
	s.start = (s.start + 1) % s.max
	return hit
}

// list returns matching hits newest first.
func (s *hitStore) list(streamKey string, limit int) []Hit {
	s.mu.RLock()
	defer s.mu.RUnlock()
	total := len(s.entries)
	if total == 0 {
		return []Hit{}
	}
	if limit <= 0 || limit > total {
		limit = total
	}
	out := make([]Hit, 0, limit)
	for i := total - 1; i >= 0 && len(out) < limit; i-- {
		hit := s.entries[(s.start+i)%total]
		if streamKey != "" && hit.StreamKey != streamKey {
			continue
		}
		out = append(out, hit)
	}
	return out
}

func (s *hitStore) len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.entries)
}

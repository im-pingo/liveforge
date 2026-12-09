package moderation

import (
	"errors"
	"strconv"
	"sync"
	"time"
)

const (
	statusOpen         = "open"
	statusAcknowledged = "acknowledged"
	statusResolved     = "resolved"
)

var errHitNotFound = errors.New("moderation hit not found")

// Hit is one retained moderation match and its review state.
type Hit struct {
	ID          string     `json:"id"`
	Time        time.Time  `json:"time"`
	StreamKey   string     `json:"stream_key"`
	PublisherID string     `json:"publisher_id,omitempty"`
	Rule        string     `json:"rule"`
	Label       string     `json:"label,omitempty"`
	EventType   string     `json:"event_type,omitempty"`
	Confidence  float64    `json:"confidence,omitempty"`
	Text        string     `json:"text,omitempty"`
	Action      string     `json:"action"`
	Kicked      bool       `json:"kicked"`
	Policy      string     `json:"policy,omitempty"`
	Status      string     `json:"status"`
	Reviewer    string     `json:"reviewer,omitempty"`
	Note        string     `json:"note,omitempty"`
	ReviewedAt  *time.Time `json:"reviewed_at,omitempty"`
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
	if hit.Status == "" {
		hit.Status = statusOpen
	}
	if len(s.entries) < s.max {
		s.entries = append(s.entries, hit)
		return hit
	}
	s.entries[s.start] = hit
	s.start = (s.start + 1) % s.max
	return hit
}

// list returns matching hits newest first. An empty status matches every
// review state, and "all" is accepted as an alias.
func (s *hitStore) list(streamKey, status string, limit int) []Hit {
	s.mu.RLock()
	defer s.mu.RUnlock()
	total := len(s.entries)
	if total == 0 {
		return []Hit{}
	}
	if limit <= 0 || limit > total {
		limit = total
	}
	filterStatus := status != "" && status != "all"
	out := make([]Hit, 0, limit)
	for i := total - 1; i >= 0 && len(out) < limit; i-- {
		hit := s.entries[(s.start+i)%total]
		if streamKey != "" && hit.StreamKey != streamKey {
			continue
		}
		if filterStatus && hit.Status != status {
			continue
		}
		out = append(out, hit)
	}
	return out
}

// update mutates one retained hit by ID and returns the result.
func (s *hitStore) update(id string, mutate func(*Hit) error) (Hit, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.entries {
		hit := &s.entries[(s.start+i)%len(s.entries)]
		if hit.ID != id {
			continue
		}
		if err := mutate(hit); err != nil {
			return Hit{}, err
		}
		return *hit, nil
	}
	return Hit{}, errHitNotFound
}

func (s *hitStore) len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.entries)
}

// stats reports open and reviewed hit counts.
func (s *hitStore) stats() (open, reviewed int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i := 0; i < len(s.entries); i++ {
		hit := s.entries[(s.start+i)%len(s.entries)]
		if hit.Status == "" || hit.Status == statusOpen {
			open++
			continue
		}
		reviewed++
	}
	return open, reviewed
}

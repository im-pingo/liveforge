package gb28181

import (
	"strconv"
	"sync"
	"time"
)

// alarmStoreCapacity bounds the retained alarm history.
const alarmStoreCapacity = 512

// AlarmRecord is one retained alarm notification.
type AlarmRecord struct {
	ID         string    `json:"id"`
	DeviceID   string    `json:"device_id"`
	Priority   string    `json:"priority,omitempty"`
	Method     string    `json:"method,omitempty"`
	Type       string    `json:"type,omitempty"`
	AlarmTime  string    `json:"alarm_time,omitempty"`
	ReceivedAt time.Time `json:"received_at"`
}

// alarmStore retains the most recent alarms in a bounded ring so a device
// cannot grow process memory by flooding MESSAGE requests.
type alarmStore struct {
	mu      sync.RWMutex
	max     int
	seq     uint64
	entries []AlarmRecord
	start   int
}

func newAlarmStore(max int) *alarmStore {
	if max <= 0 {
		max = alarmStoreCapacity
	}
	return &alarmStore{max: max}
}

// add assigns an ID and retains the record, evicting the oldest entry.
func (s *alarmStore) add(record AlarmRecord) AlarmRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	record.ID = strconv.FormatUint(s.seq, 10)
	if record.ReceivedAt.IsZero() {
		record.ReceivedAt = time.Now().UTC()
	}
	if len(s.entries) < s.max {
		s.entries = append(s.entries, record)
		return record
	}
	s.entries[s.start] = record
	s.start = (s.start + 1) % s.max
	return record
}

// list returns matching records newest first.
func (s *alarmStore) list(deviceID, method, alarmType string, limit int) []AlarmRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	total := len(s.entries)
	if total == 0 {
		return []AlarmRecord{}
	}
	if limit <= 0 || limit > total {
		limit = total
	}
	out := make([]AlarmRecord, 0, limit)
	for i := total - 1; i >= 0 && len(out) < limit; i-- {
		record := s.entries[(s.start+i)%total]
		if deviceID != "" && record.DeviceID != deviceID {
			continue
		}
		if method != "" && record.Method != method {
			continue
		}
		if alarmType != "" && record.Type != alarmType {
			continue
		}
		out = append(out, record)
	}
	return out
}

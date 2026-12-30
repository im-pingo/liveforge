package playout

import (
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/config"
)

// maxEPGPrograms bounds the number of programs returned by one EPG query.
const maxEPGPrograms = 4096

// Program is one scheduled playout slot on a channel's EPG timeline.
type Program struct {
	Channel     string    `json:"channel"`
	StreamKey   string    `json:"stream_key"`
	Title       string    `json:"title"`
	Description string    `json:"description,omitempty"`
	Source      string    `json:"source"`
	ItemIndex   int       `json:"item_index"`
	Start       time.Time `json:"start"`
	End         time.Time `json:"end"`
}

// slot identifies the playlist item airing at an instant.
type slot struct {
	Index  int
	Start  time.Time
	End    time.Time
	Offset time.Duration
}

// schedule is an immutable projection of a channel playlist over time.
// Item durations define one cycle; the anchor pins the cycle's first item.
type schedule struct {
	items     []config.PlayoutItemConfig
	durations []time.Duration
	prefix    []time.Duration // prefix[i] is the sum of durations before item i; len n+1
	cycle     time.Duration
	loop      bool
	anchor    time.Time
}

func newSchedule(cfg config.PlayoutChannelConfig, anchor time.Time) *schedule {
	n := len(cfg.Items)
	s := &schedule{
		items:     append([]config.PlayoutItemConfig(nil), cfg.Items...),
		durations: make([]time.Duration, n),
		prefix:    make([]time.Duration, n+1),
		loop:      cfg.ChannelLoop(),
		anchor:    anchor,
	}
	for i, item := range cfg.Items {
		s.durations[i] = item.Duration
		s.prefix[i+1] = s.prefix[i] + item.Duration
	}
	s.cycle = s.prefix[n]
	return s
}

// reanchored returns a copy of the schedule whose anchor places item index at
// time at, so the EPG matches the item a (re)started process plays first.
func (s *schedule) reanchored(at time.Time, index int) *schedule {
	next := *s
	if index >= 0 && index < len(s.items) {
		next.anchor = at.Add(-s.prefix[index])
	}
	return &next
}

// at returns the slot airing at t. Looping schedules cover every instant;
// non-looping schedules cover only [anchor, anchor+cycle).
func (s *schedule) at(t time.Time) (slot, bool) {
	if len(s.items) == 0 || s.cycle <= 0 {
		return slot{}, false
	}
	elapsed := t.Sub(s.anchor)
	if s.loop {
		pos := floorMod(elapsed, s.cycle)
		return s.slotAtOffset(t, pos), true
	}
	if elapsed < 0 || elapsed >= s.cycle {
		return slot{}, false
	}
	return s.slotAtOffset(t, elapsed), true
}

func (s *schedule) slotAtOffset(t time.Time, pos time.Duration) slot {
	index := 0
	for i := range s.durations {
		if pos < s.prefix[i+1] {
			index = i
			break
		}
		index = i
	}
	offset := pos - s.prefix[index]
	start := t.Add(-offset)
	return slot{
		Index:  index,
		Start:  start,
		End:    start.Add(s.durations[index]),
		Offset: offset,
	}
}

// programs returns the programs overlapping [from, to) in timeline order.
// truncated reports that more programs overlap the window than limit allows.
func (s *schedule) programs(channel, streamKey string, from, to time.Time, limit int) ([]Program, bool) {
	out := make([]Program, 0)
	if limit <= 0 || !to.After(from) || len(s.items) == 0 || s.cycle <= 0 {
		return out, false
	}
	index, start, ok := s.firstProgram(from)
	if !ok {
		return out, false
	}
	truncated := false
	for ok && start.Before(to) {
		if len(out) >= limit {
			truncated = true
			break
		}
		out = append(out, s.program(channel, streamKey, index, start))
		index, start, ok = s.nextProgram(index, start)
	}
	return out, truncated
}

func (s *schedule) firstProgram(from time.Time) (int, time.Time, bool) {
	if !s.loop && from.Before(s.anchor) {
		return 0, s.anchor, true
	}
	current, ok := s.at(from)
	if !ok {
		return 0, time.Time{}, false
	}
	return current.Index, current.Start, true
}

func (s *schedule) nextProgram(index int, start time.Time) (int, time.Time, bool) {
	if index < 0 || index >= len(s.items) {
		return 0, time.Time{}, false
	}
	nextStart := start.Add(s.durations[index])
	if s.loop {
		return (index + 1) % len(s.items), nextStart, true
	}
	if index+1 >= len(s.items) {
		return 0, time.Time{}, false
	}
	return index + 1, nextStart, true
}

func (s *schedule) program(channel, streamKey string, index int, start time.Time) Program {
	item := s.items[index]
	return Program{
		Channel:     channel,
		StreamKey:   streamKey,
		Title:       itemTitle(item),
		Description: item.Description,
		Source:      item.PlayoutSource(),
		ItemIndex:   index,
		Start:       start.UTC(),
		End:         start.Add(s.durations[index]).UTC(),
	}
}

// floorMod returns d mod m in [0, m) for positive m.
func floorMod(d, m time.Duration) time.Duration {
	if m <= 0 {
		return 0
	}
	r := d % m
	if r < 0 {
		r += m
	}
	return r
}

// itemTitle returns the display title of an item: its explicit title or a
// name derived from the configured media source.
func itemTitle(item config.PlayoutItemConfig) string {
	if title := strings.TrimSpace(item.Title); title != "" {
		return title
	}
	switch item.PlayoutSource() {
	case "file":
		return baseWithoutExt(item.File)
	case "recording":
		return baseWithoutExt(item.Recording)
	case "dvr":
		return item.DVR
	}
	return ""
}

func baseWithoutExt(file string) string {
	base := path.Base(filepath.ToSlash(file))
	return strings.TrimSuffix(base, path.Ext(base))
}

// rotateOrder returns playlist indices in playback order starting at index.
// Looping channels wrap around to the beginning; non-looping channels stop at
// the last item.
func rotateOrder(n, index int, loop bool) []int {
	if n <= 0 {
		return nil
	}
	if index < 0 || index >= n {
		index = 0
	}
	if loop {
		order := make([]int, 0, n)
		for k := 0; k < n; k++ {
			order = append(order, (index+k)%n)
		}
		return order
	}
	order := make([]int, 0, n-index)
	for k := index; k < n; k++ {
		order = append(order, k)
	}
	return order
}

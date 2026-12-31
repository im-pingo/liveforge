package playout

import (
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
)

func playoutBool(v bool) *bool { return &v }

func testChannelConfig() config.PlayoutChannelConfig {
	return config.PlayoutChannelConfig{
		Name: "news",
		Items: []config.PlayoutItemConfig{
			{Title: "Headlines", File: "news/headlines.mp4", Duration: time.Hour},
			{Description: "Recorded show", Recording: "live/demo.mp4", Duration: 30 * time.Minute},
			{Title: "Studio DVR", DVR: "live/studio", Duration: 30 * time.Minute},
		},
	}
}

func TestScheduleAtLooping(t *testing.T) {
	anchor := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	s := newSchedule(testChannelConfig(), anchor)
	if !s.loop {
		t.Fatalf("loop = false, want true for default channel config")
	}
	tests := []struct {
		name       string
		at         time.Time
		ok         bool
		index      int
		offset     time.Duration
		startDelta time.Duration
	}{
		{"anchor start", anchor, true, 0, 0, 0},
		{"mid first", anchor.Add(30 * time.Minute), true, 0, 30 * time.Minute, 0},
		{"second start", anchor.Add(time.Hour), true, 1, 0, 0},
		{"mid second", anchor.Add(75 * time.Minute), true, 1, 15 * time.Minute, 0},
		{"third start", anchor.Add(90 * time.Minute), true, 2, 0, 0},
		{"mid third", anchor.Add(110 * time.Minute), true, 2, 20 * time.Minute, 0},
		{"wraps to first", anchor.Add(2 * time.Hour), true, 0, 0, 0},
		{"second cycle second item", anchor.Add(3*time.Hour + 10*time.Minute), true, 1, 10 * time.Minute, 0},
		{"before anchor wraps backwards", anchor.Add(-30 * time.Minute), true, 2, 0, 0},
		{"before anchor mid item", anchor.Add(-45 * time.Minute), true, 1, 15 * time.Minute, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			slot, ok := s.at(tt.at)
			if ok != tt.ok {
				t.Fatalf("at(%s) ok = %v, want %v", tt.at, ok, tt.ok)
			}
			if !ok {
				return
			}
			if slot.Index != tt.index {
				t.Errorf("index = %d, want %d", slot.Index, tt.index)
			}
			if slot.Offset != tt.offset {
				t.Errorf("offset = %s, want %s", slot.Offset, tt.offset)
			}
			wantStart := tt.at.Add(-tt.offset).Add(tt.startDelta)
			if !slot.Start.Equal(wantStart) {
				t.Errorf("start = %s, want %s", slot.Start, wantStart)
			}
			wantEnd := slot.Start.Add(s.durations[slot.Index])
			if !slot.End.Equal(wantEnd) {
				t.Errorf("end = %s, want %s", slot.End, wantEnd)
			}
		})
	}
}

func TestScheduleAtNonLooping(t *testing.T) {
	anchor := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	cfg := testChannelConfig()
	cfg.Loop = playoutBool(false)
	s := newSchedule(cfg, anchor)
	if s.loop {
		t.Fatalf("loop = true, want false")
	}
	if _, ok := s.at(anchor.Add(-time.Second)); ok {
		t.Errorf("at before anchor = ok, want no slot")
	}
	if slot, ok := s.at(anchor); !ok || slot.Index != 0 || slot.Offset != 0 {
		t.Errorf("at(anchor) = (%+v, %v), want index 0 offset 0", slot, ok)
	}
	if slot, ok := s.at(anchor.Add(119 * time.Minute)); !ok || slot.Index != 2 || slot.Offset != 29*time.Minute {
		t.Errorf("at(119m) = (%+v, %v), want index 2 offset 29m", slot, ok)
	}
	if _, ok := s.at(anchor.Add(2 * time.Hour)); ok {
		t.Errorf("at(cycle) = ok, want no slot")
	}
	if _, ok := s.at(anchor.Add(3 * time.Hour)); ok {
		t.Errorf("at(after cycle) = ok, want no slot")
	}
}

func TestScheduleProgramsLooping(t *testing.T) {
	anchor := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	s := newSchedule(testChannelConfig(), anchor)

	from := anchor.Add(30 * time.Minute)
	to := anchor.Add(2*time.Hour + 30*time.Minute)
	programs, truncated := s.programs("news", "playout/news", from, to, maxEPGPrograms)
	if truncated {
		t.Fatalf("truncated = true, want false")
	}
	want := []struct {
		title string
		index int
		start time.Time
		end   time.Time
	}{
		{"Headlines", 0, anchor, anchor.Add(time.Hour)},
		{"demo", 1, anchor.Add(time.Hour), anchor.Add(90 * time.Minute)},
		{"Studio DVR", 2, anchor.Add(90 * time.Minute), anchor.Add(2 * time.Hour)},
		{"Headlines", 0, anchor.Add(2 * time.Hour), anchor.Add(3 * time.Hour)},
	}
	if len(programs) != len(want) {
		t.Fatalf("len(programs) = %d, want %d: %+v", len(programs), len(want), programs)
	}
	for i, w := range want {
		p := programs[i]
		if p.Title != w.title || p.ItemIndex != w.index {
			t.Errorf("programs[%d] = (%q, index %d), want (%q, index %d)", i, p.Title, p.ItemIndex, w.title, w.index)
		}
		if !p.Start.Equal(w.start) || !p.End.Equal(w.end) {
			t.Errorf("programs[%d] = [%s, %s), want [%s, %s)", i, p.Start, p.End, w.start, w.end)
		}
		if p.Channel != "news" || p.StreamKey != "playout/news" {
			t.Errorf("programs[%d] channel/stream = %q/%q", i, p.Channel, p.StreamKey)
		}
	}
	if programs[0].Description != "" {
		t.Errorf("programs[0].Description = %q, want empty", programs[0].Description)
	}
	if programs[1].Description != "Recorded show" {
		t.Errorf("programs[1].Description = %q, want Recorded show", programs[1].Description)
	}
	if programs[0].Source != "file" || programs[1].Source != "recording" || programs[2].Source != "dvr" {
		t.Errorf("sources = %q, %q, %q", programs[0].Source, programs[1].Source, programs[2].Source)
	}
	if !programs[0].Start.Equal(programs[0].Start.UTC()) {
		t.Errorf("program start not UTC: %s", programs[0].Start)
	}
}

func TestScheduleProgramsNonLooping(t *testing.T) {
	anchor := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	cfg := testChannelConfig()
	cfg.Loop = playoutBool(false)
	s := newSchedule(cfg, anchor)

	programs, truncated := s.programs("news", "playout/news", anchor.Add(-time.Hour), anchor.Add(24*time.Hour), maxEPGPrograms)
	if truncated || len(programs) != 3 {
		t.Fatalf("programs = %d truncated=%v, want 3 and false", len(programs), truncated)
	}
	if !programs[0].Start.Equal(anchor) || !programs[2].End.Equal(anchor.Add(2*time.Hour)) {
		t.Errorf("non-looping range = [%s, %s), want [%s, %s)", programs[0].Start, programs[2].End, anchor, anchor.Add(2*time.Hour))
	}

	programs, _ = s.programs("news", "playout/news", anchor.Add(75*time.Minute), anchor.Add(5*time.Hour), maxEPGPrograms)
	if len(programs) != 2 {
		t.Fatalf("programs from mid-second = %d, want 2: %+v", len(programs), programs)
	}
	if programs[0].ItemIndex != 1 || !programs[0].Start.Equal(anchor.Add(time.Hour)) {
		t.Errorf("first program = index %d start %s, want index 1 start %s", programs[0].ItemIndex, programs[0].Start, anchor.Add(time.Hour))
	}
	if programs[1].ItemIndex != 2 || !programs[1].Start.Equal(anchor.Add(90*time.Minute)) {
		t.Errorf("second program = index %d start %s, want index 2 start %s", programs[1].ItemIndex, programs[1].Start, anchor.Add(90*time.Minute))
	}

	if programs, _ := s.programs("news", "playout/news", anchor.Add(2*time.Hour), anchor.Add(3*time.Hour), maxEPGPrograms); len(programs) != 0 {
		t.Errorf("programs after end = %d, want 0", len(programs))
	}
	if programs, _ := s.programs("news", "playout/news", anchor.Add(105*time.Minute), anchor.Add(110*time.Minute), maxEPGPrograms); len(programs) != 1 {
		t.Errorf("programs overlapping window inside last item = %d, want 1", len(programs))
	}
	if programs, _ := s.programs("news", "playout/news", anchor.Add(time.Hour), anchor.Add(time.Hour), maxEPGPrograms); len(programs) != 0 {
		t.Errorf("empty window programs = %d, want 0", len(programs))
	}
	if programs, _ := s.programs("news", "playout/news", anchor.Add(time.Hour), anchor.Add(30*time.Minute), maxEPGPrograms); len(programs) != 0 {
		t.Errorf("inverted window programs = %d, want 0", len(programs))
	}
}

func TestScheduleProgramsLimit(t *testing.T) {
	anchor := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	cfg := config.PlayoutChannelConfig{
		Name:  "loop",
		Items: []config.PlayoutItemConfig{{Title: "Hour", File: "a.mp4", Duration: time.Hour}},
	}
	s := newSchedule(cfg, anchor)
	from, to := anchor, anchor.Add(24*time.Hour)

	programs, truncated := s.programs("loop", "playout/loop", from, to, maxEPGPrograms)
	if truncated || len(programs) != 24 {
		t.Fatalf("full window = %d truncated=%v, want 24 and false", len(programs), truncated)
	}
	programs, truncated = s.programs("loop", "playout/loop", from, to, 5)
	if !truncated || len(programs) != 5 {
		t.Fatalf("limit 5 = %d truncated=%v, want 5 and true", len(programs), truncated)
	}
	if programs, truncated = s.programs("loop", "playout/loop", from, to, 24); truncated || len(programs) != 24 {
		t.Fatalf("limit 24 = %d truncated=%v, want 24 and false", len(programs), truncated)
	}
	if programs, truncated = s.programs("loop", "playout/loop", from, to, 23); !truncated || len(programs) != 23 {
		t.Fatalf("limit 23 = %d truncated=%v, want 23 and true", len(programs), truncated)
	}
	if programs, truncated = s.programs("loop", "playout/loop", from, to, 0); truncated || len(programs) != 0 {
		t.Fatalf("limit 0 = %d truncated=%v, want 0 and false", len(programs), truncated)
	}
}

func TestScheduleEmpty(t *testing.T) {
	anchor := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	s := newSchedule(config.PlayoutChannelConfig{Name: "empty"}, anchor)
	if _, ok := s.at(anchor); ok {
		t.Errorf("at() on empty schedule = ok, want false")
	}
	if programs, truncated := s.programs("empty", "playout/empty", anchor, anchor.Add(time.Hour), 10); len(programs) != 0 || truncated {
		t.Errorf("programs on empty schedule = %d truncated=%v", len(programs), truncated)
	}
}

func TestScheduleReanchored(t *testing.T) {
	anchor := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	orig := newSchedule(testChannelConfig(), anchor)
	at := anchor.Add(3*time.Hour + 10*time.Minute) // second cycle, index 1, offset 10m
	slot, ok := orig.at(at)
	if !ok || slot.Index != 1 {
		t.Fatalf("at(%s) = (%+v, %v), want index 1", at, slot, ok)
	}
	shifted := orig.reanchored(at, slot.Index)
	wantAnchor := at.Add(-time.Hour) // prefix of index 1
	if !shifted.anchor.Equal(wantAnchor) {
		t.Errorf("reanchored anchor = %s, want %s", shifted.anchor, wantAnchor)
	}
	if !orig.anchor.Equal(anchor) {
		t.Errorf("reanchored mutated original anchor to %s", orig.anchor)
	}
	slot, ok = shifted.at(at)
	if !ok || slot.Index != 1 || slot.Offset != 0 {
		t.Errorf("at(%s) on shifted = (%+v, %v), want index 1 offset 0", at, slot, ok)
	}
	if !slot.Start.Equal(at) {
		t.Errorf("shifted start = %s, want %s", slot.Start, at)
	}
	// Item 1 runs 30m, then item 2 runs 30m, then the cycle wraps to item 0.
	if slot, ok = shifted.at(at.Add(50 * time.Minute)); !ok || slot.Index != 2 || slot.Offset != 20*time.Minute {
		t.Errorf("50m later = (%+v, %v), want index 2 offset 20m", slot, ok)
	}
	if slot, ok = shifted.at(at.Add(60 * time.Minute)); !ok || slot.Index != 0 || slot.Offset != 0 {
		t.Errorf("60m later = (%+v, %v), want index 0 offset 0", slot, ok)
	}
}

func TestFloorMod(t *testing.T) {
	tests := []struct {
		d, m, want time.Duration
	}{
		{5, 3, 2},
		{-1, 3, 2},
		{-3, 3, 0},
		{0, 3, 0},
		{-4, 3, 2},
		{7, 3, 1},
	}
	for _, tt := range tests {
		if got := floorMod(tt.d, tt.m); got != tt.want {
			t.Errorf("floorMod(%d, %d) = %d, want %d", tt.d, tt.m, got, tt.want)
		}
	}
}

func TestItemTitle(t *testing.T) {
	tests := []struct {
		name string
		item config.PlayoutItemConfig
		want string
	}{
		{"explicit title trimmed", config.PlayoutItemConfig{Title: "  Morning News  ", File: "a.mp4"}, "Morning News"},
		{"file basename", config.PlayoutItemConfig{File: "news/headlines.mp4"}, "headlines"},
		{"file nested", config.PlayoutItemConfig{File: "a/b/c.tar.gz"}, "c.tar"},
		{"recording basename", config.PlayoutItemConfig{Recording: "live/demo.flv"}, "demo"},
		{"dvr stream key", config.PlayoutItemConfig{DVR: "live/studio"}, "live/studio"},
		{"blank title falls back", config.PlayoutItemConfig{Title: "   ", File: "news/clip.ts"}, "clip"},
		{"no source", config.PlayoutItemConfig{}, ""},
	}
	for _, tt := range tests {
		if got := itemTitle(tt.item); got != tt.want {
			t.Errorf("%s: itemTitle = %q, want %q", tt.name, got, tt.want)
		}
	}
}

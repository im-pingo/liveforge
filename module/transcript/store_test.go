package transcript

import (
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func testConfig() config.TranscriptConfig {
	return config.TranscriptConfig{
		Enabled:               true,
		StreamPattern:         "*",
		FromAnalysis:          true,
		MaxSegments:           10,
		MaxBytes:              4096,
		MaxTextBytes:          128,
		MaxSegmentsPerRequest: 4,
		Retention:             time.Hour,
		MaxStreams:            4,
	}
}

func segment(start, end int64, text string) core.TranscriptSegment {
	return core.TranscriptSegment{StartMS: start, EndMS: end, Text: text}
}

func TestStoreKeepsChronologicalOrder(t *testing.T) {
	st := newStore()
	cfg := testConfig()
	st.add("live/a", []core.TranscriptSegment{
		segment(2000, 3000, "second"),
		segment(0, 1000, "first"),
	}, cfg)
	result := st.query("live/a", 0, 0, "", 10, cfg.Retention)
	if len(result.Segments) != 2 {
		t.Fatalf("segments = %d", len(result.Segments))
	}
	if result.Segments[0].Text != "first" || result.Segments[1].Text != "second" {
		t.Fatalf("order = %+v", result.Segments)
	}
}

func TestStoreUpsertsByID(t *testing.T) {
	st := newStore()
	cfg := testConfig()
	st.add("live/a", []core.TranscriptSegment{{ID: "seg-1", StartMS: 0, EndMS: 1000, Text: "draft"}}, cfg)
	st.add("live/a", []core.TranscriptSegment{{ID: "seg-1", StartMS: 0, EndMS: 1200, Text: "final"}}, cfg)
	result := st.query("live/a", 0, 0, "", 10, cfg.Retention)
	if len(result.Segments) != 1 {
		t.Fatalf("segments = %d", len(result.Segments))
	}
	if result.Segments[0].Text != "final" || result.Segments[0].EndMS != 1200 {
		t.Fatalf("upsert = %+v", result.Segments[0])
	}
}

func TestStoreEnforcesSegmentAndByteBounds(t *testing.T) {
	st := newStore()
	cfg := testConfig()
	cfg.MaxSegments = 3
	cfg.MaxBytes = 80
	cfg.MaxTextBytes = 64
	st.add("live/a", []core.TranscriptSegment{
		segment(0, 1000, strings.Repeat("a", 40)),
		segment(1000, 2000, strings.Repeat("b", 40)),
		segment(2000, 3000, strings.Repeat("c", 40)),
		segment(3000, 4000, strings.Repeat("d", 40)),
	}, cfg)
	result := st.query("live/a", 0, 0, "", 10, cfg.Retention)
	if len(result.Segments) != 2 {
		t.Fatalf("byte bound kept %d segments, want 2", len(result.Segments))
	}
	if result.Segments[0].StartMS != 2000 || result.Segments[1].StartMS != 3000 {
		t.Fatalf("kept segments = %+v", result.Segments)
	}
	cfg.MaxBytes = 1 << 20
	st.add("live/a", []core.TranscriptSegment{
		segment(4000, 5000, "e"),
		segment(5000, 6000, "f"),
	}, cfg)
	result = st.query("live/a", 0, 0, "", 10, cfg.Retention)
	if len(result.Segments) != 3 {
		t.Fatalf("segment bound kept %d segments, want 3", len(result.Segments))
	}
	if result.Segments[0].StartMS != 3000 {
		t.Fatalf("oldest kept = %d", result.Segments[0].StartMS)
	}
}

func TestStoreEvictsLeastRecentlyUsedStream(t *testing.T) {
	st := newStore()
	cfg := testConfig()
	cfg.MaxStreams = 2
	st.add("live/a", []core.TranscriptSegment{segment(0, 1000, "a")}, cfg)
	st.add("live/b", []core.TranscriptSegment{segment(0, 1000, "b")}, cfg)
	st.add("live/c", []core.TranscriptSegment{segment(0, 1000, "c")}, cfg)
	if streams, _ := st.stats(); streams != 2 {
		t.Fatalf("streams = %d", streams)
	}
	if result := st.query("live/a", 0, 0, "", 10, cfg.Retention); len(result.Segments) != 0 {
		t.Fatalf("evicted stream still has segments: %+v", result.Segments)
	}
}

func TestStorePrunesExpiredSegments(t *testing.T) {
	st := newStore()
	cfg := testConfig()
	st.add("live/a", []core.TranscriptSegment{segment(0, 1000, "old"), segment(1000, 2000, "new")}, cfg)
	st.mu.Lock()
	track := st.streams["live/a"]
	st.mu.Unlock()
	track.mu.Lock()
	track.segments[0].ReceivedAt = time.Now().Add(-2 * time.Hour)
	track.mu.Unlock()
	result := st.query("live/a", 0, 0, "", 10, cfg.Retention)
	if len(result.Segments) != 1 || result.Segments[0].Text != "new" {
		t.Fatalf("pruned = %+v", result.Segments)
	}
}

func TestStoreQueryFilters(t *testing.T) {
	st := newStore()
	cfg := testConfig()
	st.add("live/a", []core.TranscriptSegment{
		segment(0, 1000, "alpha"),
		segment(1000, 2000, "beta"),
		segment(2000, 3000, "gamma beta"),
	}, cfg)

	if result := st.query("live/a", 1500, 0, "", 10, cfg.Retention); len(result.Segments) != 2 {
		t.Fatalf("since filter = %+v", result.Segments)
	}
	if result := st.query("live/a", 0, 500, "", 10, cfg.Retention); len(result.Segments) != 1 || result.Segments[0].Text != "alpha" {
		t.Fatalf("until filter = %+v", result.Segments)
	}
	if result := st.query("live/a", 0, 0, "BETA", 10, cfg.Retention); result.Total != 2 {
		t.Fatalf("text filter total = %d", result.Total)
	}
	result := st.query("live/a", 0, 0, "", 1, cfg.Retention)
	if !result.Truncated || len(result.Segments) != 1 || result.Segments[0].Text != "gamma beta" {
		t.Fatalf("limit result = %+v truncated=%v", result.Segments, result.Truncated)
	}
	if result := st.query("live/missing", 0, 0, "", 10, cfg.Retention); len(result.Segments) != 0 {
		t.Fatalf("missing stream = %+v", result.Segments)
	}
}

func TestStoreClear(t *testing.T) {
	st := newStore()
	cfg := testConfig()
	st.add("live/a", []core.TranscriptSegment{segment(0, 1000, "a")}, cfg)
	st.clear("live/a")
	if st.count("live/a") != 0 {
		t.Fatal("clear left segments")
	}
	if streams, segments := st.stats(); streams != 0 || segments != 0 {
		t.Fatalf("stats = %d/%d", streams, segments)
	}
}

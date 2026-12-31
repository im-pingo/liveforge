package httpstream

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/core"
)

func newDateRangeTestModule(t *testing.T, streamKey string) *Module {
	t.Helper()
	m := NewModule()
	now := time.Now()
	m.metadata.add(streamKey, []TimedMetadataEvent{
		{
			TimeMS:      2000,
			DurationMS:  1500,
			SchemeIDURI: "urn:test:score",
			Value:       "goal",
			Data:        json.RawMessage(`{"k":1}`),
		},
		{
			TimeMS:      3000,
			SchemeIDURI: "urn:test:big",
			Value:       "large",
			Data:        json.RawMessage(`{"blob":"` + strings.Repeat("x", maxDateRangeDataBytes) + `"}`),
		},
		{
			TimeMS: 20000,
			Value:  "outside",
		},
	}, 0, now)
	m.subtitles.add(streamKey, []SubtitleCue{
		{StartMS: 8000, EndMS: 10000, Text: "Hello \"world\"\nline"},
		{StartMS: 15000, EndMS: 16000, Text: "later"},
	}, 0)
	return m
}

func TestHLSPlaylistEmitsDateRangesForMetadataAndSubtitles(t *testing.T) {
	const streamKey = "live/daterange"
	m := newDateRangeTestModule(t, streamKey)
	anchor := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	mgr := NewHLSManager(streamKey, "/"+streamKey, 6.0, 3)
	mgr.mu.Lock()
	mgr.segments = []*HLSSegment{
		{SeqNum: 0, Duration: 6.0, StartDTS: 1000, EndDTS: 7000, ProgramTime: anchor, Data: []byte("seg0")},
		{SeqNum: 1, Duration: 6.0, StartDTS: 7000, EndDTS: 13000, ProgramTime: anchor.Add(6 * time.Second), Data: []byte("seg1")},
	}
	mgr.nextSeqNum = 2
	mgr.mu.Unlock()
	mgr.SetDateRangeSource(func(startMS, endMS int64) []hlsDateRange {
		return m.hlsDateRanges(streamKey, startMS, endMS)
	})

	playlist := mgr.GenerateM3U8()

	subCue := SubtitleCue{StartMS: 8000, EndMS: 10000, Text: "Hello \"world\"\nline"}
	subID := subtitleDateRangeID("und", subCue)
	wants := []string{
		// Metadata event at DTS 2000 maps to anchor + (2000-1000)ms.
		`#EXT-X-DATERANGE:ID="liveforge-metadata-1",CLASS="com.liveforge.metadata",START-DATE="2026-12-23T12:00:01.000Z",END-DATE="2026-12-23T12:00:02.500Z",DURATION=1.500,X-LIVEFORGE-SCHEME="urn:test:score",X-LIVEFORGE-VALUE="goal",X-LIVEFORGE-TIME-MS="2000",X-LIVEFORGE-DURATION-MS="1500",X-LIVEFORGE-DATA=0x7b226b223a317d`,
		// Oversized data is omitted but the event still renders.
		`#EXT-X-DATERANGE:ID="liveforge-metadata-2",CLASS="com.liveforge.metadata",START-DATE="2026-12-23T12:00:02.000Z",X-LIVEFORGE-SCHEME="urn:test:big",X-LIVEFORGE-VALUE="large",X-LIVEFORGE-TIME-MS="3000"`,
		// Subtitle cue at DTS 8000 maps to anchor + 7s; quotes and newlines are stripped.
		`#EXT-X-DATERANGE:ID="` + subID + `",CLASS="com.liveforge.subtitle",START-DATE="2026-12-23T12:00:07.000Z",END-DATE="2026-12-23T12:00:09.000Z",DURATION=2.000,X-LIVEFORGE-TEXT="Hello worldline",X-LIVEFORGE-START-MS="8000",X-LIVEFORGE-END-MS="10000",X-LIVEFORGE-LANGUAGE="und"`,
	}
	for _, want := range wants {
		if !strings.Contains(playlist, want) {
			t.Fatalf("playlist missing %q:\n%s", want, playlist)
		}
	}
	for _, unwanted := range []string{"outside", "later", "X-LIVEFORGE-DATA=0x7b22626c6f6222"} {
		if strings.Contains(playlist, unwanted) {
			t.Fatalf("playlist unexpectedly contains %q:\n%s", unwanted, playlist)
		}
	}

	// Date ranges appear after MEDIA-SEQUENCE and before the first segment tag,
	// ordered by start time.
	seqIdx := strings.Index(playlist, "#EXT-X-MEDIA-SEQUENCE")
	metaIdx := strings.Index(playlist, `ID="liveforge-metadata-1"`)
	meta2Idx := strings.Index(playlist, `ID="liveforge-metadata-2"`)
	subIdx := strings.Index(playlist, `ID="`+subID+`"`)
	infIdx := strings.Index(playlist, "#EXTINF")
	if seqIdx < 0 || seqIdx >= metaIdx || metaIdx >= meta2Idx || meta2Idx >= subIdx || subIdx >= infIdx {
		t.Fatalf("date range ordering wrong (seq=%d meta=%d meta2=%d sub=%d inf=%d):\n%s", seqIdx, metaIdx, meta2Idx, subIdx, infIdx, playlist)
	}

	// A window without any events emits no DATERANGE tags.
	mgr.SetDateRangeSource(func(startMS, endMS int64) []hlsDateRange { return nil })
	if out := mgr.GenerateM3U8(); strings.Contains(out, "#EXT-X-DATERANGE") {
		t.Fatalf("unexpected DATERANGE with empty source:\n%s", out)
	}
}

func TestHLSDateRangesWindowAndOverlap(t *testing.T) {
	const streamKey = "live/window"
	m := NewModule()
	m.metadata.add(streamKey, []TimedMetadataEvent{
		{TimeMS: 500, DurationMS: 1000, Value: "overlap-start"},
		{TimeMS: 500, DurationMS: 500, Value: "end-at-start"},
		{TimeMS: 3000, Value: "point-in"},
		{TimeMS: 4000, Value: "point-at-end"},
	}, 0, time.Now())
	m.subtitles.add(streamKey, []SubtitleCue{
		{StartMS: 1000, EndMS: 2000, Text: "span"},
		{StartMS: 2500, EndMS: 2500, Text: "empty"},
	}, 0)

	ranges := m.hlsDateRanges(streamKey, 1000, 4000)
	values := map[string]bool{}
	for _, r := range ranges {
		for _, a := range r.Attrs {
			if a.Name == "X-LIVEFORGE-VALUE" {
				values[a.Text] = true
			}
			if a.Name == "X-LIVEFORGE-TEXT" {
				values[a.Text] = true
			}
		}
	}
	if !values["overlap-start"] || !values["span"] || !values["point-in"] {
		t.Fatalf("expected overlapping events, got %v", values)
	}
	if values["end-at-start"] || values["point-at-end"] || values["empty"] {
		t.Fatalf("unexpected boundary events, got %v", values)
	}
	if got := m.hlsDateRanges(streamKey, 1000, 1000); got != nil {
		t.Fatalf("empty window returned %v", got)
	}
	if got := m.hlsDateRanges("live/missing", 0, 1000); got != nil {
		t.Fatalf("unknown stream returned %v", got)
	}
}

func TestSubtitleDateRangeIDStable(t *testing.T) {
	a := SubtitleCue{StartMS: 100, EndMS: 200, Text: "same"}
	equal := SubtitleCue{StartMS: 100, EndMS: 200, Text: "same"}
	if subtitleDateRangeID("und", a) != subtitleDateRangeID("und", equal) {
		t.Fatal("subtitle date range ID is not deterministic")
	}
	if subtitleDateRangeID("und", a) == subtitleDateRangeID("und", SubtitleCue{StartMS: 100, EndMS: 200, Text: "other"}) {
		t.Fatal("different subtitle text produced the same date range ID")
	}
	if subtitleDateRangeID("und", a) == subtitleDateRangeID("und", SubtitleCue{StartMS: 101, EndMS: 200, Text: "same"}) {
		t.Fatal("different subtitle start produced the same date range ID")
	}
	if line := formatHLSDateRange(hlsDateRange{ID: "x", Class: "c"}, time.Time{}); line != "" {
		t.Fatalf("zero start rendered %q", line)
	}
	if line := formatHLSDateRange(hlsDateRange{Class: "c"}, time.Now()); line != "" {
		t.Fatalf("empty ID rendered %q", line)
	}
}

func TestLLHLSPlaylistEmitsProgramDateTimeAndDateRanges(t *testing.T) {
	anchor := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	mgr := NewLLHLSManager("live/ll", "/live/ll", 0.5, 4.0, 5, "fmp4")

	var gotStart, gotEnd int64
	mgr.SetDateRangeSource(func(startMS, endMS int64) []hlsDateRange {
		gotStart, gotEnd = startMS, endMS
		return []hlsDateRange{
			{ID: "evt-1", Class: metadataDateRangeClass, StartMS: 5500, DurationMS: 1000},
		}
	})
	mgr.SetAIGCStateSource(func() *core.AIGCState {
		return &core.AIGCState{
			Declared:   &core.AIGCMetadata{Label: "AI生成"},
			DeclaredBy: core.AIGCDeclaredByAPI,
			DeclaredAt: anchor,
		}
	})

	mgr.mu.Lock()
	mgr.segments = []*LLHLSSegment{
		{MSN: 0, Duration: 4.0, StartDTS: 1000, EndDTS: 5000, ProgramTime: anchor},
		{MSN: 1, Duration: 4.0, StartDTS: 5000, EndDTS: 9000, ProgramTime: anchor.Add(4 * time.Second)},
	}
	mgr.currentParts = []*LLHLSPart{{Index: 0, Duration: 0.5, Independent: true}}
	mgr.currentMSN = 2
	mgr.programEnd = anchor.Add(8 * time.Second)
	mgr.mu.Unlock()

	out, err := mgr.GeneratePlaylist(context.Background(), -1, -1, false)
	if err != nil {
		t.Fatalf("GeneratePlaylist: %v", err)
	}
	if gotStart != 1000 || gotEnd != 9000 {
		t.Fatalf("date range window = [%d,%d), want [1000,9000)", gotStart, gotEnd)
	}
	wants := []string{
		`#EXT-X-PROGRAM-DATE-TIME:2026-12-23T12:00:00.000Z`,
		`#EXT-X-PROGRAM-DATE-TIME:2026-12-23T12:00:04.000Z`,
		`#EXT-X-PROGRAM-DATE-TIME:2026-12-23T12:00:08.000Z`,
		`#EXT-X-DATERANGE:ID="evt-1",CLASS="com.liveforge.metadata",START-DATE="2026-12-23T12:00:04.500Z",END-DATE="2026-12-23T12:00:05.500Z",DURATION=1.000`,
		`#EXT-X-DATERANGE:ID="liveforge-aigc-declared-1798027200000",CLASS="com.liveforge.aigc",START-DATE="2026-12-23T12:00:00.000Z",X-LIVEFORGE-AIGC-FORMAT="liveforge",X-LIVEFORGE-AIGC-SOURCE="declared",X-LIVEFORGE-AIGC-LABEL="AI生成"`,
	}
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Fatalf("playlist missing %q:\n%s", want, out)
		}
	}
	// DATERANGE tags precede the media segments; segment PDT precedes EXTINF;
	// the in-progress segment PDT precedes its first part.
	dateIdx := strings.Index(out, "#EXT-X-DATERANGE")
	firstInf := strings.Index(out, "#EXTINF")
	pdtIdx := strings.Index(out, "#EXT-X-PROGRAM-DATE-TIME:2026-12-23T12:00:00.000Z")
	partIdx := strings.Index(out, "#EXT-X-PART:")
	curPDTIdx := strings.Index(out, "#EXT-X-PROGRAM-DATE-TIME:2026-12-23T12:00:08.000Z")
	if dateIdx < 0 || dateIdx >= pdtIdx || pdtIdx >= firstInf || partIdx <= firstInf || curPDTIdx <= firstInf || curPDTIdx >= partIdx {
		t.Fatalf("unexpected tag ordering:\n%s", out)
	}
}

func TestLLHLSManagerAssignsSegmentProgramTime(t *testing.T) {
	mgr := NewLLHLSManager("live/ll", "/live/ll", 0.5, 4.0, 5, "fmp4")
	first := &LLHLSSegment{MSN: 0, Duration: 4.0, StartDTS: 0, EndDTS: 4000}
	mgr.segmenter.callbacks.OnSegment(first)
	second := &LLHLSSegment{MSN: 1, Duration: 2.5, StartDTS: 4000, EndDTS: 6500}
	mgr.segmenter.callbacks.OnSegment(second)

	if first.ProgramTime.IsZero() {
		t.Fatal("first segment has no program time")
	}
	if !second.ProgramTime.Equal(first.ProgramTime.Add(4 * time.Second)) {
		t.Fatalf("second program time = %v, want %v", second.ProgramTime, first.ProgramTime.Add(4*time.Second))
	}
	mgr.mu.Lock()
	programEnd := mgr.programEnd
	mgr.mu.Unlock()
	if !programEnd.Equal(second.ProgramTime.Add(2500 * time.Millisecond)) {
		t.Fatalf("program end = %v, want %v", programEnd, second.ProgramTime.Add(2500*time.Millisecond))
	}
	if len(mgr.segments) != 2 {
		t.Fatalf("segments = %d, want 2", len(mgr.segments))
	}
}

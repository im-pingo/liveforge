package httpstream

import (
	"context"
	"strings"
	"testing"

	configruntime "github.com/im-pingo/liveforge/config/runtime"
	"github.com/im-pingo/liveforge/core"
)

func TestLLHLSPlaylistGenerate_BasicTags(t *testing.T) {
	p := NewLLHLSPlaylist(0.2, 6.0, "/live/test", "fmp4")

	segments := []*LLHLSSegment{
		{
			MSN:      0,
			Duration: 6.0,
			Parts: []*LLHLSPart{
				{Index: 0, Duration: 0.2, Independent: true},
				{Index: 1, Duration: 0.2, Independent: false},
			},
		},
	}
	currentParts := []*LLHLSPart{
		{Index: 0, Duration: 0.2, Independent: true},
	}

	m3u8 := p.Generate(segments, currentParts, 1, false, false)

	checks := []string{
		"#EXTM3U",
		"#EXT-X-VERSION:9",
		"#EXT-X-TARGETDURATION:6",
		"#EXT-X-PART-INF:PART-TARGET=0.200",
		"#EXT-X-SERVER-CONTROL:CAN-BLOCK-RELOAD=YES",
		"PART-HOLD-BACK=0.600",
		"#EXT-X-MAP:URI=\"/live/test/init.mp4\"",
		"#EXT-X-MEDIA-SEQUENCE:0",
		"#EXTINF:6.000,",
		"/live/test/0.m4s",
		"#EXT-X-PART:DURATION=0.20000,URI=\"/live/test/1.0.m4s\",INDEPENDENT=YES",
		"#EXT-X-PRELOAD-HINT:TYPE=PART,URI=\"/live/test/1.1.m4s\"",
	}

	for _, c := range checks {
		if !strings.Contains(m3u8, c) {
			t.Errorf("playlist missing %q\nGot:\n%s", c, m3u8)
		}
	}
	if strings.Contains(m3u8, "/live/test/0.0.m4s") || strings.Contains(m3u8, "/live/test/0.1.m4s") {
		t.Fatalf("completed segment parts were advertised alongside the full segment:\n%s", m3u8)
	}
}

func TestLLHLSPlaylistGenerate_TSContainer(t *testing.T) {
	p := NewLLHLSPlaylist(0.2, 6.0, "/live/test", "ts")

	segments := []*LLHLSSegment{
		{MSN: 0, Duration: 6.0, Parts: []*LLHLSPart{
			{Index: 0, Duration: 0.2, Independent: true},
		}},
	}

	m3u8 := p.Generate(segments, nil, 1, false, false)

	if strings.Contains(m3u8, "EXT-X-MAP") {
		t.Error("TS container should not have EXT-X-MAP")
	}
	if !strings.Contains(m3u8, "/live/test/0.ts") {
		t.Error("TS container should advertise the completed .ts segment")
	}
	if strings.Contains(m3u8, "/live/test/0.0.ts") {
		t.Error("TS playlist advertised a completed segment part alongside the full segment")
	}
}

func TestLLHLSPlaylistGenerate_DeltaUpdate(t *testing.T) {
	p := NewLLHLSPlaylist(0.2, 6.0, "/live/test", "fmp4")

	segments := make([]*LLHLSSegment, 4)
	for i := range segments {
		segments[i] = &LLHLSSegment{
			MSN:      i,
			Duration: 6.0,
			Parts:    []*LLHLSPart{{Index: 0, Duration: 0.2, Independent: true}},
		}
	}

	m3u8 := p.Generate(segments, nil, 4, true, false)

	if !strings.Contains(m3u8, "#EXT-X-SKIP:SKIPPED-SEGMENTS=2") {
		t.Errorf("expected EXT-X-SKIP with 2 skipped segments\nGot:\n%s", m3u8)
	}
	if strings.Contains(m3u8, "/live/test/0.m4s") {
		t.Error("delta update should not contain skipped segment 0")
	}
}

func TestLLHLSPlaylistOverwriteDiscontinuitySurvivesFullAndDelta(t *testing.T) {
	p := NewLLHLSPlaylist(0.2, 1.0, "/live/overwrite", "fmp4")
	segments := make([]*LLHLSSegment, 4)
	for i := range segments {
		segments[i] = &LLHLSSegment{
			MSN:      i,
			Duration: 1,
			Parts:    []*LLHLSPart{{Index: 0, Duration: 0.2, Independent: true}},
		}
	}
	segments[2].Discontinuity = true
	segments[2].Parts[0].Discontinuity = true

	full := p.Generate(segments, nil, 4, false, false)
	delta := p.Generate(segments, nil, 4, true, false)
	for name, playlist := range map[string]string{"full": full, "delta": delta} {
		if strings.Count(playlist, "#EXT-X-DISCONTINUITY\n") != 1 ||
			!strings.Contains(playlist, "#EXT-X-DISCONTINUITY\n#EXTINF:1.000,\n/live/overwrite/2.m4s") {
			t.Fatalf("%s playlist lost or duplicated recovered discontinuity:\n%s", name, playlist)
		}
	}

	segments[1].Discontinuity = true
	segments[2].DiscontinuitySequence = 1
	segments[3].DiscontinuitySequence = 1
	delta = p.Generate(segments, nil, 4, true, false)
	if !strings.Contains(delta, "#EXT-X-DISCONTINUITY-SEQUENCE:1\n") {
		t.Fatalf("delta playlist did not preserve skipped discontinuity state:\n%s", delta)
	}
}

func TestLLHLSPlaylistGenerate_EmptySegments(t *testing.T) {
	p := NewLLHLSPlaylist(0.2, 6.0, "/live/test", "fmp4")

	m3u8 := p.Generate(nil, nil, 0, false, false)

	if !strings.Contains(m3u8, "#EXTM3U") {
		t.Error("empty playlist should still have EXTM3U header")
	}
	if !strings.Contains(m3u8, "#EXT-X-PRELOAD-HINT") {
		t.Error("empty playlist should still have PRELOAD-HINT")
	}
}

func TestLLHLSConfiguredSegmentDurationSetsEmptyPlaylistTarget(t *testing.T) {
	stream := newAudioOnlyAACStream(t, "live/llhls-playlist-target")
	cfg, err := configruntime.ParseDocument([]byte("http_stream:\n  llhls:\n    enabled: true\n    segment_duration: 1.2\n"))
	if err != nil {
		t.Fatal(err)
	}
	server := core.NewServer(cfg)
	module := NewModule()
	module.server = server
	mgr := module.getOrCreateLLHLS(stream.Key(), stream)
	t.Cleanup(func() {
		mgr.Stop()
		stream.RingBuffer().Close()
	})

	playlist, err := mgr.GeneratePlaylist(context.Background(), -1, -1, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(playlist, "#EXT-X-TARGETDURATION:2") {
		t.Fatalf("empty LL-HLS playlist ignored configured segment duration:\n%s", playlist)
	}
}

func TestLLHLSManagerVersionsInitSegmentURL(t *testing.T) {
	mgr := NewLLHLSManager("live/versioned", "/live/versioned", 0.2, 1.0, 5, "fmp4")
	mgr.segmenter.callbacks.OnInit([]byte("video and audio configuration"))

	playlist, err := mgr.GeneratePlaylist(context.Background(), -1, -1, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(playlist, `init.mp4?v=`) {
		t.Fatal("LL-HLS playlist init URL is not versioned")
	}
}

func TestLLHLSOverwriteInitVersionChangesOnlyWithInitBytes(t *testing.T) {
	mgr := NewLLHLSManager("live/version-recovery", "/live/version-recovery", 0.2, 1.0, 5, "fmp4")
	mgr.segmenter.callbacks.OnInit([]byte("stable init"))
	mgr.mu.Lock()
	first := mgr.playlist.initVersion
	mgr.mu.Unlock()
	mgr.segmenter.callbacks.OnInit([]byte("stable init"))
	mgr.mu.Lock()
	unchanged := mgr.playlist.initVersion
	mgr.mu.Unlock()
	mgr.segmenter.callbacks.OnInit([]byte("changed init"))
	mgr.mu.Lock()
	changed := mgr.playlist.initVersion
	mgr.mu.Unlock()
	if first == "" || unchanged != first || changed == first {
		t.Fatalf("LL-HLS init versions first/unchanged/changed = %q/%q/%q", first, unchanged, changed)
	}
}

func TestLLHLSManagerRetainsLatestCompletedPartIdentityOnBlockingReload(t *testing.T) {
	mgr := NewLLHLSManager("live/reload", "/live/reload", 0.2, 1.0, 5, "fmp4")
	part := &LLHLSPart{Index: 0, Duration: 0.2, Independent: true, Data: []byte("part")}
	mgr.mu.Lock()
	mgr.segments = []*LLHLSSegment{{MSN: 0, Duration: 0.2, Parts: []*LLHLSPart{part}}}
	mgr.currentMSN = 1
	mgr.mu.Unlock()

	initial, err := mgr.GeneratePlaylist(context.Background(), -1, -1, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(initial, "/live/reload/0.0.m4s") {
		t.Fatalf("initial playlist advertised completed parts alongside the full segment:\n%s", initial)
	}

	reload, err := mgr.GeneratePlaylist(context.Background(), 0, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reload, `#EXT-X-PART:DURATION=0.20000,URI="/live/reload/0.0.m4s",INDEPENDENT=YES`) {
		t.Fatalf("blocking reload omitted the completed part identity needed to avoid reloading the full segment:\n%s", reload)
	}
}

func TestLLHLSPlaylistDiscontinuitySequenceStaysCumulative(t *testing.T) {
	p := NewLLHLSPlaylist(0.2, 1.0, "/live/test", "ts")
	segments := []*LLHLSSegment{
		{MSN: 10, Duration: 1, DiscontinuitySequence: 2},
		{MSN: 11, Duration: 1, DiscontinuitySequence: 2},
		{MSN: 12, Duration: 1, DiscontinuitySequence: 3, Discontinuity: true},
	}
	out := p.Generate(segments, nil, 13, false, false)
	if !strings.Contains(out, "#EXT-X-DISCONTINUITY-SEQUENCE:2\n") {
		t.Fatalf("playlist lost the cumulative discontinuity sequence:\n%s", out)
	}
}

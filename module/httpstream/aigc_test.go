package httpstream

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/im-pingo/liveforge/pkg/muxer/fmp4"
)

func TestHLSPlaylistEmitsProgramDateTimeAndAIGCDateRange(t *testing.T) {
	anchor := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	mgr := NewHLSManager("live/test", "/live/test", 6.0, 3)
	mgr.mu.Lock()
	mgr.segments = []*HLSSegment{
		{SeqNum: 0, Duration: 5.5, ProgramTime: anchor, Data: []byte("seg0")},
		{SeqNum: 1, Duration: 6.1, ProgramTime: anchor.Add(5500 * time.Millisecond), Data: []byte("seg1")},
	}
	mgr.nextSeqNum = 2
	mgr.mu.Unlock()

	// No AIGC state: playlist has PDT but no DATERANGE.
	playlist := mgr.GenerateM3U8()
	if !strings.Contains(playlist, "#EXT-X-PROGRAM-DATE-TIME:2026-12-23T12:00:00.000Z\n") {
		t.Fatalf("missing program date time:\n%s", playlist)
	}
	if !strings.Contains(playlist, "#EXT-X-PROGRAM-DATE-TIME:2026-12-23T12:00:05.500Z\n") {
		t.Fatalf("missing second program date time:\n%s", playlist)
	}
	if strings.Contains(playlist, "#EXT-X-DATERANGE") {
		t.Fatalf("unexpected DATERANGE without AIGC state:\n%s", playlist)
	}

	state := &core.AIGCState{
		Declared:   &core.AIGCMetadata{Label: "AI生成", Generator: "model-x", Provider: "acme", ContentID: "c-1"},
		DeclaredBy: core.AIGCDeclaredByAPI,
		DeclaredAt: anchor,
		Inbound:    &core.AIGCMetadata{Label: `AI "inbound"`, Generator: "vendor"},
		InboundAt:  anchor.Add(time.Second),
	}
	mgr.SetAIGCStateSource(func() *core.AIGCState { return state })
	playlist = mgr.GenerateM3U8()
	for _, want := range []string{
		`#EXT-X-DATERANGE:ID="liveforge-aigc-declared-1798027200000",CLASS="com.liveforge.aigc",START-DATE="2026-12-23T12:00:00.000Z",X-LIVEFORGE-AIGC-SOURCE="declared",X-LIVEFORGE-AIGC-LABEL="AI生成",X-LIVEFORGE-AIGC-GENERATOR="model-x",X-LIVEFORGE-AIGC-PROVIDER="acme",X-LIVEFORGE-AIGC-CONTENT-ID="c-1",X-LIVEFORGE-AIGC-DECLARED-BY="api"`,
		`#EXT-X-DATERANGE:ID="liveforge-aigc-inbound-1798027201000",CLASS="com.liveforge.aigc",START-DATE="2026-12-23T12:00:01.000Z",X-LIVEFORGE-AIGC-SOURCE="inbound",X-LIVEFORGE-AIGC-LABEL="AI inbound"`,
	} {
		if !strings.Contains(playlist, want) {
			t.Fatalf("playlist missing %q:\n%s", want, playlist)
		}
	}
	// DATERANGE must appear after MEDIA-SEQUENCE and before the first EXTINF.
	seqIdx := strings.Index(playlist, "#EXT-X-MEDIA-SEQUENCE")
	dateIdx := strings.Index(playlist, "#EXT-X-DATERANGE")
	infIdx := strings.Index(playlist, "#EXTINF")
	if !(seqIdx >= 0 && dateIdx > seqIdx && dateIdx < infIdx) {
		t.Fatalf("DATERANGE ordering wrong:\n%s", playlist)
	}
}

func TestBuildHLSMasterPlaylistAIGCSessionData(t *testing.T) {
	state := &core.AIGCState{
		Declared:   &core.AIGCMetadata{Label: "AI生成", Generator: "model-x", Provider: "acme", ContentID: "c-1"},
		DeclaredBy: core.AIGCDeclaredByAPI,
	}
	master := buildHLSMasterPlaylist(hlsMasterOptions{StreamKey: "live/stream", BandwidthKbps: 2500, AIGC: state})
	for _, want := range []string{
		`#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.label",VALUE="AI生成"`,
		`#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.source",VALUE="declared"`,
		`#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.generator",VALUE="model-x"`,
		`#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.provider",VALUE="acme"`,
		`#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.content-id",VALUE="c-1"`,
	} {
		if !strings.Contains(master, want) {
			t.Fatalf("master missing %q:\n%s", want, master)
		}
	}
	if strings.Contains(buildHLSMasterPlaylist(hlsMasterOptions{StreamKey: "live/stream", BandwidthKbps: 2500}), "SESSION-DATA") {
		t.Fatal("master without AIGC state carries SESSION-DATA")
	}

	inboundOnly := &core.AIGCState{Inbound: &core.AIGCMetadata{Label: "publisher label"}}
	master = buildHLSMasterPlaylist(hlsMasterOptions{StreamKey: "live/stream", BandwidthKbps: 2500, AIGC: inboundOnly})
	if !strings.Contains(master, `#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.source",VALUE="inbound"`) {
		t.Fatalf("inbound-only master missing source:\n%s", master)
	}
}

func TestSanitizeHLSQuoted(t *testing.T) {
	got := sanitizeHLSQuoted("  a\"b\\c\r\nd\x00e  ")
	if got != "abcde" {
		t.Fatalf("sanitized = %q, want abcde", got)
	}
	long := sanitizeHLSQuoted(strings.Repeat("x", 400))
	if len(long) != 256 {
		t.Fatalf("long value length = %d, want 256", len(long))
	}
}

func TestTimedEventsBetweenIncludesAIGCEmsg(t *testing.T) {
	module := newMetadataTestModule(t, config.HLSMetadataConfig{Enabled: true, MaxEvents: 16, MaxEventBytes: 1024, MaxEventsPerRequest: 4})
	stream, _ := module.server.StreamHub().Find("live/test")
	stream.SetAIGC(&core.AIGCMetadata{Label: "AI生成", Generator: "model-x"}, core.AIGCDeclaredByAPI, time.Second)
	if !stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 1000, 1000, []byte{0, 0, 0, 2, 0x65, 0x88})) {
		t.Fatal("keyframe rejected")
	}

	if events := module.timedEventsBetween("live/test", 0, 500); len(events) != 0 {
		t.Fatalf("events outside injected window = %+v", events)
	}
	events := module.timedEventsBetween("live/test", 500, 1500)
	var found *fmp4.Emsg
	for i := range events {
		if events[i].SchemeIDURI == aigcEmsgScheme {
			found = &events[i]
		}
	}
	if found == nil {
		t.Fatalf("missing AIGC emsg in %+v", events)
	}
	if found.Value != "AI生成" || found.TimeMS != 1000 || found.ID == 0 {
		t.Fatalf("AIGC emsg = %+v", *found)
	}
	var payload aigcEmsgPayload
	if err := json.Unmarshal(found.Data, &payload); err != nil {
		t.Fatalf("emsg data: %v", err)
	}
	if payload.Version != 1 || payload.Label != "AI生成" || payload.Generator != "model-x" || payload.Source != "declared" {
		t.Fatalf("emsg payload = %+v", payload)
	}
}

func TestAIGCBurnInCue(t *testing.T) {
	module := newMetadataTestModule(t, config.HLSMetadataConfig{Enabled: true, MaxEvents: 16, MaxEventBytes: 1024, MaxEventsPerRequest: 4})
	stream, _ := module.server.StreamHub().Find("live/test")
	if _, ok := module.aigcBurnInCue("live/test", 0, 6000); ok {
		t.Fatal("unexpected burn-in cue without AIGC state")
	}
	stream.SetAIGC(&core.AIGCMetadata{Label: "AI生成", Provider: "acme", Generator: "model-x", ContentID: "c-1"}, core.AIGCDeclaredByAPI, time.Second)
	cue, ok := module.aigcBurnInCue("live/test", 0, 6000)
	if !ok {
		t.Fatal("missing burn-in cue for declared AIGC stream")
	}
	if cue.StartMS != 0 || cue.EndMS != 6000 || cue.Text != `{\an7}AI生成 | acme / model-x / c-1` {
		t.Fatalf("burn-in cue = %+v", cue)
	}
	stream.SetAIGC(&core.AIGCMetadata{}, core.AIGCDeclaredByAPI, time.Second)
	cue, ok = module.aigcBurnInCue("live/test", 0, 6000)
	if !ok || cue.Text != `{\an7}AIGC` {
		t.Fatalf("default label burn-in cue = %+v ok=%v", cue, ok)
	}
}

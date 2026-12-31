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
		`#EXT-X-DATERANGE:ID="liveforge-aigc-declared-1798027200000",CLASS="com.liveforge.aigc",START-DATE="2026-12-23T12:00:00.000Z",X-LIVEFORGE-AIGC-FORMAT="liveforge",X-LIVEFORGE-AIGC-SOURCE="declared",X-LIVEFORGE-AIGC-LABEL="AI生成",X-LIVEFORGE-AIGC-GENERATOR="model-x",X-LIVEFORGE-AIGC-PROVIDER="acme",X-LIVEFORGE-AIGC-CONTENT-ID="c-1",X-LIVEFORGE-AIGC-DECLARED-BY="api"`,
		`#EXT-X-DATERANGE:ID="liveforge-aigc-inbound-1798027201000",CLASS="com.liveforge.aigc",START-DATE="2026-12-23T12:00:01.000Z",X-LIVEFORGE-AIGC-FORMAT="liveforge",X-LIVEFORGE-AIGC-SOURCE="inbound",X-LIVEFORGE-AIGC-LABEL="AI inbound"`,
	} {
		if !strings.Contains(playlist, want) {
			t.Fatalf("playlist missing %q:\n%s", want, playlist)
		}
	}
	// DATERANGE must appear after MEDIA-SEQUENCE and before the first EXTINF.
	seqIdx := strings.Index(playlist, "#EXT-X-MEDIA-SEQUENCE")
	dateIdx := strings.Index(playlist, "#EXT-X-DATERANGE")
	infIdx := strings.Index(playlist, "#EXTINF")
	if seqIdx < 0 || dateIdx <= seqIdx || dateIdx >= infIdx {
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
		`#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.format",VALUE="liveforge"`,
		`#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.content-id",VALUE="c-1"`,
	} {
		if !strings.Contains(master, want) {
			t.Fatalf("master missing %q:\n%s", want, master)
		}
	}
	if strings.Contains(master, "com.liveforge.aigc.gb45438") {
		t.Fatalf("liveforge master carries gb45438 session data:\n%s", master)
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

func TestHLSDateRangesGB45438AndDisclosure(t *testing.T) {
	anchor := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	state := &core.AIGCState{
		Declared: &core.AIGCMetadata{
			Label:      "AI生成",
			Generator:  "model-x",
			Provider:   "acme",
			ContentID:  "c-1",
			Template:   "eu-ai-act-art50",
			Disclosure: "This content has been artificially generated or manipulated.",
			GB45438: core.AIGCGB45438Override{
				Label:             "AI合成",
				ContentProducer:   "Acme Studio",
				ProduceID:         "p-9",
				ReservedCode1:     "r1",
				ContentPropagator: "Acme Live",
				PropagateID:       "live-7",
				ReservedCode2:     "r2",
			},
		},
		DeclaredBy: core.AIGCDeclaredByAPI,
		DeclaredAt: anchor,
		Format:     core.AIGCFormatGB45438,
		Inbound: &core.AIGCMetadata{
			Label:     "上游声明",
			Provider:  "Vendor",
			ContentID: "p-1",
			GB45438: core.AIGCGB45438Override{
				Label:             "上游声明",
				ContentProducer:   "Vendor",
				ProduceID:         "p-1",
				ContentPropagator: "Platform",
				PropagateID:       "pp-2",
			},
		},
		InboundAt:     anchor.Add(time.Second),
		InboundFormat: core.AIGCFormatGB45438,
	}
	out := formatAIGCDateRanges(state)
	for _, want := range []string{
		`START-DATE="2026-12-23T12:00:00.000Z",X-LIVEFORGE-AIGC-FORMAT="gb45438",X-LIVEFORGE-AIGC-SOURCE="declared",X-LIVEFORGE-AIGC-LABEL="AI合成"`,
		`X-LIVEFORGE-AIGC-GENERATOR="model-x",X-LIVEFORGE-AIGC-PROVIDER="acme",X-LIVEFORGE-AIGC-CONTENT-ID="c-1"`,
		`X-LIVEFORGE-AIGC-TEMPLATE="eu-ai-act-art50"`,
		`X-LIVEFORGE-AIGC-DISCLOSURE="This content has been artificially generated or manipulated."`,
		`X-LIVEFORGE-AIGC-DECLARED-BY="api",X-LIVEFORGE-AIGC-CONTENT-PRODUCER="Acme Studio",X-LIVEFORGE-AIGC-PRODUCE-ID="p-9",X-LIVEFORGE-AIGC-RESERVED-CODE-1="r1",X-LIVEFORGE-AIGC-CONTENT-PROPAGATOR="Acme Live",X-LIVEFORGE-AIGC-PROPAGATE-ID="live-7",X-LIVEFORGE-AIGC-RESERVED-CODE-2="r2"`,
		`START-DATE="2026-12-23T12:00:01.000Z",X-LIVEFORGE-AIGC-FORMAT="gb45438",X-LIVEFORGE-AIGC-SOURCE="inbound",X-LIVEFORGE-AIGC-LABEL="上游声明"`,
		`X-LIVEFORGE-AIGC-PROVIDER="Vendor",X-LIVEFORGE-AIGC-CONTENT-ID="p-1",X-LIVEFORGE-AIGC-CONTENT-PRODUCER="Vendor",X-LIVEFORGE-AIGC-PRODUCE-ID="p-1",X-LIVEFORGE-AIGC-RESERVED-CODE-1="",X-LIVEFORGE-AIGC-CONTENT-PROPAGATOR="Platform",X-LIVEFORGE-AIGC-PROPAGATE-ID="pp-2",X-LIVEFORGE-AIGC-RESERVED-CODE-2=""`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("date ranges missing %q:\n%s", want, out)
		}
	}
}

func TestBuildHLSMasterPlaylistAIGCSessionDataGB45438(t *testing.T) {
	state := &core.AIGCState{
		Declared: &core.AIGCMetadata{
			Label:      "AI生成",
			Provider:   "acme",
			ContentID:  "c-1",
			Template:   "eu-ai-act-art50",
			Disclosure: "This content has been artificially generated or manipulated.",
			GB45438: core.AIGCGB45438Override{
				Label:             "AI合成",
				ContentProducer:   "Acme Studio",
				ProduceID:         "p-9",
				ReservedCode1:     "r1",
				ContentPropagator: "Acme Live",
				PropagateID:       "live-7",
				ReservedCode2:     "r2",
			},
		},
		DeclaredBy: core.AIGCDeclaredByAPI,
		Format:     core.AIGCFormatGB45438,
	}
	master := buildHLSMasterPlaylist(hlsMasterOptions{StreamKey: "live/stream", BandwidthKbps: 2500, AIGC: state})
	for _, want := range []string{
		`#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.label",VALUE="AI合成"`,
		`#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.source",VALUE="declared"`,
		`#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.format",VALUE="gb45438"`,
		`#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.template",VALUE="eu-ai-act-art50"`,
		`#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.disclosure",VALUE="This content has been artificially generated or manipulated."`,
		`#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.gb45438.Label",VALUE="AI合成"`,
		`#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.gb45438.ContentProducer",VALUE="Acme Studio"`,
		`#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.gb45438.ProduceID",VALUE="p-9"`,
		`#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.gb45438.ReservedCode1",VALUE="r1"`,
		`#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.gb45438.ContentPropagator",VALUE="Acme Live"`,
		`#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.gb45438.PropagateID",VALUE="live-7"`,
		`#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.gb45438.ReservedCode2",VALUE="r2"`,
	} {
		if !strings.Contains(master, want) {
			t.Fatalf("master missing %q:\n%s", want, master)
		}
	}

	inbound := &core.AIGCState{
		Inbound: &core.AIGCMetadata{
			Label:   "上游声明",
			GB45438: core.AIGCGB45438Override{Label: "上游声明", ContentProducer: "Vendor", ProduceID: "p-1"},
		},
		InboundFormat: core.AIGCFormatGB45438,
	}
	master = buildHLSMasterPlaylist(hlsMasterOptions{StreamKey: "live/stream", BandwidthKbps: 2500, AIGC: inbound})
	for _, want := range []string{
		`#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.source",VALUE="inbound"`,
		`#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.format",VALUE="gb45438"`,
		`#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.gb45438.ContentProducer",VALUE="Vendor"`,
		`#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.gb45438.ProduceID",VALUE="p-1"`,
	} {
		if !strings.Contains(master, want) {
			t.Fatalf("inbound master missing %q:\n%s", want, master)
		}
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
	stream.SetAIGC(&core.AIGCMetadata{
		Label: "AI生成", Generator: "model-x",
		Template: "eu-ai-act-art50", Disclosure: "This content has been artificially generated or manipulated.",
	}, core.AIGCDeclaredByAPI, time.Second)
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
	if payload.Template != "eu-ai-act-art50" || payload.Disclosure != "This content has been artificially generated or manipulated." {
		t.Fatalf("emsg payload missing template/disclosure = %+v", payload)
	}
}

func TestTimedEventsBetweenGB45438Emsg(t *testing.T) {
	module := newMetadataTestModule(t, config.HLSMetadataConfig{Enabled: true, MaxEvents: 16, MaxEventBytes: 1024, MaxEventsPerRequest: 4})
	stream, _ := module.server.StreamHub().Find("live/test")
	stream.SetAIGCWithFormat(&core.AIGCMetadata{
		Label: "AI生成", Provider: "acme", ContentID: "c-1",
		GB45438: core.AIGCGB45438Override{
			Label: "AI合成", ContentProducer: "Acme Studio", ContentPropagator: "Acme Live", PropagateID: "live-7",
		},
	}, core.AIGCDeclaredByAPI, time.Second, core.AIGCFormatGB45438)
	if !stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 1000, 1000, []byte{0, 0, 0, 2, 0x65, 0x88})) {
		t.Fatal("keyframe rejected")
	}
	events := module.timedEventsBetween("live/test", 500, 1500)
	var found *fmp4.Emsg
	for i := range events {
		switch events[i].SchemeIDURI {
		case aigcEmsgSchemeGB45438:
			found = &events[i]
		case aigcEmsgScheme:
			t.Fatalf("gb45438 stream emitted liveforge emsg: %+v", events[i])
		}
	}
	if found == nil {
		t.Fatalf("missing GB45438 emsg in %+v", events)
	}
	if found.Value != "AI合成" || found.TimeMS != 1000 || found.ID == 0 {
		t.Fatalf("GB45438 emsg = %+v", *found)
	}
	var doc struct {
		AIGC map[string]string `json:"AIGC"`
	}
	if err := json.Unmarshal(found.Data, &doc); err != nil {
		t.Fatalf("emsg data: %v (%s)", err, found.Data)
	}
	want := map[string]string{
		"Label":             "AI合成",
		"ContentProducer":   "Acme Studio",
		"ProduceID":         "c-1",
		"ReservedCode1":     "",
		"ContentPropagator": "Acme Live",
		"PropagateID":       "live-7",
		"ReservedCode2":     "",
	}
	if len(doc.AIGC) != 7 {
		t.Fatalf("GB45438 emsg fields = %v", doc.AIGC)
	}
	for key, value := range want {
		if got, ok := doc.AIGC[key]; !ok || got != value {
			t.Fatalf("emsg AIGC[%s] = %q (present %v), want %q (fields %v)", key, got, ok, value, doc.AIGC)
		}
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

func TestAIGCBurnInCueDisclosureAndGB45438(t *testing.T) {
	module := newMetadataTestModule(t, config.HLSMetadataConfig{Enabled: true, MaxEvents: 16, MaxEventBytes: 1024, MaxEventsPerRequest: 4})
	stream, _ := module.server.StreamHub().Find("live/test")
	stream.SetAIGC(&core.AIGCMetadata{
		Label: "AI-generated", Provider: "acme", Generator: "model-x", ContentID: "c-1",
		Disclosure: "This content has been artificially generated or manipulated.",
	}, core.AIGCDeclaredByAPI, time.Second)
	cue, ok := module.aigcBurnInCue("live/test", 0, 6000)
	wantText := "{\\an7}AI-generated | acme / model-x / c-1\nThis content has been artificially generated or manipulated."
	if !ok || cue.Text != wantText {
		t.Fatalf("burn-in cue = %+v ok=%v, want text %q", cue, ok, wantText)
	}
	if srt := string(buildSRT([]SubtitleCue{cue})); !strings.Contains(srt, wantText) {
		t.Fatalf("SRT lost disclosure line:\n%s", srt)
	}

	stream.SetAIGCWithFormat(&core.AIGCMetadata{
		Label:   "raw",
		GB45438: core.AIGCGB45438Override{Label: "AI合成", ContentProducer: "Acme Studio", ProduceID: "p-9"},
	}, core.AIGCDeclaredByAPI, time.Second, core.AIGCFormatGB45438)
	cue, ok = module.aigcBurnInCue("live/test", 0, 6000)
	if !ok || cue.Text != `{\an7}AI合成 | Acme Studio / p-9` {
		t.Fatalf("gb45438 burn-in cue = %+v ok=%v", cue, ok)
	}
}

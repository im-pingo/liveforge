package httpstream

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

func TestParseSubtitlePath(t *testing.T) {
	tests := []struct {
		path   string
		app    string
		key    string
		action string
		seq    int
		ok     bool
	}{
		{"/live/stream/master.m3u8", "live", "stream", "master", 0, true},
		{"/live/a/b/master.m3u8", "live", "a/b", "master", 0, true},
		{"/stream/master.m3u8", "", "stream", "master", 0, true},
		{"/live/stream/subtitles.m3u8", "live", "stream", "playlist", 0, true},
		{"/live/a/b/subtitles.m3u8", "live", "a/b", "playlist", 0, true},
		{"/live/stream/subtitles/12.vtt", "live", "stream", "segment", 12, true},
		{"/live/a/b/subtitles/0.vtt", "live", "a/b", "segment", 0, true},
		{"/live/stream/burned.m3u8", "live", "stream", "burned_playlist", 0, true},
		{"/live/a/b/burned.m3u8", "live", "a/b", "burned_playlist", 0, true},
		{"/live/stream/burned/7.ts", "live", "stream", "burned_segment", 7, true},
		{"/live/a/b/burned/0.ts", "live", "a/b", "burned_segment", 0, true},
		{"/live/stream/burned/x.ts", "", "", "", 0, false},
		{"/live/stream/burned/7.tsx", "", "", "", 0, false},
		{"/live/stream/subtitles/abc.vtt", "", "", "", 0, false},
		{"/live/stream/subtitles/12.txt", "", "", "", 0, false},
		{"/live/stream/master.m3u8x", "", "", "", 0, false},
		{"/live/stream", "", "", "", 0, false},
		{"/", "", "", "", 0, false},
	}
	for _, tc := range tests {
		route, ok := parseSubtitlePath(tc.path)
		if ok != tc.ok || route.App != tc.app || route.Key != tc.key || route.Action != tc.action || route.Seq != tc.seq {
			t.Errorf("parseSubtitlePath(%q) = (%+v, %v), want (%q, %q, %q, %d, %v)",
				tc.path, route, ok, tc.app, tc.key, tc.action, tc.seq, tc.ok)
		}
	}
}

func TestBuildHLSMasterPlaylist(t *testing.T) {
	withSubs := buildHLSMasterPlaylist(hlsMasterOptions{StreamKey: "live/stream", BandwidthKbps: 2500, Subtitles: true})
	for _, want := range []string{
		"#EXTM3U",
		`#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="subs"`,
		`SUBTITLES="subs"`,
		"BANDWIDTH=2500000",
		"../stream.m3u8",
	} {
		if !strings.Contains(withSubs, want) {
			t.Fatalf("master playlist missing %q:\n%s", want, withSubs)
		}
	}
	withoutSubs := buildHLSMasterPlaylist(hlsMasterOptions{StreamKey: "live/a/b"})
	if strings.Contains(withoutSubs, "EXT-X-MEDIA") || strings.Contains(withoutSubs, "SUBTITLES") {
		t.Fatalf("master without subtitles still advertises a rendition:\n%s", withoutSubs)
	}
	if !strings.Contains(withoutSubs, "../b.m3u8") {
		t.Fatalf("nested key variant URI is wrong:\n%s", withoutSubs)
	}
	if !strings.Contains(withoutSubs, "BANDWIDTH=1") {
		t.Fatalf("zero bandwidth was not normalized:\n%s", withoutSubs)
	}
	if strings.Contains(withoutSubs, "burned.m3u8") {
		t.Fatalf("master without burn-in advertises the burned variant:\n%s", withoutSubs)
	}
	withBurn := buildHLSMasterPlaylist(hlsMasterOptions{StreamKey: "live/stream", BandwidthKbps: 2500, Subtitles: true, Burned: true})
	for _, want := range []string{
		"#EXT-X-STREAM-INF:BANDWIDTH=2500000\nburned.m3u8",
		"#EXT-X-STREAM-INF:BANDWIDTH=2500000,SUBTITLES=\"subs\"",
	} {
		if !strings.Contains(withBurn, want) {
			t.Fatalf("master with burn-in missing %q:\n%s", want, withBurn)
		}
	}
}

func TestBuildSubtitleMediaPlaylist(t *testing.T) {
	segments := []subtitleSegment{
		{SeqNum: 5, Duration: 2.0, StartMS: 10000, EndMS: 12000},
		{SeqNum: 6, Duration: 1.5, StartMS: 12000, EndMS: 13500, Discontinuity: true},
	}
	playlist := buildSubtitleMediaPlaylist(segments, "und")
	for _, want := range []string{
		"#EXTM3U",
		"#EXT-X-TARGETDURATION:2",
		"#EXT-X-MEDIA-SEQUENCE:5",
		"#EXTINF:2.000,\nsubtitles/5.vtt",
		"#EXT-X-DISCONTINUITY",
		"#EXTINF:1.500,\nsubtitles/6.vtt",
	} {
		if !strings.Contains(playlist, want) {
			t.Fatalf("subtitle playlist missing %q:\n%s", want, playlist)
		}
	}
}

func TestBuildWebVTTClipsAndEscapes(t *testing.T) {
	cues := []SubtitleCue{
		{StartMS: 1000, EndMS: 3000, Text: "a & <b>"},
		{StartMS: 5000, EndMS: 6000, Text: "outside"},
	}
	body := string(buildWebVTT(cues, 2000, 4000))
	want := "WEBVTT\n\n00:00:00.000 --> 00:00:01.000\na &amp; &lt;b&gt;\n\n"
	if body != want {
		t.Fatalf("WebVTT = %q, want %q", body, want)
	}
	if got := string(buildWebVTT(nil, 0, 1000)); got != "WEBVTT\n\n" {
		t.Fatalf("empty WebVTT = %q", got)
	}
}

func TestFormatVTTTimestamp(t *testing.T) {
	cases := map[int64]string{
		0:         "00:00:00.000",
		1234:      "00:00:01.234",
		61001:     "00:01:01.001",
		3_600_001: "01:00:00.001",
	}
	for input, want := range cases {
		if got := formatVTTTimestamp(input); got != want {
			t.Errorf("formatVTTTimestamp(%d) = %q, want %q", input, got, want)
		}
	}
}

func TestValidateSubtitleCues(t *testing.T) {
	cfg := config.HLSSubtitleConfig{Enabled: true, MaxCues: 8, MaxTextBytes: 32, MaxCuesPerRequest: 4}
	valid, err := validateSubtitleCues([]SubtitleCue{
		{StartMS: 2000, EndMS: 3000, Text: "  second\r\nline  "},
		{StartMS: 1000, EndMS: 1500, Text: "first\x00"},
		{StartMS: 3000, EndMS: 3500, Text: "a\n\nb"},
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(valid) != 3 || valid[0].Text != "first" || valid[1].Text != "second\nline" || valid[2].Text != "a\nb" {
		t.Fatalf("normalized cues = %+v", valid)
	}

	tests := []struct {
		name string
		cues []SubtitleCue
		want string
	}{
		{"empty", nil, "cues must not be empty"},
		{"too many", []SubtitleCue{{}, {}, {}, {}, {}}, "at most 4"},
		{"negative start", []SubtitleCue{{StartMS: -1, EndMS: 1, Text: "x"}}, "start_ms"},
		{"empty span", []SubtitleCue{{StartMS: 1, EndMS: 1, Text: "x"}}, "end_ms"},
		{"too long", []SubtitleCue{{StartMS: 0, EndMS: maxSubtitleCueDuration.Milliseconds() + 1, Text: "x"}}, "span"},
		{"blank text", []SubtitleCue{{StartMS: 0, EndMS: 1, Text: " \n\t"}}, "blank"},
		{"long text", []SubtitleCue{{StartMS: 0, EndMS: 1, Text: strings.Repeat("x", 33)}}, "32 bytes"},
		{"invalid utf8", []SubtitleCue{{StartMS: 0, EndMS: 1, Text: string([]byte{0xFF, 0xFE})}}, "UTF-8"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := validateSubtitleCues(tc.cues, cfg); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestSubtitleRegistryBounds(t *testing.T) {
	registry := newSubtitleRegistry()
	total := registry.add("live/test", []SubtitleCue{
		{StartMS: 3000, EndMS: 4000, Text: "third"},
		{StartMS: 1000, EndMS: 2000, Text: "first"},
		{StartMS: 2000, EndMS: 3000, Text: "second"},
	}, 2)
	if total != 2 {
		t.Fatalf("total = %d, want 2", total)
	}
	cues := registry.snapshotLanguage("live/test", subtitleLanguageUnd)
	if len(cues) != 2 || cues[0].Text != "second" || cues[1].Text != "third" {
		t.Fatalf("retained cues = %+v", cues)
	}
	registry.clear("live/test")
	if got := registry.snapshotLanguage("live/test", subtitleLanguageUnd); got != nil {
		t.Fatalf("cues after clear = %+v", got)
	}
}

func newSubtitleTestModule(t *testing.T, cfg config.HLSSubtitleConfig) *Module {
	t.Helper()
	serverCfg := &config.Config{}
	serverCfg.HTTP.Subtitles = cfg
	server := core.NewServer(serverCfg)
	stream, err := server.StreamHub().GetOrCreate("live/test")
	if err != nil {
		t.Fatal(err)
	}
	publisher := &mediaPublisher{info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264}}
	if err := stream.SetPublisher(publisher); err != nil {
		t.Fatal(err)
	}
	module := NewModule()
	module.server = server
	_ = stream
	return module
}

func TestSubtitleIngestListAndClear(t *testing.T) {
	module := newSubtitleTestModule(t, config.HLSSubtitleConfig{
		Enabled: true, MaxCues: 8, MaxTextBytes: 64, MaxCuesPerRequest: 2,
	})

	post := func(body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/subtitles/live/test", strings.NewReader(body))
		request.SetPathValue("stream_key", "live/test")
		recorder := httptest.NewRecorder()
		module.handleSubtitleIngest(recorder, request)
		return recorder
	}
	recorder := post(`{"cues":[{"start_ms":1000,"end_ms":2500,"text":"hello & <world>"}]}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("ingest status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var response struct {
		Accepted int `json:"accepted"`
		Total    int `json:"total"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Accepted != 1 || response.Total != 1 {
		t.Fatalf("ingest response = %+v", response)
	}
	if bad := post(`{"cues":[{"start_ms":10,"end_ms":5,"text":"bad"}]}`); bad.Code != http.StatusBadRequest {
		t.Fatalf("invalid cue status = %d", bad.Code)
	}

	listRequest := httptest.NewRequest(http.MethodGet, "/api/v1/subtitles/live/test", nil)
	listRequest.SetPathValue("stream_key", "live/test")
	listRecorder := httptest.NewRecorder()
	module.handleSubtitleList(listRecorder, listRequest)
	if listRecorder.Code != http.StatusOK {
		t.Fatalf("list status = %d", listRecorder.Code)
	}
	var listed struct {
		StreamKey string        `json:"stream_key"`
		Cues      []SubtitleCue `json:"cues"`
	}
	if err := json.Unmarshal(listRecorder.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if listed.StreamKey != "live/test" || len(listed.Cues) != 1 || listed.Cues[0].Text != "hello & <world>" {
		t.Fatalf("listed cues = %+v", listed)
	}

	clearRequest := httptest.NewRequest(http.MethodDelete, "/api/v1/subtitles/live/test", nil)
	clearRequest.SetPathValue("stream_key", "live/test")
	clearRecorder := httptest.NewRecorder()
	module.handleSubtitleClear(clearRecorder, clearRequest)
	if clearRecorder.Code != http.StatusOK {
		t.Fatalf("clear status = %d", clearRecorder.Code)
	}
	if cues := module.subtitles.snapshotLanguage("live/test", subtitleLanguageUnd); cues != nil {
		t.Fatalf("cues after clear = %+v", cues)
	}
}

func TestSubtitleIngestDisabled(t *testing.T) {
	module := newSubtitleTestModule(t, config.HLSSubtitleConfig{})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/subtitles/live/test",
		strings.NewReader(`{"cues":[{"start_ms":0,"end_ms":1,"text":"x"}]}`))
	request.SetPathValue("stream_key", "live/test")
	recorder := httptest.NewRecorder()
	module.handleSubtitleIngest(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", recorder.Code)
	}
}

func TestSubtitleIngestUnknownStream(t *testing.T) {
	module := newSubtitleTestModule(t, config.HLSSubtitleConfig{
		Enabled: true, MaxCues: 8, MaxTextBytes: 64, MaxCuesPerRequest: 2,
	})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/subtitles/live/missing",
		strings.NewReader(`{"cues":[{"start_ms":0,"end_ms":1,"text":"x"}]}`))
	request.SetPathValue("stream_key", "live/missing")
	recorder := httptest.NewRecorder()
	module.handleSubtitleIngest(recorder, request)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", recorder.Code)
	}
}

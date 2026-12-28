package httpstream

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

func TestNormalizeSubtitleLanguage(t *testing.T) {
	tests := []struct {
		raw  string
		want string
		ok   bool
	}{
		{"", "und", true},
		{"  ", "und", true},
		{"und", "und", true},
		{"ja", "ja", true},
		{"JA", "ja", true},
		{"en-us", "en-US", true},
		{"zh-hans", "zh-Hans", true},
		{"zh-hans-cn", "zh-Hans-CN", true},
		{"zh-Hant-TW", "zh-Hant-TW", true},
		{"es-419", "es-419", true},
		{" pt-br ", "pt-BR", true},
		{"x", "", false},
		{"toolonglanguage", "", false},
		{"ja_JP", "", false},
		{"ja/JP", "", false},
		{"ja JP", "", false},
		{"ja-", "", false},
		{"-ja", "", false},
		{"ja--JP", "", false},
		{"ja-abcdefghi", "", false},
		{strings.Repeat("a", 40), "", false},
		{"中文", "", false},
	}
	for _, tc := range tests {
		got, err := normalizeSubtitleLanguage(tc.raw)
		if (err == nil) != tc.ok || got != tc.want {
			t.Errorf("normalizeSubtitleLanguage(%q) = (%q, %v), want (%q, ok=%v)", tc.raw, got, err, tc.want, tc.ok)
		}
	}
}

func TestSubtitleRegistryLanguages(t *testing.T) {
	registry := newSubtitleRegistry()
	if _, err := registry.addLanguage("live/test", "ja", []SubtitleCue{{StartMS: 2000, EndMS: 3000, Text: "こんにちは"}}, 8, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.addLanguage("live/test", "en", []SubtitleCue{{StartMS: 1000, EndMS: 1500, Text: "hello"}}, 8, 2); err != nil {
		t.Fatal(err)
	}
	if got := registry.languages("live/test"); len(got) != 2 || got[0] != "en" || got[1] != "ja" {
		t.Fatalf("languages = %v, want [en ja]", got)
	}
	if got := registry.defaultLanguage("live/test"); got != "en" {
		t.Fatalf("default language = %q, want en", got)
	}
	if _, err := registry.addLanguage("live/test", "fr", []SubtitleCue{{StartMS: 0, EndMS: 1, Text: "bonjour"}}, 8, 2); !errors.Is(err, errSubtitleLanguageLimit) {
		t.Fatalf("third language error = %v, want errSubtitleLanguageLimit", err)
	}
	if got := registry.languages("live/test"); len(got) != 2 {
		t.Fatalf("languages after limit = %v", got)
	}
	// Adding to an existing language keeps working at the limit.
	if _, err := registry.addLanguage("live/test", "ja", []SubtitleCue{{StartMS: 4000, EndMS: 5000, Text: "さようなら"}}, 8, 2); err != nil {
		t.Fatalf("existing language rejected: %v", err)
	}
	if cues := registry.snapshotLanguage("live/test", "ja"); len(cues) != 2 || cues[0].Text != "こんにちは" {
		t.Fatalf("ja cues = %+v", cues)
	}
	if cues := registry.snapshotLanguage("live/test", "und"); cues != nil {
		t.Fatalf("missing language returned %+v", cues)
	}

	// An und track becomes the default.
	if _, err := registry.addLanguage("live/test", "und", []SubtitleCue{{StartMS: 500, EndMS: 800, Text: "base"}}, 8, 8); err != nil {
		t.Fatal(err)
	}
	if got := registry.defaultLanguage("live/test"); got != "und" {
		t.Fatalf("default language = %q, want und", got)
	}
	if cues := registry.snapshotDefault("live/test"); len(cues) != 1 || cues[0].Text != "base" {
		t.Fatalf("default cues = %+v", cues)
	}

	registry.clearLanguage("live/test", "und")
	if got := registry.languages("live/test"); len(got) != 2 || got[0] != "en" {
		t.Fatalf("languages after clearLanguage = %v", got)
	}
	registry.clearLanguage("live/test", "ja")
	registry.clearLanguage("live/test", "en")
	if got := registry.languages("live/test"); got != nil {
		t.Fatalf("languages after clearing all = %v", got)
	}
}

func TestSubtitleRegistryLegacyTrackIsUnd(t *testing.T) {
	registry := newSubtitleRegistry()
	if total := registry.add("live/test", []SubtitleCue{{StartMS: 1000, EndMS: 2000, Text: "legacy"}}, 8); total != 1 {
		t.Fatalf("total = %d", total)
	}
	if got := registry.languages("live/test"); len(got) != 1 || got[0] != "und" {
		t.Fatalf("languages = %v, want [und]", got)
	}
	if cues := registry.snapshotLanguage("live/test", subtitleLanguageUnd); len(cues) != 1 || cues[0].Text != "legacy" {
		t.Fatalf("snapshot = %+v", cues)
	}
}

func TestBuildHLSMasterPlaylistMultiLanguage(t *testing.T) {
	master := buildHLSMasterPlaylist(hlsMasterOptions{
		StreamKey:         "live/stream",
		BandwidthKbps:     2500,
		Subtitles:         true,
		SubtitleLanguages: []string{"en", "ja", "und"},
		SubtitleDefault:   "und",
	})
	for _, want := range []string{
		`#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="subs",NAME="Subtitles",DEFAULT=YES,AUTOSELECT=YES,FORCED=NO,LANGUAGE="und",URI="subtitles.m3u8"`,
		`#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="subs",NAME="en",DEFAULT=NO,AUTOSELECT=YES,FORCED=NO,LANGUAGE="en",URI="subtitles/en.m3u8"`,
		`#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="subs",NAME="ja",DEFAULT=NO,AUTOSELECT=YES,FORCED=NO,LANGUAGE="ja",URI="subtitles/ja.m3u8"`,
		`#EXT-X-STREAM-INF:BANDWIDTH=2500000,SUBTITLES="subs"`,
	} {
		if !strings.Contains(master, want) {
			t.Fatalf("master missing %q:\n%s", want, master)
		}
	}
	if strings.Contains(master, `SUBTITLES,GROUP-ID="subs",NAME="Subtitles",DEFAULT=YES,AUTOSELECT=YES,FORCED=NO,LANGUAGE="und",URI="subtitles.m3u8"`) == false {
		t.Fatalf("legacy und rendition changed:\n%s", master)
	}

	// Without an und track, the first sorted language becomes the default.
	master = buildHLSMasterPlaylist(hlsMasterOptions{
		StreamKey:         "live/stream",
		BandwidthKbps:     1000,
		Subtitles:         true,
		SubtitleLanguages: []string{"ja", "zh-Hans"},
		SubtitleDefault:   "ja",
	})
	for _, want := range []string{
		`NAME="ja",DEFAULT=YES,AUTOSELECT=YES,FORCED=NO,LANGUAGE="ja",URI="subtitles/ja.m3u8"`,
		`NAME="zh-Hans",DEFAULT=NO,AUTOSELECT=YES,FORCED=NO,LANGUAGE="zh-Hans",URI="subtitles/zh-Hans.m3u8"`,
	} {
		if !strings.Contains(master, want) {
			t.Fatalf("master missing %q:\n%s", want, master)
		}
	}
	if strings.Count(master, "#EXT-X-MEDIA:TYPE=SUBTITLES") != 2 {
		t.Fatalf("expected two subtitle renditions:\n%s", master)
	}
}

func TestBuildHLSMasterPlaylistAudioRenditions(t *testing.T) {
	master := buildHLSMasterPlaylist(hlsMasterOptions{
		StreamKey:         "live/stream",
		BandwidthKbps:     2500,
		Subtitles:         true,
		SubtitleLanguages: []string{"und"},
		Burned:            true,
		Audio: []hlsAudioRendition{
			{Name: "Original", Language: "und", URI: "../stream.m3u8", Default: true},
			{Name: "ja", Language: "ja", URI: "dub/ja.m3u8"},
		},
	})
	for _, want := range []string{
		`#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio",NAME="Original",DEFAULT=YES,AUTOSELECT=YES,LANGUAGE="und",URI="../stream.m3u8"`,
		`#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio",NAME="ja",DEFAULT=NO,AUTOSELECT=YES,LANGUAGE="ja",URI="dub/ja.m3u8"`,
		`#EXT-X-STREAM-INF:BANDWIDTH=2500000,SUBTITLES="subs",AUDIO="audio"`,
		`#EXT-X-STREAM-INF:BANDWIDTH=2500000` + "\nburned.m3u8",
	} {
		if !strings.Contains(master, want) {
			t.Fatalf("master missing %q:\n%s", want, master)
		}
	}
	if strings.Contains(master, "AUDIO=\"audio\"\nburned.m3u8") || strings.Contains(master, `burned.m3u8`+"\n") == false {
		t.Fatalf("burned variant must stay without an audio group:\n%s", master)
	}

	plain := buildHLSMasterPlaylist(hlsMasterOptions{
		StreamKey:     "live/stream",
		BandwidthKbps: 2500,
		Audio:         []hlsAudioRendition{{Name: "Original", Language: "und", URI: "../stream.m3u8", Default: true}},
	})
	if !strings.Contains(plain, `#EXT-X-STREAM-INF:BANDWIDTH=2500000,AUDIO="audio"`) {
		t.Fatalf("plain master missing AUDIO attribute:\n%s", plain)
	}
	if strings.Contains(plain, "SUBTITLES") {
		t.Fatalf("plain master unexpectedly advertises subtitles:\n%s", plain)
	}
}

func TestBuildSubtitleMediaPlaylistLanguage(t *testing.T) {
	anchor := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	segments := []subtitleSegment{
		{SeqNum: 5, Duration: 2.0, StartMS: 10000, EndMS: 12000, ProgramTime: anchor},
		{SeqNum: 6, Duration: 1.5, StartMS: 12000, EndMS: 13500, ProgramTime: anchor.Add(2 * time.Second), Discontinuity: true},
	}
	named := buildSubtitleMediaPlaylist(segments, "ja")
	for _, want := range []string{
		"#EXT-X-PROGRAM-DATE-TIME:2026-12-24T10:00:00.000Z",
		"#EXTINF:2.000,\nsubtitles/ja/5.vtt",
		"#EXT-X-DISCONTINUITY",
		"#EXT-X-PROGRAM-DATE-TIME:2026-12-24T10:00:02.000Z",
		"#EXTINF:1.500,\nsubtitles/ja/6.vtt",
	} {
		if !strings.Contains(named, want) {
			t.Fatalf("named subtitle playlist missing %q:\n%s", want, named)
		}
	}
	legacy := buildSubtitleMediaPlaylist(segments, "und")
	if !strings.Contains(legacy, "subtitles/5.vtt") || strings.Contains(legacy, "subtitles/und/") {
		t.Fatalf("und playlist must keep legacy paths:\n%s", legacy)
	}
}

func TestParseSubtitlePathRoutes(t *testing.T) {
	tests := []struct {
		path   string
		app    string
		key    string
		lang   string
		action string
		seq    int
		ok     bool
	}{
		{"/live/stream/master.m3u8", "live", "stream", "", "master", 0, true},
		{"/live/a/b/master.m3u8", "live", "a/b", "", "master", 0, true},
		{"/stream/master.m3u8", "", "stream", "", "master", 0, true},
		{"/live/stream/subtitles.m3u8", "live", "stream", "und", "playlist", 0, true},
		{"/live/a/b/subtitles.m3u8", "live", "a/b", "und", "playlist", 0, true},
		{"/live/stream/subtitles/ja.m3u8", "live", "stream", "ja", "playlist", 0, true},
		{"/live/a/b/subtitles/zh-Hans.m3u8", "live", "a/b", "zh-Hans", "playlist", 0, true},
		{"/live/stream/subtitles/und.m3u8", "live", "stream", "und", "playlist", 0, true},
		{"/live/stream/subtitles/JA.m3u8", "live", "stream", "ja", "playlist", 0, true},
		{"/live/stream/subtitles/bad_lang.m3u8", "", "", "", "", 0, false},
		{"/live/stream/subtitles/12.vtt", "live", "stream", "und", "segment", 12, true},
		{"/live/a/b/subtitles/0.vtt", "live", "a/b", "und", "segment", 0, true},
		{"/live/stream/subtitles/ja/12.vtt", "live", "stream", "ja", "segment", 12, true},
		{"/live/a/b/subtitles/ja/0.vtt", "live", "a/b", "ja", "segment", 0, true},
		{"/live/stream/subtitles/ja/abc.vtt", "", "", "", "", 0, false},
		{"/live/stream/burned.m3u8", "live", "stream", "", "burned_playlist", 0, true},
		{"/live/stream/burned/7.ts", "live", "stream", "", "burned_segment", 7, true},
		{"/live/stream/dub/ja.m3u8", "live", "stream", "ja", "dub_playlist", 0, true},
		{"/live/a/b/dub/zh-Hans.m3u8", "live", "a/b", "zh-Hans", "dub_playlist", 0, true},
		{"/live/stream/dub/und.m3u8", "", "", "", "", 0, false},
		{"/live/stream/dub/JA.m3u8", "", "", "", "", 0, false},
		{"/live/stream/dub/ja/init.mp4", "live", "stream", "ja", "dub_init", 0, true},
		{"/live/stream/dub/ja/12.m4s", "live", "stream", "ja", "dub_segment", 12, true},
		{"/live/stream/dub/ja/7.ts", "live", "stream", "ja", "dub_segment", 7, true},
		{"/live/a/b/dub/ja/0.m4s", "live", "a/b", "ja", "dub_segment", 0, true},
		{"/live/stream/dub/ja/0.vtt", "", "", "", "", 0, false},
		{"/live/stream/dub/ja/x.ts", "", "", "", "", 0, false},
		{"/live/stream/dub/init.mp4", "", "", "", "", 0, false},
		{"/live/stream/burned/x.ts", "", "", "", "", 0, false},
		{"/live/stream/burned/7.tsx", "", "", "", "", 0, false},
		{"/live/stream/subtitles/12.txt", "", "", "", "", 0, false},
		{"/live/stream/master.m3u8x", "", "", "", "", 0, false},
		{"/live/stream", "", "", "", "", 0, false},
		{"/", "", "", "", "", 0, false},
	}
	for _, tc := range tests {
		route, ok := parseSubtitlePath(tc.path)
		if ok != tc.ok || route.App != tc.app || route.Key != tc.key || route.Language != tc.lang || route.Action != tc.action || route.Seq != tc.seq {
			t.Errorf("parseSubtitlePath(%q) = %+v, ok=%v; want app=%q key=%q lang=%q action=%q seq=%d ok=%v",
				tc.path, route, ok, tc.app, tc.key, tc.lang, tc.action, tc.seq, tc.ok)
		}
	}
}

func TestSubtitleAPILanguages(t *testing.T) {
	module := newSubtitleTestModule(t, config.HLSSubtitleConfig{
		Enabled: true, MaxCues: 8, MaxTextBytes: 64, MaxCuesPerRequest: 2, MaxLanguages: 2,
	})

	post := func(body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/subtitles/live/test", strings.NewReader(body))
		request.SetPathValue("stream_key", "live/test")
		recorder := httptest.NewRecorder()
		module.handleSubtitleIngest(recorder, request)
		return recorder
	}
	list := func(target string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, target, nil)
		request.SetPathValue("stream_key", "live/test")
		recorder := httptest.NewRecorder()
		module.handleSubtitleList(recorder, request)
		return recorder
	}
	clear := func(target string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodDelete, target, nil)
		request.SetPathValue("stream_key", "live/test")
		recorder := httptest.NewRecorder()
		module.handleSubtitleClear(recorder, request)
		return recorder
	}

	recorder := post(`{"language":"ja","cues":[{"start_ms":1000,"end_ms":2000,"text":"こんにちは"}]}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("ja ingest status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var ingest struct {
		Language string `json:"language"`
		Accepted int    `json:"accepted"`
		Total    int    `json:"total"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &ingest); err != nil {
		t.Fatal(err)
	}
	if ingest.Language != "ja" || ingest.Accepted != 1 || ingest.Total != 1 {
		t.Fatalf("ja ingest response = %+v", ingest)
	}
	if recorder = post(`{"language":"JA","cues":[{"start_ms":3000,"end_ms":4000,"text":"またね"}]}`); recorder.Code != http.StatusOK {
		t.Fatalf("canonicalized ja ingest status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if recorder = post(`{"language":"en-US","cues":[{"start_ms":1000,"end_ms":2000,"text":"hello"}]}`); recorder.Code != http.StatusOK {
		t.Fatalf("en-US ingest status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if recorder = post(`{"language":"fr","cues":[{"start_ms":0,"end_ms":1,"text":"bonjour"}]}`); recorder.Code != http.StatusUnprocessableEntity || !strings.Contains(recorder.Body.String(), "at most 2") {
		t.Fatalf("language limit status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if recorder = post(`{"language":"bad_lang","cues":[{"start_ms":0,"end_ms":1,"text":"x"}]}`); recorder.Code != http.StatusBadRequest {
		t.Fatalf("invalid language status = %d, body = %s", recorder.Code, recorder.Body.String())
	}

	var listed struct {
		StreamKey string        `json:"stream_key"`
		Language  string        `json:"language"`
		Languages []string      `json:"languages"`
		Cues      []SubtitleCue `json:"cues"`
	}
	recorder = list("/api/v1/subtitles/live/test")
	if recorder.Code != http.StatusOK {
		t.Fatalf("list status = %d", recorder.Code)
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if listed.StreamKey != "live/test" || listed.Language != "en-US" || len(listed.Languages) != 2 || listed.Languages[0] != "en-US" || listed.Languages[1] != "ja" {
		t.Fatalf("default list = %+v", listed)
	}
	if len(listed.Cues) != 1 || listed.Cues[0].Text != "hello" {
		t.Fatalf("default cues = %+v", listed.Cues)
	}

	recorder = list("/api/v1/subtitles/live/test?language=ja")
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "またね") || strings.Contains(recorder.Body.String(), "hello") {
		t.Fatalf("ja list status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	recorder = list("/api/v1/subtitles/live/test?language=fr")
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"cues":[]`) {
		t.Fatalf("missing language list status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if recorder = list("/api/v1/subtitles/live/test?language=bad_lang"); recorder.Code != http.StatusBadRequest {
		t.Fatalf("invalid language query status = %d", recorder.Code)
	}

	recorder = clear("/api/v1/subtitles/live/test?language=ja")
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"language":"ja"`) {
		t.Fatalf("clear ja status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if cues := module.subtitles.snapshotLanguage("live/test", "ja"); cues != nil {
		t.Fatalf("ja cues after clear = %+v", cues)
	}
	if cues := module.subtitles.snapshotLanguage("live/test", "en-US"); len(cues) != 1 {
		t.Fatalf("en-US cues after ja clear = %+v", cues)
	}
	if recorder = clear("/api/v1/subtitles/live/test"); recorder.Code != http.StatusOK {
		t.Fatalf("clear all status = %d", recorder.Code)
	}
	if got := module.subtitles.languages("live/test"); got != nil {
		t.Fatalf("languages after clear all = %v", got)
	}
}

func TestServeSubtitlePlaylistAndSegmentLanguage(t *testing.T) {
	cfg := &config.Config{}
	cfg.HTTP.Subtitles = config.HLSSubtitleConfig{Enabled: true, MaxCues: 8, MaxTextBytes: 64, MaxCuesPerRequest: 2, MaxLanguages: 4}
	server := core.NewServer(cfg)
	stream, err := server.StreamHub().GetOrCreate("live/test")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.SetPublisher(&mediaPublisher{info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264}}); err != nil {
		t.Fatal(err)
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x01, 0x42}))

	module := NewModule()
	module.server = server
	snapshot := stream.StartupSnapshot()
	manager := NewHLSManager("live/test", "/live/test", 2, 5)
	manager.streamInstanceID = snapshot.StreamInstanceID
	manager.publisherGeneration = snapshot.Generation
	manager.publisherID = snapshot.PublisherID
	anchor := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	manager.segments = []*HLSSegment{{
		SeqNum: 0, Duration: 2, StartDTS: 0, EndDTS: 2000, ProgramTime: anchor, Data: []byte("seg0"),
	}}
	module.hlsManagers["live/test"] = manager

	if _, err := module.subtitles.addLanguage("live/test", "ja", []SubtitleCue{{StartMS: 200, EndMS: 900, Text: "こんにちは"}}, 8, 4); err != nil {
		t.Fatal(err)
	}
	if _, err := module.subtitles.addLanguage("live/test", "en", []SubtitleCue{{StartMS: 100, EndMS: 800, Text: "hello"}}, 8, 4); err != nil {
		t.Fatal(err)
	}

	playlist := httptest.NewRecorder()
	module.serveSubtitlePlaylist(playlist, httptest.NewRequest(http.MethodGet, "/live/test/subtitles/ja.m3u8", nil), "live/test", "ja")
	if playlist.Code != http.StatusOK {
		t.Fatalf("ja playlist status = %d, body = %s", playlist.Code, playlist.Body.String())
	}
	for _, want := range []string{"subtitles/ja/0.vtt", "#EXT-X-PROGRAM-DATE-TIME:2026-12-24T10:00:00.000Z"} {
		if !strings.Contains(playlist.Body.String(), want) {
			t.Fatalf("ja playlist missing %q:\n%s", want, playlist.Body.String())
		}
	}

	ja := httptest.NewRecorder()
	module.serveSubtitleSegment(ja, httptest.NewRequest(http.MethodGet, "/live/test/subtitles/ja/0.vtt", nil), "live/test", "ja", 0)
	if ja.Code != http.StatusOK || !strings.Contains(ja.Body.String(), "こんにちは") || strings.Contains(ja.Body.String(), "hello") {
		t.Fatalf("ja segment status = %d, body = %s", ja.Code, ja.Body.String())
	}
	en := httptest.NewRecorder()
	module.serveSubtitleSegment(en, httptest.NewRequest(http.MethodGet, "/live/test/subtitles/en/0.vtt", nil), "live/test", "en", 0)
	if en.Code != http.StatusOK || !strings.Contains(en.Body.String(), "hello") || strings.Contains(en.Body.String(), "こんにちは") {
		t.Fatalf("en segment status = %d, body = %s", en.Code, en.Body.String())
	}
	und := httptest.NewRecorder()
	module.serveSubtitleSegment(und, httptest.NewRequest(http.MethodGet, "/live/test/subtitles/0.vtt", nil), "live/test", "und", 0)
	if und.Code != http.StatusOK || und.Body.String() != "WEBVTT\n\n" {
		t.Fatalf("und segment status = %d, body = %q", und.Code, und.Body.String())
	}
}

func TestHLSDateRangesMultiLanguage(t *testing.T) {
	const streamKey = "live/multilang"
	m := NewModule()
	m.subtitles.add(streamKey, []SubtitleCue{{StartMS: 1000, EndMS: 2000, Text: "same"}}, 0)
	if _, err := m.subtitles.addLanguage(streamKey, "ja", []SubtitleCue{{StartMS: 1000, EndMS: 2000, Text: "same"}}, 0, 8); err != nil {
		t.Fatal(err)
	}
	ranges := m.hlsDateRanges(streamKey, 0, 3000)
	if len(ranges) != 2 {
		t.Fatalf("date ranges = %+v, want 2", ranges)
	}
	if ranges[0].ID == ranges[1].ID {
		t.Fatalf("identical cue text in different languages collided on ID %q", ranges[0].ID)
	}
	languages := map[string]bool{}
	for _, r := range ranges {
		for _, attr := range r.Attrs {
			if attr.Name == "X-LIVEFORGE-LANGUAGE" {
				languages[attr.Text] = true
			}
		}
	}
	if !languages["und"] || !languages["ja"] {
		t.Fatalf("missing language attributes: %v", languages)
	}

	anchor := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	playlist := formatHLSDateRanges(hlsPlaybackAnchor{startDTS: 0, programTime: anchor}, ranges)
	if !strings.Contains(playlist, `X-LIVEFORGE-LANGUAGE="ja"`) || !strings.Contains(playlist, `X-LIVEFORGE-LANGUAGE="und"`) {
		t.Fatalf("formatted date ranges missing language:\n%s", playlist)
	}
}

package httpstream

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

func newDubTestModule(t *testing.T, dubs config.HLSDubConfig, llhls config.LLHLSConfig) (*Module, *core.Server) {
	t.Helper()
	serverCfg := &config.Config{}
	serverCfg.HTTP.Dubs = dubs
	serverCfg.HTTP.LLHLS = llhls
	server := core.NewServer(serverCfg)
	module := NewModule()
	module.server = server
	return module, server
}

func publishTestStream(t *testing.T, server *core.Server, key string) *core.Stream {
	t.Helper()
	stream, err := server.StreamHub().GetOrCreate(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.SetPublisher(&mediaPublisher{info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264}}); err != nil {
		t.Fatal(err)
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x01, 0x42}))
	return stream
}

func TestDubLanguagesDiscovery(t *testing.T) {
	dubs := config.HLSDubConfig{Enabled: true, Suffix: "@dub-", MaxRenditions: 8}
	module, server := newDubTestModule(t, dubs, config.LLHLSConfig{})
	publishTestStream(t, server, "live/test")
	publishTestStream(t, server, "live/test@dub-ja")
	publishTestStream(t, server, "live/test@dub-en")
	// Not publishing: ignored.
	if _, err := server.StreamHub().GetOrCreate("live/test@dub-fr"); err != nil {
		t.Fatal(err)
	}
	// Non-canonical language tag: ignored.
	publishTestStream(t, server, "live/test@dub-JA")
	// Unrelated stream: ignored.
	publishTestStream(t, server, "live/other@dub-ja")

	got := module.dubLanguages("live/test")
	if len(got) != 2 || got[0] != "en" || got[1] != "ja" {
		t.Fatalf("dubLanguages = %v, want [en ja]", got)
	}
	if got := module.dubLanguages("live/missing"); got != nil {
		t.Fatalf("unknown stream dubLanguages = %v", got)
	}

	module.server.Config().HTTP.Dubs.MaxRenditions = 1
	if got := module.dubLanguages("live/test"); len(got) != 1 || got[0] != "en" {
		t.Fatalf("truncated dubLanguages = %v, want [en]", got)
	}

	disabled, disabledServer := newDubTestModule(t, config.HLSDubConfig{}, config.LLHLSConfig{})
	publishTestStream(t, disabledServer, "live/test")
	publishTestStream(t, disabledServer, "live/test@dub-ja")
	if got := disabled.dubLanguages("live/test"); got != nil {
		t.Fatalf("disabled dubLanguages = %v", got)
	}
}

func TestDubAudioRenditions(t *testing.T) {
	dubs := config.HLSDubConfig{Enabled: true, Suffix: "@dub-", MaxRenditions: 8}
	module, server := newDubTestModule(t, dubs, config.LLHLSConfig{})
	publishTestStream(t, server, "live/test")
	publishTestStream(t, server, "live/test@dub-ja")
	publishTestStream(t, server, "live/test@dub-en")

	renditions := module.dubAudioRenditions("live/test")
	if len(renditions) != 3 {
		t.Fatalf("renditions = %+v, want 3", renditions)
	}
	want := []hlsAudioRendition{
		{Name: "Original", Language: "und", URI: "../test.m3u8", Default: true},
		{Name: "en", Language: "en", URI: "dub/en.m3u8"},
		{Name: "ja", Language: "ja", URI: "dub/ja.m3u8"},
	}
	for i := range want {
		if renditions[i] != want[i] {
			t.Fatalf("rendition[%d] = %+v, want %+v", i, renditions[i], want[i])
		}
	}

	// Nested stream keys point the original rendition at the sibling media playlist.
	publishTestStream(t, server, "live/a/b")
	publishTestStream(t, server, "live/a/b@dub-ja")
	nested := module.dubAudioRenditions("live/a/b")
	if len(nested) != 2 || nested[0].URI != "../b.m3u8" || nested[1].URI != "dub/ja.m3u8" {
		t.Fatalf("nested renditions = %+v", nested)
	}

	// A stream without companion renditions advertises no audio group.
	publishTestStream(t, server, "live/plain")
	if got := module.dubAudioRenditions("live/plain"); got != nil {
		t.Fatalf("plain stream renditions = %+v", got)
	}
}

func TestBuildDubMediaPlaylist(t *testing.T) {
	anchorTime := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	companionTime := time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC)
	segments := []subtitleSegment{
		{SeqNum: 3, Duration: 1.0, StartMS: 12000, EndMS: 13000, ProgramTime: companionTime, Discontinuity: true},
		{SeqNum: 4, Duration: 1.0, StartMS: 13000, EndMS: 14000, ProgramTime: companionTime.Add(time.Second)},
	}
	anchor := &hlsPlaybackAnchor{startDTS: 10000, programTime: anchorTime}

	fmp4 := buildDubMediaPlaylist(segments, "ja", "fmp4", anchor)
	for _, want := range []string{
		"#EXTM3U\n#EXT-X-VERSION:7\n",
		"#EXT-X-TARGETDURATION:1\n",
		"#EXT-X-MEDIA-SEQUENCE:3\n",
		"#EXT-X-MAP:URI=\"dub/ja/init.mp4\"\n",
		"#EXT-X-DISCONTINUITY\n#EXT-X-PROGRAM-DATE-TIME:2026-12-24T12:00:02.000Z\n#EXTINF:1.000,\ndub/ja/3.m4s\n",
		"#EXT-X-PROGRAM-DATE-TIME:2026-12-24T12:00:03.000Z\n#EXTINF:1.000,\ndub/ja/4.m4s\n",
	} {
		if !strings.Contains(fmp4, want) {
			t.Fatalf("fmp4 dub playlist missing %q:\n%s", want, fmp4)
		}
	}
	if strings.Contains(fmp4, "2026-12-24T11:00:00.000Z") {
		t.Fatalf("companion program time leaked past the primary anchor:\n%s", fmp4)
	}

	ts := buildDubMediaPlaylist(segments, "ja", "ts", anchor)
	for _, want := range []string{
		"#EXTM3U\n#EXT-X-VERSION:3\n",
		"dub/ja/3.ts\n",
		"dub/ja/4.ts\n",
		"#EXT-X-PROGRAM-DATE-TIME:2026-12-24T12:00:02.000Z",
	} {
		if !strings.Contains(ts, want) {
			t.Fatalf("ts dub playlist missing %q:\n%s", want, ts)
		}
	}
	if strings.Contains(ts, "EXT-X-MAP") {
		t.Fatalf("ts dub playlist carries an init map:\n%s", ts)
	}

	// Without a primary anchor the companion's own program time is used.
	fallback := buildDubMediaPlaylist(segments, "ja", "fmp4", nil)
	for _, want := range []string{
		"#EXT-X-PROGRAM-DATE-TIME:2026-12-24T11:00:00.000Z",
		"#EXT-X-PROGRAM-DATE-TIME:2026-12-24T11:00:01.000Z",
	} {
		if !strings.Contains(fallback, want) {
			t.Fatalf("fallback dub playlist missing %q:\n%s", want, fallback)
		}
	}

	// Zero program times omit the tag entirely.
	noTime := buildDubMediaPlaylist([]subtitleSegment{{SeqNum: 9, Duration: 1.5, StartMS: 0, EndMS: 1500}}, "ja", "fmp4", nil)
	if strings.Contains(noTime, "EXT-X-PROGRAM-DATE-TIME") {
		t.Fatalf("playlist without program times emitted PDT:\n%s", noTime)
	}
	if !strings.Contains(noTime, "#EXT-X-MEDIA-SEQUENCE:9\n") {
		t.Fatalf("playlist missing media sequence:\n%s", noTime)
	}
}

func seedLLHLSManager(module *Module, streamKey string, stream *core.Stream, container string, segments []*LLHLSSegment, init []byte) {
	snapshot := stream.StartupSnapshot()
	manager := NewLLHLSManager(streamKey, "/"+streamKey, 0.2, 1.0, 4, container)
	manager.streamInstanceID = snapshot.StreamInstanceID
	manager.publisherGeneration = snapshot.Generation
	manager.publisherID = snapshot.PublisherID
	manager.mu.Lock()
	manager.segments = segments
	manager.initSegment = init
	manager.mu.Unlock()
	module.llhlsManagers[streamKey] = manager
}

func seedHLSManager(module *Module, streamKey string, stream *core.Stream, segments []*HLSSegment) {
	snapshot := stream.StartupSnapshot()
	manager := NewHLSManager(streamKey, "/"+streamKey, 1.0, 5)
	manager.streamInstanceID = snapshot.StreamInstanceID
	manager.publisherGeneration = snapshot.Generation
	manager.publisherID = snapshot.PublisherID
	manager.mu.Lock()
	manager.segments = segments
	manager.mu.Unlock()
	module.hlsManagers[streamKey] = manager
}

func TestServeDubEndpointsLLHLSFMP4(t *testing.T) {
	dubs := config.HLSDubConfig{Enabled: true, Suffix: "@dub-", MaxRenditions: 8}
	module, server := newDubTestModule(t, dubs, config.LLHLSConfig{Enabled: true, Container: "fmp4"})
	primary := publishTestStream(t, server, "live/test")
	companion := publishTestStream(t, server, "live/test@dub-ja")
	anchorTime := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	seedLLHLSManager(module, "live/test", primary, "fmp4", []*LLHLSSegment{
		{MSN: 0, Duration: 2, StartDTS: 10000, EndDTS: 12000, ProgramTime: anchorTime,
			Parts: []*LLHLSPart{{Index: 0, Duration: 2, Data: []byte("primary")}}},
	}, []byte("primary-init"))
	seedLLHLSManager(module, "live/test@dub-ja", companion, "fmp4", []*LLHLSSegment{
		{MSN: 3, Duration: 1, StartDTS: 12000, EndDTS: 13000, ProgramTime: time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC),
			Parts: []*LLHLSPart{{Index: 0, Duration: 1, Data: []byte("part0")}, {Index: 1, Duration: 0.5, Data: []byte("part1")}}},
		{MSN: 4, Duration: 1, StartDTS: 13000, EndDTS: 14000, Parts: []*LLHLSPart{{Index: 0, Duration: 1, Data: []byte("part2")}}},
	}, []byte("init"))

	playlist := httptest.NewRecorder()
	module.serveDubPlaylist(playlist, httptest.NewRequest(http.MethodGet, "/live/test/dub/ja.m3u8", nil), "live/test", "ja")
	if playlist.Code != http.StatusOK {
		t.Fatalf("dub playlist status = %d, body = %s", playlist.Code, playlist.Body.String())
	}
	if got := playlist.Header().Get("Content-Type"); got != "application/vnd.apple.mpegurl" {
		t.Fatalf("dub playlist content type = %q", got)
	}
	if got := playlist.Header().Get("Cache-Control"); got != "no-cache, no-store" {
		t.Fatalf("dub playlist cache control = %q", got)
	}
	for _, want := range []string{
		"#EXT-X-MAP:URI=\"dub/ja/init.mp4\"",
		"#EXT-X-MEDIA-SEQUENCE:3",
		"#EXT-X-PROGRAM-DATE-TIME:2026-12-24T12:00:02.000Z",
		"#EXT-X-PROGRAM-DATE-TIME:2026-12-24T12:00:03.000Z",
		"dub/ja/3.m4s",
		"dub/ja/4.m4s",
	} {
		if !strings.Contains(playlist.Body.String(), want) {
			t.Fatalf("dub playlist missing %q:\n%s", want, playlist.Body.String())
		}
	}

	init := httptest.NewRecorder()
	module.serveDubInit(init, httptest.NewRequest(http.MethodGet, "/live/test/dub/ja/init.mp4", nil), "live/test", "ja")
	if init.Code != http.StatusOK || init.Body.String() != "init" {
		t.Fatalf("dub init status = %d, body = %q", init.Code, init.Body.String())
	}
	if got := init.Header().Get("Content-Type"); got != "video/mp4" {
		t.Fatalf("dub init content type = %q", got)
	}
	if got := init.Header().Get("Cache-Control"); got != "no-cache, no-store" {
		t.Fatalf("dub init cache control = %q", got)
	}

	segment := httptest.NewRecorder()
	module.serveDubSegment(segment, httptest.NewRequest(http.MethodGet, "/live/test/dub/ja/3.m4s", nil), "live/test", "ja", 3, "m4s")
	if segment.Code != http.StatusOK || segment.Body.String() != "part0part1" {
		t.Fatalf("dub segment status = %d, body = %q", segment.Code, segment.Body.String())
	}
	if got := segment.Header().Get("Content-Type"); got != "video/mp4" {
		t.Fatalf("dub segment content type = %q", got)
	}
	if got := segment.Header().Get("Cache-Control"); got != "public, max-age=60" {
		t.Fatalf("dub segment cache control = %q", got)
	}

	if rec := httptest.NewRecorder(); true {
		module.serveDubSegment(rec, httptest.NewRequest(http.MethodGet, "/live/test/dub/ja/3.ts", nil), "live/test", "ja", 3, "ts")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("extension mismatch status = %d, want 404", rec.Code)
		}
	}
	if rec := httptest.NewRecorder(); true {
		module.serveDubSegment(rec, httptest.NewRequest(http.MethodGet, "/live/test/dub/ja/9.m4s", nil), "live/test", "ja", 9, "m4s")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("missing dub segment status = %d, want 404", rec.Code)
		}
	}
	if rec := httptest.NewRecorder(); true {
		module.serveDubPlaylist(rec, httptest.NewRequest(http.MethodGet, "/live/test/dub/fr.m3u8", nil), "live/test", "fr")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("unknown companion status = %d, want 404", rec.Code)
		}
	}
	if rec := httptest.NewRecorder(); true {
		module.serveDubInit(rec, httptest.NewRequest(http.MethodGet, "/live/test/dub/fr/init.mp4", nil), "live/test", "fr")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("unknown companion init status = %d, want 404", rec.Code)
		}
	}
}

func TestServeDubEndpointsTSAndHLS(t *testing.T) {
	dubs := config.HLSDubConfig{Enabled: true, Suffix: "@dub-", MaxRenditions: 8}

	t.Run("llhls ts", func(t *testing.T) {
		module, server := newDubTestModule(t, dubs, config.LLHLSConfig{Enabled: true, Container: "ts"})
		primary := publishTestStream(t, server, "live/test")
		companion := publishTestStream(t, server, "live/test@dub-ja")
		anchorTime := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
		seedLLHLSManager(module, "live/test", primary, "ts", []*LLHLSSegment{
			{MSN: 0, Duration: 2, StartDTS: 10000, EndDTS: 12000, ProgramTime: anchorTime},
		}, nil)
		seedLLHLSManager(module, "live/test@dub-ja", companion, "ts", []*LLHLSSegment{
			{MSN: 2, Duration: 1, StartDTS: 12000, EndDTS: 13000,
				Parts: []*LLHLSPart{{Index: 0, Duration: 1, Data: []byte("ts-a")}, {Index: 1, Duration: 1, Data: []byte("ts-b")}}},
		}, nil)

		playlist := httptest.NewRecorder()
		module.serveDubPlaylist(playlist, httptest.NewRequest(http.MethodGet, "/live/test/dub/ja.m3u8", nil), "live/test", "ja")
		if playlist.Code != http.StatusOK {
			t.Fatalf("ts dub playlist status = %d, body = %s", playlist.Code, playlist.Body.String())
		}
		for _, want := range []string{"#EXT-X-VERSION:3", "dub/ja/2.ts", "#EXT-X-PROGRAM-DATE-TIME:2026-12-24T12:00:02.000Z"} {
			if !strings.Contains(playlist.Body.String(), want) {
				t.Fatalf("ts dub playlist missing %q:\n%s", want, playlist.Body.String())
			}
		}
		if strings.Contains(playlist.Body.String(), "EXT-X-MAP") {
			t.Fatalf("ts dub playlist carries an init map:\n%s", playlist.Body.String())
		}

		segment := httptest.NewRecorder()
		module.serveDubSegment(segment, httptest.NewRequest(http.MethodGet, "/live/test/dub/ja/2.ts", nil), "live/test", "ja", 2, "ts")
		if segment.Code != http.StatusOK || segment.Body.String() != "ts-ats-b" {
			t.Fatalf("ts dub segment status = %d, body = %q", segment.Code, segment.Body.String())
		}
		if got := segment.Header().Get("Content-Type"); got != "video/mp2t" {
			t.Fatalf("ts dub segment content type = %q", got)
		}

		init := httptest.NewRecorder()
		module.serveDubInit(init, httptest.NewRequest(http.MethodGet, "/live/test/dub/ja/init.mp4", nil), "live/test", "ja")
		if init.Code != http.StatusNotFound {
			t.Fatalf("ts dub init status = %d, want 404", init.Code)
		}
	})

	t.Run("hls ts", func(t *testing.T) {
		module, server := newDubTestModule(t, dubs, config.LLHLSConfig{Enabled: false})
		primary := publishTestStream(t, server, "live/test")
		companion := publishTestStream(t, server, "live/test@dub-ja")
		anchorTime := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
		seedHLSManager(module, "live/test", primary, []*HLSSegment{
			{SeqNum: 0, Duration: 2, StartDTS: 10000, EndDTS: 12000, ProgramTime: anchorTime, Data: []byte("primary")},
		})
		seedHLSManager(module, "live/test@dub-ja", companion, []*HLSSegment{
			{SeqNum: 4, Duration: 1, StartDTS: 12000, EndDTS: 13000, Data: []byte("dub-ts")},
		})

		playlist := httptest.NewRecorder()
		module.serveDubPlaylist(playlist, httptest.NewRequest(http.MethodGet, "/live/test/dub/ja.m3u8", nil), "live/test", "ja")
		if playlist.Code != http.StatusOK {
			t.Fatalf("hls dub playlist status = %d, body = %s", playlist.Code, playlist.Body.String())
		}
		for _, want := range []string{"#EXT-X-VERSION:3", "dub/ja/4.ts", "#EXT-X-PROGRAM-DATE-TIME:2026-12-24T12:00:02.000Z"} {
			if !strings.Contains(playlist.Body.String(), want) {
				t.Fatalf("hls dub playlist missing %q:\n%s", want, playlist.Body.String())
			}
		}

		segment := httptest.NewRecorder()
		module.serveDubSegment(segment, httptest.NewRequest(http.MethodGet, "/live/test/dub/ja/4.ts", nil), "live/test", "ja", 4, "ts")
		if segment.Code != http.StatusOK || segment.Body.String() != "dub-ts" {
			t.Fatalf("hls dub segment status = %d, body = %q", segment.Code, segment.Body.String())
		}
		if got := segment.Header().Get("Cache-Control"); got != "public, max-age=10" {
			t.Fatalf("hls dub segment cache control = %q", got)
		}
		if got := segment.Header().Get("Content-Type"); got != "video/mp2t" {
			t.Fatalf("hls dub segment content type = %q", got)
		}

		m4s := httptest.NewRecorder()
		module.serveDubSegment(m4s, httptest.NewRequest(http.MethodGet, "/live/test/dub/ja/4.m4s", nil), "live/test", "ja", 4, "m4s")
		if m4s.Code != http.StatusNotFound {
			t.Fatalf("hls m4s status = %d, want 404", m4s.Code)
		}
		init := httptest.NewRecorder()
		module.serveDubInit(init, httptest.NewRequest(http.MethodGet, "/live/test/dub/ja/init.mp4", nil), "live/test", "ja")
		if init.Code != http.StatusNotFound {
			t.Fatalf("hls dub init status = %d, want 404", init.Code)
		}
	})
}

func TestServeDubErrors(t *testing.T) {
	dubs := config.HLSDubConfig{Enabled: true, Suffix: "@dub-", MaxRenditions: 8}
	module, server := newDubTestModule(t, dubs, config.LLHLSConfig{Enabled: true, Container: "fmp4"})
	primary := publishTestStream(t, server, "live/test")
	seedLLHLSManager(module, "live/test", primary, "fmp4", []*LLHLSSegment{
		{MSN: 0, Duration: 1, StartDTS: 0, EndDTS: 1000, Parts: []*LLHLSPart{{Index: 0, Duration: 1, Data: []byte("p")}}},
	}, []byte("primary-init"))

	// Companion stream exists but is not publishing.
	if _, err := server.StreamHub().GetOrCreate("live/test@dub-en"); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	module.serveDubPlaylist(rec, httptest.NewRequest(http.MethodGet, "/live/test/dub/en.m3u8", nil), "live/test", "en")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("non-publishing companion status = %d, want 404", rec.Code)
	}

	// Publishing companion without segments yet.
	empty := publishTestStream(t, server, "live/test@dub-ja")
	seedLLHLSManager(module, "live/test@dub-ja", empty, "fmp4", nil, []byte("init"))
	rec = httptest.NewRecorder()
	module.serveDubPlaylist(rec, httptest.NewRequest(http.MethodGet, "/live/test/dub/ja.m3u8", nil), "live/test", "ja")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("empty companion playlist status = %d, want 503", rec.Code)
	}
	rec = httptest.NewRecorder()
	module.serveDubInit(rec, httptest.NewRequest(http.MethodGet, "/live/test/dub/ja/init.mp4", nil), "live/test", "ja")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing init segment status = %d, want 404", rec.Code)
	}

	// Disabled dubs reject every endpoint.
	disabled, disabledServer := newDubTestModule(t, config.HLSDubConfig{}, config.LLHLSConfig{Enabled: true, Container: "fmp4"})
	publishTestStream(t, disabledServer, "live/test")
	publishTestStream(t, disabledServer, "live/test@dub-ja")
	for name, call := range map[string]func(*httptest.ResponseRecorder){
		"playlist": func(w *httptest.ResponseRecorder) {
			disabled.serveDubPlaylist(w, httptest.NewRequest(http.MethodGet, "/live/test/dub/ja.m3u8", nil), "live/test", "ja")
		},
		"init": func(w *httptest.ResponseRecorder) {
			disabled.serveDubInit(w, httptest.NewRequest(http.MethodGet, "/live/test/dub/ja/init.mp4", nil), "live/test", "ja")
		},
		"segment": func(w *httptest.ResponseRecorder) {
			disabled.serveDubSegment(w, httptest.NewRequest(http.MethodGet, "/live/test/dub/ja/0.m4s", nil), "live/test", "ja", 0, "m4s")
		},
	} {
		rec := httptest.NewRecorder()
		call(rec)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("disabled %s status = %d, want 404", name, rec.Code)
		}
	}

	// Missing primary stream.
	rec = httptest.NewRecorder()
	module.serveDubPlaylist(rec, httptest.NewRequest(http.MethodGet, "/live/missing/dub/ja.m3u8", nil), "live/missing", "ja")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing primary status = %d, want 404", rec.Code)
	}
}

func TestServeHLSMasterDubRenditions(t *testing.T) {
	cfg := &config.Config{}
	cfg.HTTP.Subtitles = config.HLSSubtitleConfig{Enabled: true, MaxCues: 8, MaxTextBytes: 64, MaxCuesPerRequest: 2, MaxLanguages: 8}
	cfg.HTTP.Dubs = config.HLSDubConfig{Enabled: true, Suffix: "@dub-", MaxRenditions: 8}
	server := core.NewServer(cfg)
	module := NewModule()
	module.server = server
	publishTestStream(t, server, "live/test")
	publishTestStream(t, server, "live/test@dub-ja")

	rec := httptest.NewRecorder()
	module.serveHLSMaster(rec, httptest.NewRequest(http.MethodGet, "/live/test/master.m3u8", nil), "live/test")
	if rec.Code != http.StatusOK {
		t.Fatalf("master status = %d, body = %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		`#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio",NAME="Original",DEFAULT=YES,AUTOSELECT=YES,LANGUAGE="und",URI="../test.m3u8"`,
		`#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio",NAME="ja",DEFAULT=NO,AUTOSELECT=YES,LANGUAGE="ja",URI="dub/ja.m3u8"`,
		`#EXT-X-STREAM-INF:BANDWIDTH=`,
		`SUBTITLES="subs",AUDIO="audio"`,
		`#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="subs",NAME="Subtitles",DEFAULT=YES,AUTOSELECT=YES,FORCED=NO,LANGUAGE="und",URI="subtitles.m3u8"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("master missing %q:\n%s", want, body)
		}
	}

	// After an explicit language track is ingested the master advertises it
	// as the default subtitle rendition instead of the placeholder.
	if _, err := module.subtitles.addLanguage("live/test", "ja", []SubtitleCue{{StartMS: 100, EndMS: 200, Text: "こんにちは"}}, 8, 8); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	module.serveHLSMaster(rec, httptest.NewRequest(http.MethodGet, "/live/test/master.m3u8", nil), "live/test")
	body = rec.Body.String()
	if !strings.Contains(body, `TYPE=SUBTITLES,GROUP-ID="subs",NAME="ja",DEFAULT=YES,AUTOSELECT=YES,FORCED=NO,LANGUAGE="ja",URI="subtitles/ja.m3u8"`) {
		t.Fatalf("master missing ja subtitle rendition:\n%s", body)
	}
	if strings.Contains(body, `NAME="Subtitles"`) {
		t.Fatalf("master still advertises the placeholder subtitle rendition:\n%s", body)
	}

	// Without dubs the master has no audio group.
	cfg.HTTP.Dubs.Enabled = false
	rec = httptest.NewRecorder()
	module.serveHLSMaster(rec, httptest.NewRequest(http.MethodGet, "/live/test/master.m3u8", nil), "live/test")
	if body := rec.Body.String(); strings.Contains(body, "TYPE=AUDIO") || strings.Contains(body, `AUDIO="audio"`) {
		t.Fatalf("master without dubs advertises audio:\n%s", body)
	}
}

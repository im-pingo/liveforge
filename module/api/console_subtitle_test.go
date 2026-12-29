package api

import (
	"context"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

func TestConsolePlayerSubtitleTrackMarkupAndScript(t *testing.T) {
	htmlText := string(consoleHTML)
	for _, fragment := range []string{
		`id="player-subtitle-track"`,
		`aria-label="Subtitles"`,
		`onchange="selectPlayerSubtitle(this.value)"`,
	} {
		if !strings.Contains(htmlText, fragment) {
			t.Errorf("console player header is missing %q", fragment)
		}
	}
	script := string(staticFile(t, "console-media.js"))
	for _, fn := range []string{
		"function loadPlayerSubtitles(",
		"function selectPlayerSubtitle(",
		"function hlsMasterPlaylistURL(",
		"function applyHLSSubtitleTrack(",
		"function applyNativeSubtitleTracks(",
	} {
		if !strings.Contains(script, fn) {
			t.Errorf("console player script is missing %q", fn)
		}
	}
	dictionary := consoleLanguageDictionary(t)
	for _, key := range []string{"Subtitles", "Subtitles off", "Default track"} {
		if dictionary[key] == "" {
			t.Errorf("zh-CN dictionary is missing key %q", key)
		}
	}
}

func TestConsolePlayerSubtitlesLoadMasterPlaylistAndSelectTracks(t *testing.T) {
	withConsoleBrowser(t, func(browserCtx context.Context) {
		var probe struct {
			InitialSource                 string   `json:"initialSource"`
			HiddenBeforeLanguages         bool     `json:"hiddenBeforeLanguages"`
			Restarted                     bool     `json:"restarted"`
			MasterSource                  string   `json:"masterSource"`
			OptionValues                  []string `json:"optionValues"`
			OptionLabels                  []string `json:"optionLabels"`
			Visible                       bool     `json:"visible"`
			DefaultTrack                  int      `json:"defaultTrack"`
			DefaultDisplay                bool     `json:"defaultDisplay"`
			JapaneseTrack                 int      `json:"japaneseTrack"`
			JapaneseDisplay               bool     `json:"japaneseDisplay"`
			OffTrack                      int      `json:"offTrack"`
			OffDisplay                    bool     `json:"offDisplay"`
			HiddenAfterOther              bool     `json:"hiddenAfterOther"`
			VisibleAfterHLS               bool     `json:"visibleAfterHLS"`
			MasterOnResume                string   `json:"masterOnResume"`
			ResumeTrack                   int      `json:"resumeTrack"`
			ResumeDisplay                 bool     `json:"resumeDisplay"`
			FilteredSource                string   `json:"filteredSource"`
			HiddenWithoutSubtitleLanguage bool     `json:"hiddenWithoutSubtitleLanguage"`
			OptionsAfterClose             int      `json:"optionsAfterClose"`
			SubtitlesAfterClose           bool     `json:"subtitlesAfterClose"`
			LoadedMasterSource            string   `json:"loadedMasterSource"`
		}
		expression := `(async function() {
			var oldHls = window.Hls, oldMpegts = window.mpegts, oldApiFetch = apiFetch;
			var oldEndpointsHTTP = endpoints.http;
			var instances = [];
			function FakeHls() {
				this.handlers = {};
				this.subtitleTracks = [];
				this.subtitleTrack = -1;
				this.subtitleDisplay = false;
				this.source = "";
				this.destroyed = false;
				instances.push(this);
			}
			FakeHls.isSupported = function() { return true; };
			FakeHls.Events = {MANIFEST_PARSED:"manifest", ERROR:"error", SUBTITLE_TRACKS_UPDATED:"subtitles"};
			FakeHls.prototype.loadSource = function(url) { this.source = url; };
			FakeHls.prototype.attachMedia = function() {};
			FakeHls.prototype.destroy = function() { this.destroyed = true; };
			FakeHls.prototype.on = function(name, fn) { this.handlers[name] = fn; };
			function fakeMpegtsPlayer() {
				return {
					on: function() {}, attachMediaElement: function() {}, load: function() {},
					play: function() { return Promise.resolve(); }, destroy: function() {},
					unload: function() {}, detachMediaElement: function() {}
				};
			}
			var result = {};
			try {
				window.Hls = FakeHls;
				window.mpegts = { isSupported: function() { return true; }, Events: {ERROR:"error"}, createPlayer: fakeMpegtsPlayer };
				apiFetch = function(path) {
					path = String(path);
					if (path === "/api/v1/subtitles/live/subs") return Promise.resolve({stream_key:"live/subs", language:"en", languages:["en","ja"], cues:[]});
					if (path === "/api/v1/subtitles/live/nosubs") return Promise.resolve({stream_key:"live/nosubs", language:"und", languages:[], cues:[]});
					return Promise.resolve({});
				};
				endpoints.http = location.host;
				streamMedia["live/subs"] = {video_codec:"H264", audio_codec:"AAC"};
				streamMedia["live/nosubs"] = {video_codec:"H264", audio_codec:"AAC"};
				var select = document.getElementById("player-subtitle-track");

				openPlayer("live/subs");
				playHLS("live/subs");
				result.initialSource = instances[0].source;
				result.hiddenBeforeLanguages = select.style.display === "none";
				await new Promise(function(resolve) { setTimeout(resolve, 80); });
				var hls = instances[instances.length - 1];
				result.restarted = instances.length === 2 && instances[0].destroyed;
				result.masterSource = hls.source;
				result.optionValues = Array.from(select.options).map(function(option) { return option.value; });
				result.optionLabels = Array.from(select.options).map(function(option) { return option.textContent; });
				result.visible = select.style.display !== "none";
				hls.subtitleTracks = [{lang:"en"}, {lang:"ja"}];
				hls.handlers.subtitles();
				result.defaultTrack = hls.subtitleTrack;
				result.defaultDisplay = hls.subtitleDisplay;
				select.value = "ja";
				select.dispatchEvent(new Event("change"));
				result.japaneseTrack = hls.subtitleTrack;
				result.japaneseDisplay = hls.subtitleDisplay;
				select.value = "";
				select.dispatchEvent(new Event("change"));
				result.offTrack = hls.subtitleTrack;
				result.offDisplay = hls.subtitleDisplay;
				select.value = "ja";
				select.dispatchEvent(new Event("change"));

				destroyCurrentPlayer();
				result.hiddenAfterOther = select.style.display === "none";
				playHLS("live/subs");
				var resumed = instances[instances.length - 1];
				result.visibleAfterHLS = select.style.display !== "none";
				result.masterOnResume = resumed.source;
				resumed.subtitleTracks = [{lang:"en"}, {lang:"ja"}];
				resumed.handlers.manifest();
				result.resumeTrack = resumed.subtitleTrack;
				result.resumeDisplay = resumed.subtitleDisplay;

				playHLS("live/nosubs");
				var plain = instances[instances.length - 1];
				result.filteredSource = plain.source;
				result.hiddenWithoutSubtitleLanguage = select.style.display === "none";
				closePlayer();
				result.optionsAfterClose = select.options.length;
				result.subtitlesAfterClose = playerSubtitles === null;

				openPlayer("live/subs");
				await new Promise(function(resolve) { setTimeout(resolve, 80); });
				playHLS("live/subs");
				result.loadedMasterSource = instances[instances.length - 1].source;
				return result;
			} finally {
				closePlayer();
				endpoints.http = oldEndpointsHTTP;
				apiFetch = oldApiFetch;
				if (oldHls === undefined) delete window.Hls; else window.Hls = oldHls;
				if (oldMpegts === undefined) delete window.mpegts; else window.mpegts = oldMpegts;
			}
		})()`
		if err := chromedp.Run(browserCtx, chromedp.Evaluate(expression, &probe, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
			return params.WithAwaitPromise(true)
		})); err != nil {
			t.Fatalf("exercise player subtitles: %v", err)
		}
		if !strings.HasSuffix(probe.InitialSource, "/live/subs.m3u8") || !probe.HiddenBeforeLanguages {
			t.Fatalf("HLS started before subtitle languages = %q hidden=%v", probe.InitialSource, probe.HiddenBeforeLanguages)
		}
		if !probe.Restarted || !strings.HasSuffix(probe.MasterSource, "/live/subs/master.m3u8") {
			t.Fatalf("HLS did not restart on master playlist: %#v", probe)
		}
		if len(probe.OptionValues) != 3 || probe.OptionValues[0] != "" || probe.OptionValues[1] != "en" || probe.OptionValues[2] != "ja" {
			t.Fatalf("subtitle option values = %#v", probe.OptionValues)
		}
		if probe.OptionLabels[0] != "Subtitles off" || probe.OptionLabels[1] == "" || probe.OptionLabels[2] == "" {
			t.Fatalf("subtitle option labels = %#v", probe.OptionLabels)
		}
		if !probe.Visible {
			t.Fatal("subtitle selector must be visible once languages are loaded for HLS")
		}
		if probe.DefaultTrack != -1 || probe.DefaultDisplay {
			t.Fatalf("default subtitle selection = track %d display %v, want off", probe.DefaultTrack, probe.DefaultDisplay)
		}
		if probe.JapaneseTrack != 1 || !probe.JapaneseDisplay {
			t.Fatalf("Japanese selection = track %d display %v, want track 1 shown", probe.JapaneseTrack, probe.JapaneseDisplay)
		}
		if probe.OffTrack != -1 || probe.OffDisplay {
			t.Fatalf("subtitles off selection = track %d display %v, want off", probe.OffTrack, probe.OffDisplay)
		}
		if !probe.HiddenAfterOther || !probe.VisibleAfterHLS || !strings.HasSuffix(probe.MasterOnResume, "/live/subs/master.m3u8") {
			t.Fatalf("subtitle selector after protocol change = %#v", probe)
		}
		if probe.ResumeTrack != 1 || !probe.ResumeDisplay {
			t.Fatalf("selection after HLS resume = track %d display %v, want track 1 shown", probe.ResumeTrack, probe.ResumeDisplay)
		}
		if !strings.HasSuffix(probe.FilteredSource, "/live/nosubs.m3u8") || !probe.HiddenWithoutSubtitleLanguage {
			t.Fatalf("stream without subtitle languages = %q hidden=%v", probe.FilteredSource, probe.HiddenWithoutSubtitleLanguage)
		}
		if probe.OptionsAfterClose != 0 || !probe.SubtitlesAfterClose {
			t.Fatalf("close player subtitle state = options %d cleared %v", probe.OptionsAfterClose, probe.SubtitlesAfterClose)
		}
		if !strings.HasSuffix(probe.LoadedMasterSource, "/live/subs/master.m3u8") {
			t.Fatalf("HLS started after subtitle load = %q, want master playlist", probe.LoadedMasterSource)
		}
	})
}

func TestConsoleNativeHLSSubtitleTrackSelection(t *testing.T) {
	withConsoleBrowser(t, func(browserCtx context.Context) {
		var probe struct {
			Source   string   `json:"source"`
			Visible  bool     `json:"visible"`
			AfterJA  []string `json:"afterJA"`
			AfterEN  []string `json:"afterEN"`
			AfterOff []string `json:"afterOff"`
		}
		expression := `(async function() {
			var oldHls = window.Hls, oldApiFetch = apiFetch, oldEndpointsHTTP = endpoints.http;
			var oldCanPlayType = HTMLMediaElement.prototype.canPlayType;
			var video = document.getElementById("player-video");
			var fakeTracks = [
				{kind:"subtitles", language:"en", mode:"showing"},
				{kind:"subtitles", language:"ja", mode:"disabled"},
				{kind:"chapters", language:"en", mode:"disabled"}
			];
			var result = {};
			try {
				window.Hls = {isSupported: function() { return false; }, Events: {}};
				HTMLMediaElement.prototype.canPlayType = function(type) { return type === "application/vnd.apple.mpegurl" ? "maybe" : ""; };
				Object.defineProperty(video, "textTracks", {configurable:true, get:function() { return fakeTracks; }});
				apiFetch = function(path) {
					if (String(path) === "/api/v1/subtitles/live/native") return Promise.resolve({stream_key:"live/native", language:"en", languages:["en","ja"], cues:[]});
					return Promise.resolve({});
				};
				endpoints.http = location.host;
				streamMedia["live/native"] = {video_codec:"H264", audio_codec:"AAC"};
				loadPlayerSubtitles("live/native");
				await new Promise(function(resolve) { setTimeout(resolve, 60); });
				playHLS("live/native");
				var select = document.getElementById("player-subtitle-track");
				result.source = video.src;
				result.visible = select.style.display !== "none";
				select.value = "ja";
				select.dispatchEvent(new Event("change"));
				result.afterJA = fakeTracks.map(function(track) { return track.mode; });
				select.value = "en";
				select.dispatchEvent(new Event("change"));
				result.afterEN = fakeTracks.map(function(track) { return track.mode; });
				select.value = "";
				select.dispatchEvent(new Event("change"));
				result.afterOff = fakeTracks.map(function(track) { return track.mode; });
				return result;
			} finally {
				closePlayer();
				delete video.textTracks;
				HTMLMediaElement.prototype.canPlayType = oldCanPlayType;
				endpoints.http = oldEndpointsHTTP;
				apiFetch = oldApiFetch;
				if (oldHls === undefined) delete window.Hls; else window.Hls = oldHls;
			}
		})()`
		if err := chromedp.Run(browserCtx, chromedp.Evaluate(expression, &probe, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
			return params.WithAwaitPromise(true)
		})); err != nil {
			t.Fatalf("exercise native HLS subtitles: %v", err)
		}
		if !strings.HasSuffix(probe.Source, "/live/native/master.m3u8") || !probe.Visible {
			t.Fatalf("native HLS source = %q visible=%v", probe.Source, probe.Visible)
		}
		if strings.Join(probe.AfterJA, ",") != "disabled,showing,disabled" {
			t.Fatalf("native subtitle modes after ja = %v", probe.AfterJA)
		}
		if strings.Join(probe.AfterEN, ",") != "showing,disabled,disabled" {
			t.Fatalf("native subtitle modes after en = %v", probe.AfterEN)
		}
		if strings.Join(probe.AfterOff, ",") != "disabled,disabled,disabled" {
			t.Fatalf("native subtitle modes after off = %v", probe.AfterOff)
		}
	})
}

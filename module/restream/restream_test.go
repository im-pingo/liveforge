package restream

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func TestNewStreamInfoSplitsDubCompanion(t *testing.T) {
	cases := []struct {
		name        string
		key         string
		suffix      string
		primaryKey  string
		primaryName string
		lang        string
	}{
		{name: "primary", key: "live/demo", suffix: "@dub-", primaryKey: "live/demo", primaryName: "demo"},
		{name: "dub", key: "live/demo@dub-ja", suffix: "@dub-", primaryKey: "live/demo", primaryName: "demo", lang: "ja"},
		{name: "dub region", key: "live/demo@dub-pt-BR", suffix: "@dub-", primaryKey: "live/demo", primaryName: "demo", lang: "pt-BR"},
		{name: "non canonical not split", key: "live/demo@dub-ja-jp", suffix: "@dub-", primaryKey: "live/demo@dub-ja-jp", primaryName: "demo@dub-ja-jp"},
		{name: "und not split", key: "live/demo@dub-und", suffix: "@dub-", primaryKey: "live/demo@dub-und", primaryName: "demo@dub-und"},
		{name: "custom suffix", key: "live/demo@ai-fr", suffix: "@ai-", primaryKey: "live/demo", primaryName: "demo", lang: "fr"},
		{name: "wrong suffix", key: "live/demo@dub-ja", suffix: "@ai-", primaryKey: "live/demo@dub-ja", primaryName: "demo@dub-ja"},
		{name: "nested key", key: "live/room/cam@dub-en", suffix: "@dub-", primaryKey: "live/room/cam", primaryName: "room/cam", lang: "en"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info := newStreamInfo(tc.key, tc.suffix)
			if info.primaryKey != tc.primaryKey || info.primaryName != tc.primaryName || info.lang != tc.lang {
				t.Fatalf("info = %+v, want primaryKey=%q primaryName=%q lang=%q",
					info, tc.primaryKey, tc.primaryName, tc.lang)
			}
		})
	}
}

func TestExpandTemplate(t *testing.T) {
	primary := newStreamInfo("live/demo", "@dub-")
	dub := newStreamInfo("live/demo@dub-ja", "@dub-")
	cases := []struct {
		name     string
		template string
		info     streamInfo
		want     string
	}{
		{name: "stream", template: "rtmp://host/live/{stream}", info: primary, want: "rtmp://host/live/demo"},
		{name: "key", template: "srt://host:6000?streamid={key}", info: primary, want: "srt://host:6000?streamid=live/demo"},
		{name: "primary and lang", template: "rtmp://host/dub/{primary}-{lang}", info: dub, want: "rtmp://host/dub/demo-ja"},
		{name: "stream keeps dub suffix", template: "rtmp://host/live/{stream}", info: dub, want: "rtmp://host/live/demo@dub-ja"},
		{name: "append when no placeholder", template: "rtmp://host/live", info: primary, want: "rtmp://host/live/demo"},
		{name: "append trims slash", template: "rtmp://host/live/", info: primary, want: "rtmp://host/live/demo"},
		{name: "append before query", template: "rtmp://host/live?token=x", info: primary, want: "rtmp://host/live/demo?token=x"},
		{name: "nested stream name", template: "rtmp://host/live/{stream}", info: newStreamInfo("live/room/cam", "@dub-"), want: "rtmp://host/live/room/cam"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := expandTemplate(tc.template, tc.info); got != tc.want {
				t.Fatalf("expandTemplate(%q) = %q, want %q", tc.template, got, tc.want)
			}
		})
	}
}

func TestDestinationPrimaryURLPresets(t *testing.T) {
	cases := []struct {
		name string
		dest destination
		want string
	}{
		{
			name: "youtube",
			dest: destination{preset: config.RestreamPresetYouTube, streamKey: "KEY"},
			want: "rtmps://a.rtmp.youtube.com/live2/KEY",
		},
		{
			name: "twitch",
			dest: destination{preset: config.RestreamPresetTwitch, streamKey: "KEY"},
			want: "rtmps://live-api-s.twitch.com:443/app/KEY",
		},
		{
			name: "facebook",
			dest: destination{preset: config.RestreamPresetFacebook, streamKey: "KEY"},
			want: "rtmps://live-api-s.facebook.com:443/rtmp/KEY",
		},
		{
			name: "preset override",
			dest: destination{preset: config.RestreamPresetYouTube, url: "rtmps://ingest.example.com/live/", streamKey: "KEY"},
			want: "rtmps://ingest.example.com/live/KEY",
		},
		{
			name: "custom",
			dest: destination{preset: config.RestreamPresetCustom, url: "rtmp://host/live/{stream}"},
			want: "rtmp://host/live/probe",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info := streamInfo{key: "live/probe", name: "probe", primaryKey: "live/probe", primaryName: "probe", lang: "ja"}
			if got := tc.dest.primaryURL(info); got != tc.want {
				t.Fatalf("primaryURL = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDestinationMatches(t *testing.T) {
	enabled := true
	disabled := false
	cfg := &config.RestreamConfig{
		StreamPattern: "live/*",
		Destinations: []config.RestreamDestinationConfig{
			{Name: "primary", URL: "rtmp://host/live/{stream}"},
			{Name: "events", URL: "rtmp://host/events/{stream}", StreamPattern: "live/events/*"},
			{Name: "off", URL: "rtmp://host/live/{stream}", Enabled: &disabled},
			{Name: "dub-ja", URL: "rtmp://host/dub/{primary}-{lang}", Dub: "ja"},
			{Name: "dub-en", URL: "rtmp://host/dub/{primary}-{lang}", Dub: "en", Enabled: &enabled},
		},
	}
	dests := compileDestinations(cfg)
	byName := map[string]*destination{}
	for _, d := range dests {
		byName[d.name] = d
	}

	cases := []struct {
		dest string
		key  string
		want bool
	}{
		{"primary", "live/demo", true},
		{"primary", "other/demo", false},
		{"primary", "live/demo@dub-ja", false},
		{"events", "live/events/a", true},
		{"events", "live/other", false},
		{"off", "live/demo", false},
		{"dub-ja", "live/demo@dub-ja", true},
		{"dub-ja", "live/demo@dub-en", false},
		{"dub-ja", "live/demo", false},
		{"dub-en", "live/demo@dub-en", true},
		{"dub-en", "other/demo@dub-en", false},
	}
	for _, tc := range cases {
		info := newStreamInfo(tc.key, defaultDubSuffix)
		if got := byName[tc.dest].matches(info); got != tc.want {
			t.Errorf("matches(%s, %s) = %v, want %v", tc.dest, tc.key, got, tc.want)
		}
	}
}

func TestDestinationTargetsIncludeBackups(t *testing.T) {
	cfg := &config.RestreamConfig{
		Destinations: []config.RestreamDestinationConfig{{
			Name:          "multi",
			URL:           "rtmp://primary.example.com/live/{stream}",
			BackupURLs:    []string{"rtmp://backup1.example.com/live/{stream}", "srt://backup2.example.com:6000?streamid={key}"},
			FailoverAfter: 2,
		}},
	}
	dest := compileDestinations(cfg)[0]
	got := dest.targetURLs(newStreamInfo("live/demo", defaultDubSuffix))
	want := []string{
		"rtmp://primary.example.com/live/demo",
		"rtmp://backup1.example.com/live/demo",
		"srt://backup2.example.com:6000?streamid=live/demo",
	}
	if len(got) != len(want) {
		t.Fatalf("targets = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("targets[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if dest.failoverAfter != 2 {
		t.Fatalf("failoverAfter = %d, want 2", dest.failoverAfter)
	}
}

func TestCompileDestinationsDefaults(t *testing.T) {
	cfg := &config.RestreamConfig{
		StreamPattern: "live/*",
		Destinations: []config.RestreamDestinationConfig{
			{Name: "a", URL: "rtmp://host/live/{stream}"},
			{Name: "b", Preset: "YouTube", StreamKey: "KEY", URL: "rtmps://host/live"},
			{Name: "c", URL: "rtmp://host/live/{stream}", Dub: "ja"},
		},
	}
	dests := compileDestinations(cfg)
	if dests[0].preset != config.RestreamPresetCustom || dests[0].pattern != "live/*" || dests[0].failoverAfter != 3 || !dests[0].enabled {
		t.Fatalf("defaults = %+v", dests[0])
	}
	if dests[1].preset != config.RestreamPresetYouTube || dests[1].pattern != "live/*" {
		t.Fatalf("preset normalized = %+v", dests[1])
	}
	if dests[2].dub != "ja" {
		t.Fatalf("dub = %q, want ja", dests[2].dub)
	}
}

func TestRedactEndpoint(t *testing.T) {
	cases := map[string]string{ // #nosec G101 -- synthetic endpoint strings verify redaction.
		"rtmps://a.rtmp.youtube.com/live2/SECRET":       "rtmps://a.rtmp.youtube.com/***",
		"rtmp://user:pass@host:1935/live/key?token=abc": "rtmp://host:1935/***",
		"srt://ingest.example.com:6000?streamid=SECRET": "srt://ingest.example.com:6000/***",
		"not a url":                      "",
		"rtmp://host/live/demo#fragment": "rtmp://host/***",
		"rtmps://live-api-s.twitch.com:443/app/live_123": "rtmps://live-api-s.twitch.com:443/***",
	}
	for raw, want := range cases {
		if got := redactEndpoint(raw); got != want {
			t.Errorf("redactEndpoint(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestProtocolOf(t *testing.T) {
	cases := map[string]string{
		"rtmp://host/live/a":  "rtmp",
		"rtmps://host/live/a": "rtmps",
		"srt://host:6000/a":   "srt",
		"http://host/live/a":  "",
		"":                    "",
		"RTMPS://host/live/a": "",
	}
	for raw, want := range cases {
		if got := protocolOf(raw); got != want {
			t.Errorf("protocolOf(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestSanitizeErrorRemovesSecrets(t *testing.T) {
	dest := &destination{name: "yt", streamKey: "SUPER-SECRET"}
	p := &destinationPush{
		dest:      dest,
		streamKey: "live/private",
		targets:   []string{"rtmps://a.rtmp.youtube.com/live2/SUPER-SECRET"},
	}
	err := errors.New("dial rtmps://a.rtmp.youtube.com/live2/SUPER-SECRET failed for live/private (key SUPER-SECRET)")
	got := p.sanitizeError(err)
	if strings.Contains(got, "SUPER-SECRET") || strings.Contains(got, "live/private") {
		t.Fatalf("sanitized error leaks secret: %q", got)
	}
	if !strings.Contains(got, "rtmps://a.rtmp.youtube.com/***") {
		t.Fatalf("sanitized error = %q, want redacted endpoint", got)
	}
	long := errors.New(strings.Repeat("x", 600))
	if got := p.sanitizeError(long); len(got) != 512 {
		t.Fatalf("long error length = %d, want 512", len(got))
	}
	if got := p.sanitizeError(nil); got != "" {
		t.Fatalf("nil error = %q, want empty", got)
	}
}

func TestDestinationProtocolAndTransportSelection(t *testing.T) {
	cfg := &config.RestreamConfig{
		Enabled: true,
		Destinations: []config.RestreamDestinationConfig{
			{Name: "rtmp-dest", URL: "rtmp://host/live/{stream}"},
			{Name: "rtmps-dest", URL: "rtmps://host/live/{stream}"},
			{Name: "srt-dest", URL: "srt://host:6000?streamid={stream}"},
		},
	}
	want := map[string]string{"rtmp-dest": "rtmp", "rtmps-dest": "rtmps", "srt-dest": "srt"}
	for _, d := range compileDestinations(cfg) {
		if got := d.protocol(); got != want[d.name] {
			t.Fatalf("protocol(%s) = %q, want %q", d.name, got, want[d.name])
		}
	}
	server := core.NewServer(config.Defaults())
	m := newManager(server, cfg, nil)
	for _, protocol := range []string{"rtmp", "rtmps", "srt"} {
		if m.transportFor(protocol) == nil {
			t.Fatalf("transportFor(%q) = nil", protocol)
		}
	}
	if m.transportFor("http") != nil {
		t.Fatal("transportFor(http) must be nil")
	}
}

func TestManagerResolveDestinationsLimit(t *testing.T) {
	cfg := &config.RestreamConfig{
		Enabled:                  true,
		StreamPattern:            "live/*",
		MaxDestinationsPerStream: 2,
		RetryInterval:            time.Second,
		RetryMaxInterval:         time.Second,
		Destinations: []config.RestreamDestinationConfig{
			{Name: "one", URL: "rtmp://host1/live/{stream}"},
			{Name: "two", URL: "rtmp://host2/live/{stream}"},
			{Name: "three", URL: "rtmp://host3/live/{stream}"},
			{Name: "other", URL: "rtmp://host4/other/{stream}", StreamPattern: "other/*"},
		},
	}
	m := &Manager{
		maxPerStream: 2,
		suffix:       defaultDubSuffix,
		destinations: compileDestinations(cfg),
	}
	got := m.resolveDestinations("live/demo")
	if len(got) != 2 || got[0].name != "one" || got[1].name != "two" {
		t.Fatalf("resolved = %v, want one and two", destNames(got))
	}
	if got := m.resolveDestinations("other/demo"); len(got) != 1 || got[0].name != "other" {
		t.Fatalf("resolved other = %v, want other", destNames(got))
	}
}

func destNames(dests []*destination) []string {
	out := make([]string, 0, len(dests))
	for _, d := range dests {
		out = append(out, d.name)
	}
	return out
}

package cluster

import (
	"strings"
	"testing"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func TestRelayTagVerification(t *testing.T) {
	tag := relayTag("secret", core.ClusterRelayRolePublish, "live/camera")
	if tag == "" || len(tag) != 32 {
		t.Fatalf("relayTag = %q, want a 32-character hex digest", tag)
	}
	if tag != relayTag("secret", core.ClusterRelayRolePublish, "live/camera") {
		t.Fatal("relayTag is not deterministic")
	}
	if !verifyRelayTag("secret", core.ClusterRelayRolePublish, "live/camera", tag) {
		t.Fatal("verifyRelayTag rejected a valid tag")
	}
	if verifyRelayTag("other", core.ClusterRelayRolePublish, "live/camera", tag) {
		t.Fatal("verifyRelayTag accepted a tag from another token")
	}
	if verifyRelayTag("secret", core.ClusterRelayRolePublish, "live/other", tag) {
		t.Fatal("verifyRelayTag accepted a tag for another stream")
	}
	if verifyRelayTag("secret", core.ClusterRelayRolePublish, "live/camera", "deadbeef") {
		t.Fatal("verifyRelayTag accepted a forged tag")
	}
	// Publish and play markers use separate HMAC domains, so a marker
	// sniffed from a play leg cannot be replayed as a publish or vice versa.
	play := relayTag("secret", core.ClusterRelayRolePlay, "live/camera")
	if play == "" || play == tag {
		t.Fatalf("play tag = %q, want a distinct marker", play)
	}
	if verifyRelayTag("secret", core.ClusterRelayRolePublish, "live/camera", play) {
		t.Fatal("verifyRelayTag accepted a play tag as a publish marker")
	}
	if verifyRelayTag("secret", core.ClusterRelayRolePlay, "live/camera", tag) {
		t.Fatal("verifyRelayTag accepted a publish tag as a play marker")
	}
	if relayTag("", core.ClusterRelayRolePublish, "live/camera") != "" || verifyRelayTag("", core.ClusterRelayRolePublish, "live/camera", tag) {
		t.Fatal("an empty relay token must disable tagging and verification")
	}
	if relayTag("secret", "", "live/camera") != "" || relayTag("secret", "other", "live/camera") != "" {
		t.Fatal("an unknown relay role must disable tagging")
	}
}

func TestMarkRelayStreamName(t *testing.T) {
	marked := markRelayStreamName("camera", "secret", core.ClusterRelayRolePublish, "live/camera")
	if !strings.HasPrefix(marked, "camera?cluster_relay=") {
		t.Fatalf("marked stream name = %q", marked)
	}
	if got := markRelayStreamName("camera", "", core.ClusterRelayRolePublish, "live/camera"); got != "camera" {
		t.Fatalf("unmarked stream name = %q, want the original", got)
	}
}

func TestMarkRelayPublishMarksOnlyVerifiedRelays(t *testing.T) {
	cfg := config.Defaults()
	cfg.Cluster.RelayToken = "secret"
	server := core.NewServer(cfg)
	m := &Module{server: server}

	tag := relayTag("secret", core.ClusterRelayRolePublish, "live/camera")
	ctx := &core.EventContext{StreamKey: "live/camera", Params: map[string]string{relayTagField: tag}}
	if err := m.markRelayPublish(ctx); err != nil {
		t.Fatalf("markRelayPublish: %v", err)
	}
	if relay, ok := ctx.Extra["cluster_relay"].(bool); !ok || !relay {
		t.Fatalf("extra = %+v, want cluster_relay=true", ctx.Extra)
	}

	// A publish marker must not authorize a play leg.
	playTag := relayTag("secret", core.ClusterRelayRolePlay, "live/camera")
	playCtx := &core.EventContext{StreamKey: "live/camera", Params: map[string]string{relayTagField: playTag}}
	if err := m.markRelayPublish(playCtx); err != nil {
		t.Fatalf("markRelayPublish: %v", err)
	}
	if playCtx.Extra != nil {
		t.Fatalf("play marker marked as publish: %+v", playCtx.Extra)
	}
	// ...nor may a play marker authorize a publish.
	replay := &core.EventContext{StreamKey: "live/camera", Params: map[string]string{relayTagField: playTag}}
	if err := m.markRelayPlay(replay); err != nil {
		t.Fatalf("markRelayPlay: %v", err)
	}
	if relay, ok := replay.Extra["cluster_relay"].(bool); !ok || !relay {
		t.Fatalf("play extra = %+v, want cluster_relay=true", replay.Extra)
	}
	crossPlay := &core.EventContext{StreamKey: "live/camera", Params: map[string]string{relayTagField: tag}}
	if err := m.markRelayPlay(crossPlay); err != nil {
		t.Fatalf("markRelayPlay: %v", err)
	}
	if crossPlay.Extra != nil {
		t.Fatalf("publish marker marked as play: %+v", crossPlay.Extra)
	}

	forged := &core.EventContext{StreamKey: "live/camera", Params: map[string]string{relayTagField: "deadbeef"}}
	if err := m.markRelayPublish(forged); err != nil {
		t.Fatalf("markRelayPublish: %v", err)
	}
	if forged.Extra != nil {
		t.Fatalf("forged relay was marked: %+v", forged.Extra)
	}

	unconfigured := core.NewServer(config.Defaults())
	plain := &Module{server: unconfigured}
	noToken := &core.EventContext{StreamKey: "live/camera", Params: map[string]string{relayTagField: tag}}
	if err := plain.markRelayPublish(noToken); err != nil {
		t.Fatalf("markRelayPublish: %v", err)
	}
	if noToken.Extra != nil {
		t.Fatalf("relay was marked without a relay token: %+v", noToken.Extra)
	}
}

func TestMarkRelaySRTURL(t *testing.T) {
	marked := markRelaySRTURL("srt://10.0.0.2:6000/live/camera", "secret", core.ClusterRelayRolePublish, "live/camera")
	if !strings.HasPrefix(marked, "srt://10.0.0.2:6000/live/camera?cluster_relay=") {
		t.Fatalf("marked SRT URL = %q", marked)
	}
	addr, streamID, err := parseSRTURL(marked)
	if err != nil {
		t.Fatal(err)
	}
	tag := relayTag("secret", core.ClusterRelayRolePublish, "live/camera")
	if addr != "10.0.0.2:6000" || streamID != "/live/camera?cluster_relay="+tag {
		t.Fatalf("parsed addr=%q streamID=%q", addr, streamID)
	}
	withQuery := markRelaySRTURL("srt://10.0.0.2:6000?streamid=/live/camera", "secret", core.ClusterRelayRolePublish, "live/camera")
	if !strings.Contains(withQuery, "&cluster_relay=") {
		t.Fatalf("marker not appended to existing query: %q", withQuery)
	}
	if got := markRelaySRTURL("srt://10.0.0.2:6000/live/camera", "", core.ClusterRelayRolePublish, "live/camera"); got != "srt://10.0.0.2:6000/live/camera" {
		t.Fatalf("unmarked SRT URL = %q", got)
	}
}

func TestOriginPullURLCarriesRelayMarker(t *testing.T) {
	op := &OriginPull{streamKey: "live/camera", relayToken: "secret"}
	// Origin pulls are play legs on the origin node.
	tag := relayTag("secret", core.ClusterRelayRolePlay, "live/camera")
	if got := op.pullURL("rtmp://origin:1935/live"); got != "rtmp://origin:1935/live/live/camera?cluster_relay="+tag {
		t.Fatalf("RTMP pull URL = %q", got)
	}
	if got := op.pullURL("srt://origin:6000"); got != "srt://origin:6000/live/camera?cluster_relay="+tag {
		t.Fatalf("SRT pull URL = %q", got)
	}
	if got := op.pullURL("rtsp://origin:554"); got != "rtsp://origin:554/live/camera" {
		t.Fatalf("RTSP pull URL = %q", got)
	}
	plain := &OriginPull{streamKey: "live/camera"}
	if got := plain.pullURL("rtmp://origin:1935/live"); got != "rtmp://origin:1935/live/live/camera" {
		t.Fatalf("unmarked RTMP pull URL = %q", got)
	}
}

func TestStatusEndpointDropsRelayMarker(t *testing.T) {
	marked := markRelaySRTURL("srt://10.0.0.2:6000/live/camera", "secret", core.ClusterRelayRolePublish, "live/camera")
	if got := statusEndpoint(marked); strings.Contains(got, "cluster_relay") {
		t.Fatalf("status endpoint leaks the marker: %q", got)
	}
}

func TestRelayMarkerHooksCoverPublishAndSubscribe(t *testing.T) {
	cfg := config.Defaults()
	cfg.Cluster.Forward.Enabled = true
	cfg.Cluster.RelayToken = "secret"
	server := core.NewServer(cfg)
	m := NewModule()
	if err := m.Init(server); err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	for _, hook := range m.Hooks() {
		server.GetEventBus().Register(hook)
	}
	for _, tc := range []struct {
		event core.EventType
		role  string
	}{
		{core.EventPublish, core.ClusterRelayRolePublish},
		{core.EventSubscribe, core.ClusterRelayRolePlay},
	} {
		tag := relayTag("secret", tc.role, "live/camera")
		ctx := &core.EventContext{StreamKey: "live/camera", Params: map[string]string{relayTagField: tag}}
		if err := server.GetEventBus().EmitSync(tc.event, ctx); err != nil {
			t.Fatal(err)
		}
		if !core.IsClusterRelayEvent(ctx) {
			t.Fatalf("event %v with a %s marker was not marked as a cluster relay", tc.event, tc.role)
		}
		// The other role's marker is not accepted for this event.
		otherRole := core.ClusterRelayRolePlay
		if tc.role == core.ClusterRelayRolePlay {
			otherRole = core.ClusterRelayRolePublish
		}
		otherTag := relayTag("secret", otherRole, "live/camera")
		cross := &core.EventContext{StreamKey: "live/camera", Params: map[string]string{relayTagField: otherTag}}
		if err := server.GetEventBus().EmitSync(tc.event, cross); err != nil {
			t.Fatal(err)
		}
		if core.IsClusterRelayEvent(cross) {
			t.Fatalf("event %v accepted a %s marker", tc.event, otherRole)
		}
	}
}

func TestRelayMarkersAreNotLeakedByParseErrors(t *testing.T) {
	// A single-segment stream name fails parseRTMPURL, and the error is logged
	// by "origin pull failed": it must not carry the marked URL.
	marked := markRelayStreamName("single", "secret", core.ClusterRelayRolePlay, "single")
	_, _, _, err := parseRTMPURL("rtmp://origin:1935/" + marked)
	if err == nil {
		t.Fatal("expected a parse error for a single-segment stream name")
	}
	if strings.Contains(err.Error(), "cluster_relay") || strings.Contains(err.Error(), marked) {
		t.Fatalf("parseRTMPURL error leaks the relay marker: %v", err)
	}

	// url.Parse errors embed the raw URL; parseSRTURL must not propagate it.
	tag := relayTag("secret", core.ClusterRelayRolePlay, "live/camera")
	if _, _, err := parseSRTURL("srt://origin:6000/live/ca%zzmer?cluster_relay=" + tag); err == nil {
		t.Fatal("expected a parse error for an invalid URL escape")
	} else if strings.Contains(err.Error(), "cluster_relay") || strings.Contains(err.Error(), tag) {
		t.Fatalf("parseSRTURL error leaks the relay marker: %v", err)
	}
}

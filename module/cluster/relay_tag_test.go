package cluster

import (
	"strings"
	"testing"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func TestRelayTagVerification(t *testing.T) {
	tag := relayTag("secret", "live/camera")
	if tag == "" || len(tag) != 32 {
		t.Fatalf("relayTag = %q, want a 32-character hex digest", tag)
	}
	if tag != relayTag("secret", "live/camera") {
		t.Fatal("relayTag is not deterministic")
	}
	if !verifyRelayTag("secret", "live/camera", tag) {
		t.Fatal("verifyRelayTag rejected a valid tag")
	}
	if verifyRelayTag("other", "live/camera", tag) {
		t.Fatal("verifyRelayTag accepted a tag from another token")
	}
	if verifyRelayTag("secret", "live/other", tag) {
		t.Fatal("verifyRelayTag accepted a tag for another stream")
	}
	if verifyRelayTag("secret", "live/camera", "deadbeef") {
		t.Fatal("verifyRelayTag accepted a forged tag")
	}
	if relayTag("", "live/camera") != "" || verifyRelayTag("", "live/camera", tag) {
		t.Fatal("an empty relay token must disable tagging and verification")
	}
}

func TestMarkRelayStreamName(t *testing.T) {
	marked := markRelayStreamName("camera", "secret", "live/camera")
	if !strings.HasPrefix(marked, "camera?cluster_relay=") {
		t.Fatalf("marked stream name = %q", marked)
	}
	if got := markRelayStreamName("camera", "", "live/camera"); got != "camera" {
		t.Fatalf("unmarked stream name = %q, want the original", got)
	}
}

func TestMarkRelayPublishMarksOnlyVerifiedRelays(t *testing.T) {
	cfg := config.Defaults()
	cfg.Cluster.RelayToken = "secret"
	server := core.NewServer(cfg)
	m := &Module{server: server}

	tag := relayTag("secret", "live/camera")
	ctx := &core.EventContext{StreamKey: "live/camera", Params: map[string]string{relayTagField: tag}}
	if err := m.markRelayPublish(ctx); err != nil {
		t.Fatalf("markRelayPublish: %v", err)
	}
	if relay, ok := ctx.Extra["cluster_relay"].(bool); !ok || !relay {
		t.Fatalf("extra = %+v, want cluster_relay=true", ctx.Extra)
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

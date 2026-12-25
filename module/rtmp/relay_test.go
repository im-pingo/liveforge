package rtmp

import (
	"io"
	"net"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

// registerRelayMarker stands in for the cluster module, which verifies the
// relay tag in a synchronous hook and marks the event context.
func registerRelayMarker(bus *core.EventBus, event core.EventType) {
	bus.Register(core.HookRegistration{Event: event, Mode: core.HookSync, Priority: 5, Handler: func(ctx *core.EventContext) error {
		if ctx.Params["cluster_relay"] == "verified" {
			ctx.Extra = map[string]any{core.ExtraClusterRelay: true}
		}
		return nil
	}})
}

func newRelayTestHandler(t *testing.T, hub *core.StreamHub, bus *core.EventBus) *Handler {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() {
		_ = clientConn.Close()
		_ = serverConn.Close()
	})
	go func() { _, _ = io.Copy(io.Discard, clientConn) }()
	handler := NewHandler(serverConn, hub, bus, 4096, nil)
	handler.app = "live"
	t.Cleanup(handler.cleanup)
	return handler
}

func TestRTMPMarkedPublishIsClusterRelay(t *testing.T) {
	for _, tc := range []struct {
		name  string
		relay bool
	}{
		{name: "relayed?cluster_relay=verified", relay: true},
		{name: "direct", relay: false},
		{name: "forged?cluster_relay=forged", relay: false},
	} {
		hub, bus := newTestHub()
		registerRelayMarker(bus, core.EventPublish)
		handler := newRelayTestHandler(t, hub, bus)
		if err := handler.onPublish([]any{"publish", float64(0), nil, tc.name}); err != nil {
			t.Fatalf("onPublish(%q): %v", tc.name, err)
		}
		if handler.publisher == nil {
			t.Fatalf("onPublish(%q) kept no publisher", tc.name)
		}
		if got := core.IsRelayPublisher(handler.publisher); got != tc.relay {
			t.Fatalf("onPublish(%q) relay = %v, want %v", tc.name, got, tc.relay)
		}
	}
}

func TestRTMPMarkedPlayIsCountedAsRelayLeg(t *testing.T) {
	for _, tc := range []struct {
		name  string
		label string
	}{
		{name: "relayleg?cluster_relay=verified", label: core.RelaySubscriberProtocol("rtmp")},
		{name: "relayleg", label: "rtmp"},
	} {
		hub, bus := newTestHub()
		registerRelayMarker(bus, core.EventSubscribe)
		stream, err := hub.GetOrCreate("live/relayleg")
		if err != nil {
			t.Fatal(err)
		}
		if err := stream.SetPublisher(lifecyclePublisher{}); err != nil {
			t.Fatal(err)
		}
		stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x01, 0x64}))
		handler := newRelayTestHandler(t, hub, bus)
		if err := handler.onPlay([]any{"play", float64(0), nil, tc.name}); err != nil {
			t.Fatalf("onPlay(%q): %v", tc.name, err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for stream.Subscribers()[tc.label] != 1 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if got := stream.Subscribers(); got[tc.label] != 1 || len(got) != 1 {
			t.Fatalf("onPlay(%q) subscriber labels = %v, want only %q", tc.name, got, tc.label)
		}
	}
}

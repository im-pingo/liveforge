package srt

import (
	"testing"
	"time"

	gosrt "github.com/datarhei/gosrt"
	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

func TestStreamIDParams(t *testing.T) {
	tests := []struct {
		streamID string
		want     map[string]string
	}{
		{"publish:/live/cam?cluster_relay=abc", map[string]string{"cluster_relay": "abc"}},
		{"subscribe:/live/cam?token=t&cluster_relay=abc", map[string]string{"token": "t", "cluster_relay": "abc"}},
		{"publish:/live/cam", nil},
		{"#!::r=live/cam,m=publish", nil},
		{"/live/cam?cluster_relay=abc", nil},
	}
	for _, tt := range tests {
		got := streamIDParams(tt.streamID)
		if len(got) != len(tt.want) {
			t.Fatalf("streamIDParams(%q) = %v, want %v", tt.streamID, got, tt.want)
		}
		for key, value := range tt.want {
			if got[key] != value {
				t.Fatalf("streamIDParams(%q)[%q] = %q, want %q", tt.streamID, key, got[key], value)
			}
		}
	}
	if _, key := parseStreamID("publish:/live/cam?cluster_relay=abc"); key != "live/cam" {
		t.Fatalf("marked stream ID key = %q, want live/cam", key)
	}
}

func TestRelayConnectionMarkersAreConsumedOnceAndExpire(t *testing.T) {
	m := NewModule()
	m.markRelayConnection("conn-a")
	if !m.takeRelayConnection("conn-a") {
		t.Fatal("marked connection was not reported as a relay")
	}
	if m.takeRelayConnection("conn-a") {
		t.Fatal("relay marker was reused")
	}
	if m.takeRelayConnection("conn-unknown") {
		t.Fatal("unmarked connection reported as a relay")
	}
	m.markRelayConnection("conn-expired")
	m.relayMu.Lock()
	m.relayConns["conn-expired"] = time.Now().Add(-time.Second)
	m.relayMu.Unlock()
	if m.takeRelayConnection("conn-expired") {
		t.Fatal("expired relay marker was honored")
	}
	m.markRelayConnection("conn-stale")
	m.relayMu.Lock()
	m.relayConns["conn-stale"] = time.Now().Add(-time.Second)
	m.relayMu.Unlock()
	m.markRelayConnection("conn-fresh")
	m.relayMu.Lock()
	_, staleKept := m.relayConns["conn-stale"]
	m.relayMu.Unlock()
	if staleKept {
		t.Fatal("expired relay markers are not pruned")
	}
}

func TestRelaySubscriberIsLabeledAsClusterLeg(t *testing.T) {
	stream, sub, conn, done := newSRTStartupSubscriber(t, &avframe.MediaInfo{VideoCodec: avframe.CodecH264})
	sub.relay = true
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0, []byte{1, 0x64}))
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 0, 0, []byte{0, 0, 0, 2, 0x65, 1}))
	go startSRTSubscriber(sub, done)
	readSRTWrite(t, conn)
	subscribers := stream.Subscribers()
	if subscribers[core.RelaySubscriberProtocol("srt")] != 1 || subscribers["srt"] != 0 {
		t.Fatalf("relay subscriber labels = %v", subscribers)
	}
}

func TestMarkedSRTPublishIsClusterRelay(t *testing.T) {
	cfg := &config.Config{}
	cfg.SRT.Enabled = true
	cfg.SRT.Listen = "127.0.0.1:16392"
	cfg.SRT.Latency = 120
	cfg.Stream.RingBufferSize = 256

	s := core.NewServer(cfg)
	// Stand-in for the cluster module's verified relay marker hook.
	s.GetEventBus().Register(core.HookRegistration{
		Event: core.EventPublish, Mode: core.HookSync, Priority: 5,
		Handler: func(ctx *core.EventContext) error {
			if ctx.Params["cluster_relay"] == "verified" {
				ctx.Extra = map[string]any{core.ExtraClusterRelay: true}
			}
			return nil
		},
	})
	m := NewModule()
	s.RegisterModule(m)
	if err := m.Init(s); err != nil {
		t.Fatalf("Init error: %v", err)
	}
	defer m.Close()
	time.Sleep(50 * time.Millisecond)

	for _, tc := range []struct {
		key   string
		param string
		relay bool
	}{
		{key: "live/relayed", param: "?cluster_relay=verified", relay: true},
		{key: "live/direct", param: "", relay: false},
	} {
		pubConfig := gosrt.DefaultConfig()
		pubConfig.StreamId = "publish:/" + tc.key + tc.param
		conn, err := gosrt.Dial("srt", "127.0.0.1:16392", pubConfig)
		if err != nil {
			t.Fatalf("Dial publish: %v", err)
		}
		var publisher core.Publisher
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if stream, ok := s.StreamHub().Find(tc.key); ok && stream.Publisher() != nil {
				publisher = stream.Publisher()
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if publisher == nil {
			conn.Close()
			t.Fatalf("publisher for %s was not attached", tc.key)
		}
		if got := core.IsRelayPublisher(publisher); got != tc.relay {
			conn.Close()
			t.Fatalf("%s relay = %v, want %v", tc.key, got, tc.relay)
		}
		conn.Close()
	}
}

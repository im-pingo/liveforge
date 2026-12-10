package sipgateway

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/audiocodec"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

func TestGatewayDialInteractivePublishesRemoteAudio(t *testing.T) {
	sipSvc := &mockSIPService{localAddr: "127.0.0.1:5060", serverID: "test", domain: "test.local"}
	hub := newTestHub()
	bus := core.NewEventBus()
	published := make(chan *core.EventContext, 1)
	stopped := make(chan *core.EventContext, 1)
	bus.Register(core.HookRegistration{
		Event:    core.EventPublish,
		Mode:     core.HookAsync,
		Consumer: "test-interactive-start",
		Handler: func(ctx *core.EventContext) error {
			published <- ctx
			return nil
		},
	})
	bus.Register(core.HookRegistration{
		Event:    core.EventPublishStop,
		Mode:     core.HookAsync,
		Consumer: "test-interactive-stop",
		Handler: func(ctx *core.EventContext) error {
			stopped <- ctx
			return nil
		},
	})
	gw, err := NewGateway(newTestGatewayConfig(t), sipSvc, hub, bus)
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}
	defer gw.Close()

	dialog := &fakeInviteDialog{done: make(chan struct{})}
	close(dialog.done)
	var sentInvite *sip.Request
	gw.sendInvite = func(_ context.Context, req *sip.Request) (inviteDialog, error) {
		sentInvite = req
		dialog.response = sip.NewResponseFromRequest(req, 200, "OK", []byte(testAudioOffer))
		return dialog, nil
	}

	callID, err := gw.DialInteractive(context.Background(), "sip:bob@example.com", "sip/voiceai-test")
	if err != nil {
		t.Fatalf("DialInteractive: %v", err)
	}
	if callID == "" || sentInvite == nil {
		t.Fatal("DialInteractive did not send an INVITE")
	}
	offer := string(sentInvite.Body())
	if !strings.Contains(offer, "PCMA") {
		t.Fatalf("offer SDP = %q, want PCMA", offer)
	}

	call, ok := gw.Call(callID)
	if !ok || call.Direction != "outbound" || call.StreamKey != "sip/voiceai-test" {
		t.Fatalf("call = %+v ok=%v", call, ok)
	}
	stream, ok := hub.Find("sip/voiceai-test")
	if !ok || stream.Publisher() == nil {
		t.Fatal("interactive call did not install a stream publisher")
	}

	select {
	case start := <-published:
		if start.StreamKey != "sip/voiceai-test" || start.Extra["direction"] != "outbound" || start.Extra["call_id"] != callID {
			t.Fatalf("publish event = %+v", start)
		}
	case <-time.After(time.Second):
		t.Fatal("interactive call did not emit EventPublish")
	}

	// Duplex playback: queued audio goes to the remote, remote audio feeds the
	// publisher established by startInbound.
	if !gw.PlayAudio("sip/voiceai-test", make([]byte, 160)) {
		t.Fatal("PlayAudio rejected the interactive call")
	}
	if err := gw.Hangup(callID); err != nil {
		t.Fatalf("Hangup: %v", err)
	}
	select {
	case stop := <-stopped:
		if stop.StreamKey != "sip/voiceai-test" || stop.PublisherID != "sip-"+callID {
			t.Fatalf("publish stop = %+v", stop)
		}
	case <-time.After(time.Second):
		t.Fatal("interactive call Hangup did not emit EventPublishStop")
	}
	if stream.Publisher() != nil {
		t.Fatal("interactive call left its publisher installed")
	}
}

func TestGatewayDialInteractiveRejectsInUseStream(t *testing.T) {
	gw, _, hub := newControlPlaneGateway(t, newTestGatewayConfig(t))
	stream, err := hub.GetOrCreate("sip/busy")
	if err != nil {
		t.Fatal(err)
	}
	publishTestAudio(t, stream, 0)

	if _, err := gw.DialInteractive(context.Background(), "sip:bob@example.com", "sip/busy"); err == nil || !strings.Contains(err.Error(), "already has a publisher") {
		t.Fatalf("DialInteractive error = %v, want stream-in-use", err)
	}
}

func TestGatewayInteractiveCodecsFollowBuild(t *testing.T) {
	cfg := newTestGatewayConfig(t)
	cfg.Codecs = []string{"PCMU", "OPUS", "PCMA", "G722"}
	gw, err := NewGateway(cfg, &mockSIPService{localAddr: "127.0.0.1:5060", serverID: "test", domain: "test.local"}, newTestHub(), core.NewEventBus())
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}
	defer gw.Close()

	codecs := gw.interactiveCodecs()
	got := make([]avframe.CodecType, 0, len(codecs))
	for _, codec := range codecs {
		got = append(got, codec.Codec)
	}
	want := []avframe.CodecType{avframe.CodecG711A, avframe.CodecG711U}
	if audiocodec.FFmpegEnabled() {
		want = []avframe.CodecType{avframe.CodecOpus, avframe.CodecG722, avframe.CodecG711A, avframe.CodecG711U}
	}
	if len(got) != len(want) {
		t.Fatalf("interactive codecs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("interactive codecs = %v, want %v", got, want)
		}
	}
}

func TestGatewayDialInteractiveRequiresSupportedCodec(t *testing.T) {
	cfg := newTestGatewayConfig(t)
	cfg.Codecs = []string{"G729"}
	svc := &mockSIPService{localAddr: "127.0.0.1:5060", serverID: "test", domain: "test.local"}
	gw, err := NewGateway(cfg, svc, newTestHub(), core.NewEventBus())
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}
	defer gw.Close()

	if _, err := gw.DialInteractive(context.Background(), "sip:bob@example.com", "sip/no-codec"); !errors.Is(err, ErrCodecMismatch) {
		t.Fatalf("DialInteractive error = %v, want ErrCodecMismatch", err)
	}
}

//go:build audiocodec

package sipgateway

import (
	"context"
	"strings"
	"testing"

	"github.com/emiago/sipgo/sip"
)

const testOpusAnswer = "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=-\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=audio 49998 RTP/AVP 111\r\na=rtpmap:111 opus/48000/2\r\n"

func TestGatewayDialInteractiveOpus(t *testing.T) {
	cfg := newTestGatewayConfig(t)
	cfg.Codecs = []string{"OPUS"}
	gw, _, hub := newControlPlaneGateway(t, cfg)

	dialog := &fakeInviteDialog{done: make(chan struct{})}
	close(dialog.done)
	var sentInvite *sip.Request
	gw.sendInvite = func(_ context.Context, req *sip.Request) (inviteDialog, error) {
		sentInvite = req
		dialog.response = sip.NewResponseFromRequest(req, 200, "OK", []byte(testOpusAnswer))
		return dialog, nil
	}

	callID, err := gw.DialInteractive(context.Background(), "sip:bob@example.com", "sip/voiceai-opus")
	if err != nil {
		t.Fatalf("DialInteractive: %v", err)
	}
	if sentInvite == nil || !strings.Contains(string(sentInvite.Body()), "opus/48000") {
		t.Fatalf("offer SDP = %q, want an Opus payload", sentInvite.Body())
	}
	call, ok := gw.Call(callID)
	if !ok || !strings.EqualFold(call.Codec, "opus") {
		t.Fatalf("call = %+v ok=%v, want an Opus call", call, ok)
	}
	stream, ok := hub.Find("sip/voiceai-opus")
	if !ok || stream.Publisher() == nil {
		t.Fatal("interactive call did not install a stream publisher")
	}
	if !gw.PlayAudio("sip/voiceai-opus", []byte{0xf8, 0xff, 0xfe}) {
		t.Fatal("PlayAudio rejected the Opus call")
	}
	if err := gw.Hangup(callID); err != nil {
		t.Fatalf("Hangup: %v", err)
	}
}

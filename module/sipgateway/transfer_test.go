package sipgateway

import (
	"context"
	"errors"
	"testing"

	"github.com/emiago/sipgo/sip"
)

func TestGatewayTransferSendsRefer(t *testing.T) {
	gw, svc, _ := newControlPlaneGateway(t, newTestGatewayConfig(t))
	dialog := &fakeInviteDialog{done: make(chan struct{})}
	close(dialog.done)
	gw.sendInvite = func(_ context.Context, req *sip.Request) (inviteDialog, error) {
		dialog.response = sip.NewResponseFromRequest(req, 200, "OK", []byte(testAudioOffer))
		return dialog, nil
	}
	callID, err := gw.DialInteractive(context.Background(), "sip:bob@example.com", "sip/voiceai-refer")
	if err != nil {
		t.Fatalf("DialInteractive: %v", err)
	}

	if err := gw.Transfer(context.Background(), callID, "sip:1002@example.com"); err != nil {
		t.Fatalf("Transfer: %v", err)
	}
	svc.mu.Lock()
	requests := append([]*sip.Request(nil), svc.requests...)
	svc.mu.Unlock()
	if len(requests) != 1 {
		t.Fatalf("sent requests = %d, want 1", len(requests))
	}
	refer := requests[0]
	if refer.Method != sip.REFER {
		t.Fatalf("method = %v, want REFER", refer.Method)
	}
	if header := refer.GetHeader("Refer-To"); header == nil || header.Value() != "<sip:1002@example.com>" {
		t.Fatalf("Refer-To = %v", header)
	}
	if cseq := refer.CSeq(); cseq == nil || cseq.MethodName != sip.REFER {
		t.Fatalf("CSeq = %+v, want REFER", cseq)
	}
	if header := refer.CallID(); header == nil || header.Value() != callID {
		t.Fatalf("Call-ID = %v, want %s", header, callID)
	}

	if err := gw.Transfer(context.Background(), "missing", "sip:1002@example.com"); !errors.Is(err, ErrCallNotFound) {
		t.Fatalf("unknown call error = %v", err)
	}
	if err := gw.Transfer(context.Background(), callID, "bad target"); !errors.Is(err, ErrInvalidTargetURI) {
		t.Fatalf("invalid target error = %v", err)
	}
}

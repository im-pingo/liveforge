package sipgateway

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/im-pingo/liveforge/core"
	sipmod "github.com/im-pingo/liveforge/module/sip"
)

func newDTMFGateway(t *testing.T) (*Gateway, *mockSIPService, chan *core.EventContext) {
	t.Helper()
	sipSvc := &mockSIPService{localAddr: "127.0.0.1:5060", serverID: "test", domain: "test.local"}
	bus := core.NewEventBus()
	events := make(chan *core.EventContext, 2)
	bus.Register(core.HookRegistration{
		Event:    core.EventCallDTMF,
		Mode:     core.HookAsync,
		Consumer: "test-dtmf",
		Handler: func(ctx *core.EventContext) error {
			events <- ctx
			return nil
		},
	})
	gw, err := NewGateway(newTestGatewayConfig(t), sipSvc, newTestHub(), bus)
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}
	t.Cleanup(gw.Close)
	return gw, sipSvc, events
}

func dispatchInfo(t *testing.T, svc *mockSIPService, callID, body string) *sip.Response {
	t.Helper()
	req := sip.NewRequest(sip.INFO, sip.Uri{User: "dtmf", Host: "test.local"})
	req.AppendHeader(sip.NewHeader("Call-ID", callID))
	req.AppendHeader(sip.NewHeader("Content-Type", "application/dtmf-relay"))
	req.SetBody([]byte(body))
	tx := &mockServerTx{}

	svc.mu.Lock()
	handlers := append([]sipmod.InfoHandler(nil), svc.infoHandlers...)
	svc.mu.Unlock()
	for _, handler := range handlers {
		handler(req, tx)
	}
	return tx.getResponse()
}

func TestGatewayInfoEmitsDTMFEvent(t *testing.T) {
	gw, svc, events := newDTMFGateway(t)
	_ = gw
	if resp := inviteGateway(t, svc, "dtmf-call", "dtmf", []byte(testAudioOffer)); resp == nil || resp.StatusCode != 200 {
		t.Fatalf("INVITE response = %v, want 200", resp)
	}

	resp := dispatchInfo(t, svc, "dtmf-call", "Signal=5\r\nDuration=120\r\n")
	if resp == nil || resp.StatusCode != 200 {
		t.Fatalf("INFO response = %v, want 200", resp)
	}
	select {
	case event := <-events:
		if event.StreamKey != "sip/dtmf" || event.Extra["call_id"] != "dtmf-call" ||
			event.Extra["digit"] != "5" || event.Extra["duration_ms"] != 120 {
			t.Fatalf("DTMF event = %+v", event)
		}
	case <-time.After(time.Second):
		t.Fatal("INFO did not emit EventCallDTMF")
	}
}

func TestGatewayInfoRejectsUnknownCallAndInvalidDigit(t *testing.T) {
	_, svc, _ := newDTMFGateway(t)
	if resp := inviteGateway(t, svc, "dtmf-known", "dtmf", []byte(testAudioOffer)); resp == nil || resp.StatusCode != 200 {
		t.Fatalf("INVITE response = %v, want 200", resp)
	}

	if resp := dispatchInfo(t, svc, "dtmf-missing", "Signal=5\r\n"); resp == nil || resp.StatusCode != 481 {
		t.Fatalf("unknown call response = %v, want 481", resp)
	}
	if resp := dispatchInfo(t, svc, "dtmf-known", "Signal=X\r\n"); resp == nil || resp.StatusCode != 400 {
		t.Fatalf("invalid digit response = %v, want 400", resp)
	}
}

func TestGatewaySendDTMFBuildsInfoRequest(t *testing.T) {
	gw, svc, _ := newDTMFGateway(t)
	dialog := &fakeInviteDialog{done: make(chan struct{})}
	close(dialog.done)
	gw.sendInvite = func(_ context.Context, req *sip.Request) (inviteDialog, error) {
		dialog.response = sip.NewResponseFromRequest(req, 200, "OK", []byte(testAudioOffer))
		return dialog, nil
	}
	callID, err := gw.DialInteractive(context.Background(), "sip:bob@example.com", "sip/voiceai-dtmf")
	if err != nil {
		t.Fatalf("DialInteractive: %v", err)
	}

	if err := gw.SendDTMF(context.Background(), callID, "7", 100*time.Millisecond); err != nil {
		t.Fatalf("SendDTMF: %v", err)
	}
	svc.mu.Lock()
	requests := append([]*sip.Request(nil), svc.requests...)
	svc.mu.Unlock()
	if len(requests) != 1 {
		t.Fatalf("sent requests = %d, want 1", len(requests))
	}
	info := requests[0]
	if info.Method != sip.INFO {
		t.Fatalf("method = %v, want INFO", info.Method)
	}
	if body := string(info.Body()); !strings.Contains(body, "Signal=7") || !strings.Contains(body, "Duration=100") {
		t.Fatalf("INFO body = %q", body)
	}
	if cseq := info.CSeq(); cseq == nil || cseq.MethodName != sip.INFO {
		t.Fatalf("CSeq = %+v, want INFO", cseq)
	}
	if header := info.CallID(); header == nil || header.Value() != callID {
		t.Fatalf("Call-ID = %v, want %s", header, callID)
	}
	if info.From() == nil || info.To() == nil {
		t.Fatal("INFO is missing dialog From/To headers")
	}

	if err := gw.SendDTMF(context.Background(), callID, "X", 0); !errors.Is(err, ErrInvalidDTMF) {
		t.Fatalf("invalid digit error = %v", err)
	}
	if err := gw.SendDTMF(context.Background(), "missing", "1", 0); !errors.Is(err, ErrCallNotFound) {
		t.Fatalf("unknown call error = %v", err)
	}
}

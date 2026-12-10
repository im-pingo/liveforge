package voiceai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/core"
)

// quotaStub is a registered module that implements core.QuotaService.
type quotaStub struct {
	mu           sync.Mutex
	acquireErr   error
	acquired     []string
	released     []string
	voiceSeconds []int64
}

func (s *quotaStub) Name() string                   { return "quota" }
func (s *quotaStub) Init(*core.Server) error        { return nil }
func (s *quotaStub) Hooks() []core.HookRegistration { return nil }
func (s *quotaStub) Close() error                   { return nil }

func (s *quotaStub) AcquireAnalyzeSession(string, string) error { return nil }
func (s *quotaStub) ReleaseAnalyzeSession(string)               {}
func (s *quotaStub) AllowCapture(string) error                  { return nil }
func (s *quotaStub) RecordCaptureBytes(string, int64)           {}
func (s *quotaStub) RecordAnalyzeBytes(string, int64)           {}

func (s *quotaStub) AcquireVoiceCall(_, callID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.acquireErr != nil {
		return s.acquireErr
	}
	s.acquired = append(s.acquired, callID)
	return nil
}

func (s *quotaStub) ReleaseVoiceCall(callID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.released = append(s.released, callID)
}

func (s *quotaStub) RecordVoiceSeconds(_ string, seconds int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.voiceSeconds = append(s.voiceSeconds, seconds)
}

func TestDialOutboundQuotaRejectsAndHangsUp(t *testing.T) {
	quota := &quotaStub{acquireErr: core.ErrQuotaExceeded}
	dialer := &fakeDialer{callID: "call-quota-1"}
	m := newOutboundModule(t, dialer, outboundTestConfig("ws://127.0.0.1:1/voice"))
	m.server.RegisterModule(quota)

	_, _, err := m.dialOutbound(context.Background(), "sip:1002@example.com", "sip/voiceai/out-quota")
	if !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("dialOutbound error = %v, want ErrQuotaExceeded", err)
	}
	_, _, hangups := dialer.snapshot()
	if len(hangups) != 1 || hangups[0] != "call-quota-1" {
		t.Fatalf("hangups = %v, want the dialed call", hangups)
	}
	if got := m.quotaRejects.Load(); got != 1 {
		t.Fatalf("quota rejects = %d, want 1", got)
	}
}

func TestDialErrorMapsQuotaTo429(t *testing.T) {
	dialer := &fakeDialer{callID: "call-quota-2"}
	m := newOutboundModule(t, dialer, outboundTestConfig("ws://127.0.0.1:1/voice"))

	recorder := httptest.NewRecorder()
	m.writeDialError(recorder, fmt.Errorf("%w: tenant %q voice call limit 1 reached", core.ErrQuotaExceeded, "a"))
	if recorder.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", recorder.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["error"] == "" {
		t.Fatal("missing error message")
	}
}

func TestFinishBridgeQuotaReleasesAndRecords(t *testing.T) {
	quota := &quotaStub{}
	dialer := &fakeDialer{callID: "call-quota-3"}
	m := newOutboundModule(t, dialer, outboundTestConfig("ws://127.0.0.1:1/voice"))
	m.server.RegisterModule(quota)

	b := &bridge{
		module:    m,
		key:       "sip/voiceai/out-quota",
		callID:    "call-quota-3",
		startedAt: time.Now().Add(-2 * time.Second),
	}
	m.finishBridgeQuota(b)

	quota.mu.Lock()
	defer quota.mu.Unlock()
	if len(quota.released) != 1 || quota.released[0] != "call-quota-3" {
		t.Fatalf("released = %v", quota.released)
	}
	if len(quota.voiceSeconds) != 1 || quota.voiceSeconds[0] < 1 {
		t.Fatalf("voice seconds = %v, want at least 1", quota.voiceSeconds)
	}

	// Bridges without a call ID (for example local test bridges) are ignored.
	m.finishBridgeQuota(&bridge{module: m, key: "live/x"})
}

func TestHangupReleasesQuotaWithoutBridge(t *testing.T) {
	quota := &quotaStub{}
	dialer := &fakeDialer{callID: "call-quota-4"}
	m := newOutboundModule(t, dialer, outboundTestConfig("ws://127.0.0.1:1/voice"))
	m.server.RegisterModule(quota)

	if err := m.hangupCall("call-quota-4"); err != nil {
		t.Fatalf("hangupCall: %v", err)
	}
	quota.mu.Lock()
	defer quota.mu.Unlock()
	if len(quota.released) != 1 || quota.released[0] != "call-quota-4" {
		t.Fatalf("released = %v", quota.released)
	}
}

package voiceai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func TestTargetAllowed(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		allowlist []string
		target    string
		want      bool
	}{
		{name: "empty list denies", allowlist: nil, target: "sip:1001@example.com", want: false},
		{name: "wildcard allows", allowlist: []string{"*"}, target: "sip:1001@example.com", want: true},
		{name: "exact match", allowlist: []string{"sip:1001@example.com"}, target: "sip:1001@example.com", want: true},
		{name: "exact mismatch", allowlist: []string{"sip:1001@example.com"}, target: "sip:1002@example.com", want: false},
		{name: "glob match", allowlist: []string{"sip:100*@example.com"}, target: "sip:1009@example.com", want: true},
		{name: "glob mismatch", allowlist: []string{"sip:100*@example.com"}, target: "sip:2009@example.com", want: false},
		{name: "case insensitive", allowlist: []string{"SIP:100*@EXAMPLE.COM"}, target: "sip:1001@example.com", want: true},
		{name: "target trimmed", allowlist: []string{"sip:1001@example.com"}, target: "  sip:1001@example.com  ", want: true},
		{name: "empty target denied", allowlist: []string{"*"}, target: "   ", want: false},
		{name: "invalid pattern skipped", allowlist: []string{"[", "sip:1001@example.com"}, target: "sip:1001@example.com", want: true},
		{name: "only invalid pattern denies", allowlist: []string{"["}, target: "sip:1001@example.com", want: false},
		{name: "blank pattern ignored", allowlist: []string{"", "  "}, target: "sip:1001@example.com", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := targetAllowed(tc.allowlist, tc.target); got != tc.want {
				t.Fatalf("targetAllowed(%v, %q) = %v, want %v", tc.allowlist, tc.target, got, tc.want)
			}
		})
	}
}

func TestCallRateLimiter(t *testing.T) {
	t.Parallel()

	t.Run("zero limit disables limiting", func(t *testing.T) {
		var limiter callRateLimiter
		now := time.Unix(1_000, 0)
		for i := 0; i < 100; i++ {
			if !limiter.allow(0, time.Minute, now) {
				t.Fatalf("call %d rejected with limiting disabled", i)
			}
		}
	})

	t.Run("sliding window", func(t *testing.T) {
		var limiter callRateLimiter
		start := time.Unix(2_000, 0)
		if !limiter.allow(2, time.Minute, start) {
			t.Fatal("first call rejected")
		}
		if !limiter.allow(2, time.Minute, start.Add(30*time.Second)) {
			t.Fatal("second call rejected")
		}
		if limiter.allow(2, time.Minute, start.Add(31*time.Second)) {
			t.Fatal("third call within window allowed")
		}
		// The first hit leaves the window, so one slot frees up.
		if !limiter.allow(2, time.Minute, start.Add(60*time.Second+time.Millisecond)) {
			t.Fatal("call after first hit expired was rejected")
		}
		if limiter.allow(2, time.Minute, start.Add(61*time.Second)) {
			t.Fatal("window not applied after refill")
		}
	})

	t.Run("non-positive window defaults to a minute", func(t *testing.T) {
		var limiter callRateLimiter
		start := time.Unix(3_000, 0)
		if !limiter.allow(1, 0, start) {
			t.Fatal("first call rejected")
		}
		if limiter.allow(1, 0, start.Add(30*time.Second)) {
			t.Fatal("second call allowed inside default minute window")
		}
		if !limiter.allow(1, 0, start.Add(time.Minute+time.Second)) {
			t.Fatal("call after default window rejected")
		}
	})

	t.Run("independent windows reset", func(t *testing.T) {
		var limiter callRateLimiter
		start := time.Unix(4_000, 0)
		if !limiter.allow(1, time.Second, start) {
			t.Fatal("first call rejected")
		}
		if limiter.allow(1, time.Second, start.Add(500*time.Millisecond)) {
			t.Fatal("second call inside window allowed")
		}
		if !limiter.allow(1, time.Second, start.Add(2*time.Second)) {
			t.Fatal("call after short window rejected")
		}
	})
}

func TestOutboundDialTargetPolicy(t *testing.T) {
	dialer := &fakeDialer{callID: "call-policy-1"}
	cfg := outboundTestConfig("ws://127.0.0.1:1/voice")
	cfg.Outbound.Allowlist = []string{"sip:100*@example.com"}
	cfg.Outbound.RateLimit = 1
	cfg.Outbound.RateWindow = time.Minute
	m := newOutboundModule(t, dialer, cfg)

	// A denied target must not consume a rate-limit slot.
	rec := httptest.NewRecorder()
	m.handleDial(rec, httptest.NewRequest(http.MethodPost, "/api/v1/voiceai/calls",
		strings.NewReader(`{"target":"sip:2002@example.com","stream_key":"sip/voiceai/denied"}`)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("denied dial status = %d body=%s", rec.Code, rec.Body.String())
	}
	if targets, _, _ := dialer.snapshot(); len(targets) != 0 {
		t.Fatalf("denied target was dialed: %v", targets)
	}
	st := m.status()
	if st.DialRejects != 1 || st.DialRateLimited != 0 {
		t.Fatalf("status after denied dial: rejects=%d rate_limited=%d", st.DialRejects, st.DialRateLimited)
	}

	// An allowlisted target with a different case succeeds.
	rec = httptest.NewRecorder()
	m.handleDial(rec, httptest.NewRequest(http.MethodPost, "/api/v1/voiceai/calls",
		strings.NewReader(`{"target":"SIP:1001@EXAMPLE.COM","stream_key":"sip/voiceai/allowed"}`)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("allowed dial status = %d body=%s", rec.Code, rec.Body.String())
	}
	targets, keys, _ := dialer.snapshot()
	if len(targets) != 1 || targets[0] != "SIP:1001@EXAMPLE.COM" || keys[0] != "sip/voiceai/allowed" {
		t.Fatalf("dialer targets=%v keys=%v", targets, keys)
	}

	// The single slot is now used, so the next allowlisted target is limited.
	rec = httptest.NewRecorder()
	m.handleDial(rec, httptest.NewRequest(http.MethodPost, "/api/v1/voiceai/calls",
		strings.NewReader(`{"target":"sip:1002@example.com","stream_key":"sip/voiceai/limited"}`)))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("rate limited dial status = %d body=%s", rec.Code, rec.Body.String())
	}
	if targets, _, _ := dialer.snapshot(); len(targets) != 1 {
		t.Fatalf("rate limited target was dialed: %v", targets)
	}
	st = m.status()
	if st.DialRejects != 1 || st.DialRateLimited != 1 {
		t.Fatalf("status after rate limited dial: rejects=%d rate_limited=%d", st.DialRejects, st.DialRateLimited)
	}
	// last_error is shared with the bridge goroutine started by the allowed
	// dial, whose reconnect loop overwrites it asynchronously; the rate-limit
	// last_error is asserted in TestOutboundDialRateLimitRecordsLastError.

	// An empty target is rejected before policy checks and leaves counters alone.
	rec = httptest.NewRecorder()
	m.handleDial(rec, httptest.NewRequest(http.MethodPost, "/api/v1/voiceai/calls",
		strings.NewReader(`{"target":"  ","stream_key":"sip/voiceai/empty"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty target status = %d body=%s", rec.Code, rec.Body.String())
	}
	if st = m.status(); st.DialRejects != 1 || st.DialRateLimited != 1 {
		t.Fatalf("empty target changed counters: rejects=%d rate_limited=%d", st.DialRejects, st.DialRateLimited)
	}
}

func TestOutboundDialRateLimitRecordsLastError(t *testing.T) {
	dialer := &fakeDialer{callID: "call-rate-limit", err: errors.New("dial failed")}
	cfg := outboundTestConfig("ws://127.0.0.1:1/voice")
	cfg.Outbound.RateLimit = 1
	cfg.Outbound.RateWindow = time.Minute
	m := newOutboundModule(t, dialer, cfg)

	// The first allowlisted dial consumes the only slot. The dialer fails, so
	// no bridge starts and nothing else can overwrite last_error.
	if _, _, err := m.dialOutbound(context.Background(), "sip:1001@example.com", "sip/voiceai/first"); err == nil {
		t.Fatal("first dial unexpectedly succeeded")
	}
	_, _, err := m.dialOutbound(context.Background(), "sip:1002@example.com", "sip/voiceai/second")
	if !errors.Is(err, errVoiceAIRateLimited) {
		t.Fatalf("second dial error = %v, want rate limited", err)
	}
	st := m.status()
	if st.DialRateLimited != 1 {
		t.Fatalf("dial_rate_limited = %d, want 1", st.DialRateLimited)
	}
	if !strings.Contains(st.LastError, "rate limit") {
		t.Fatalf("last error = %q, want rate limit", st.LastError)
	}
}

func TestOutboundDialEmptyAllowlistDeniesEverything(t *testing.T) {
	dialer := &fakeDialer{callID: "call-policy-2"}
	cfg := outboundTestConfig("ws://127.0.0.1:1/voice")
	cfg.Outbound.Allowlist = nil
	cfg.Transfer.Allowlist = nil
	m := newOutboundModule(t, dialer, cfg)

	rec := httptest.NewRecorder()
	m.handleDial(rec, httptest.NewRequest(http.MethodPost, "/api/v1/voiceai/calls",
		strings.NewReader(`{"target":"sip:1001@example.com"}`)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("dial status = %d body=%s", rec.Code, rec.Body.String())
	}
	if targets, _, _ := dialer.snapshot(); len(targets) != 0 {
		t.Fatalf("dialed with empty allowlist: %v", targets)
	}
}

func newPolicyBridge(t *testing.T, dialer *fakeDialer, cfg config.VoiceAIConfig) (*Module, *bridge) {
	t.Helper()
	serverCfg := config.Defaults()
	serverCfg.VoiceAI = cfg
	m := NewModule(dialer)
	m.server = core.NewServer(serverCfg)
	if err := m.Init(m.server); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	b := newBridge(m, nil, "sip/policy", "", *m.cfg.Load())
	b.callID = dialer.callID
	t.Cleanup(b.cancel)
	return m, b
}

func TestTransferPolicy(t *testing.T) {
	dialer := &fakeDialer{callID: "call-transfer-policy"}
	cfg := outboundTestConfig("ws://127.0.0.1:1/voice")
	cfg.Transfer = config.VoiceAITransferConfig{
		Allowlist:  []string{"sip:1002@example.com"},
		RateLimit:  2,
		RateWindow: time.Minute,
	}
	m, b := newPolicyBridge(t, dialer, cfg)

	b.transferCall(controlMessage{Type: "transfer", Target: "sip:9999@example.com"})
	dialer.mu.Lock()
	denied := len(dialer.transfers)
	dialer.mu.Unlock()
	if denied != 0 {
		t.Fatalf("denied transfer reached gateway: %v", dialer.transfers)
	}
	if st := m.status(); st.TransferRejects != 1 || st.Transfers != 0 {
		t.Fatalf("status after denied transfer: rejects=%d transfers=%d", st.TransferRejects, st.Transfers)
	}

	b.transferCall(controlMessage{Type: "transfer", Target: "sip:1002@example.com"})
	b.transferCall(controlMessage{Type: "transfer", Target: "sip:1002@example.com"})
	dialer.mu.Lock()
	transfers := append([]string(nil), dialer.transfers...)
	dialer.mu.Unlock()
	if len(transfers) != 2 {
		t.Fatalf("transfers = %v, want 2", transfers)
	}
	for _, transfer := range transfers {
		if transfer != "call-transfer-policy:sip:1002@example.com" {
			t.Fatalf("transfer = %q", transfer)
		}
	}

	b.transferCall(controlMessage{Type: "transfer", Target: "sip:1002@example.com"})
	dialer.mu.Lock()
	after := len(dialer.transfers)
	dialer.mu.Unlock()
	if after != 2 {
		t.Fatalf("rate limited transfer reached gateway: %v", dialer.transfers)
	}
	st := m.status()
	if st.TransferRateLimited != 1 || st.Transfers != 2 || st.TransferRejects != 1 {
		t.Fatalf("status = %+v", st)
	}

	// Empty targets are dropped without touching the policy counters.
	b.transferCall(controlMessage{Type: "transfer", Target: "  "})
	st = m.status()
	if st.TransferRateLimited != 1 || st.Transfers != 2 || st.TransferRejects != 1 {
		t.Fatalf("empty target changed transfer counters: %+v", st)
	}
}

func TestBridgeDeniesTransferOutsideAllowlist(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		ctx := r.Context()
		if _, data, err := conn.Read(ctx); err != nil {
			return
		} else {
			var message startMessage
			if json.Unmarshal(data, &message) != nil {
				return
			}
		}
		started <- struct{}{}
		<-release
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"transfer","target":"sip:9999@example.com"}`))
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"transfer","target":"sip:1002@example.com"}`))
		<-ctx.Done()
	}))
	defer backend.Close()

	dialer := &fakeDialer{callID: "call-transfer-bridge"}
	cfg := outboundTestConfig("ws" + strings.TrimPrefix(backend.URL, "http"))
	cfg.Transfer = config.VoiceAITransferConfig{Allowlist: []string{"sip:1002@example.com"}}
	m := newOutboundModule(t, dialer, cfg)

	if _, _, err := m.dialOutbound(context.Background(), "sip:1001@example.com", "sip/voiceai/transfer-policy"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("backend did not receive start")
	}
	close(release)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		dialer.mu.Lock()
		transfers := append([]string(nil), dialer.transfers...)
		dialer.mu.Unlock()
		if len(transfers) > 0 {
			if len(transfers) != 1 || transfers[0] != "call-transfer-bridge:sip:1002@example.com" {
				t.Fatalf("transfers = %v, want only the allowlisted target", transfers)
			}
			if st := m.status(); st.TransferRejects != 1 || st.Transfers != 1 {
				t.Fatalf("status = rejects %d transfers %d", st.TransferRejects, st.Transfers)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("allowlisted transfer was not forwarded")
}

func TestStatusReportsProtocolAndSampleRate(t *testing.T) {
	cases := []struct {
		name       string
		protocol   string
		sampleRate int
		wantRate   int
	}{
		{name: "default narrowband", protocol: "", sampleRate: 0, wantRate: 8000},
		{name: "wideband 16k", protocol: "liveforge", sampleRate: 16000, wantRate: 16000},
		{name: "wideband 24k", protocol: "liveforge", sampleRate: 24000, wantRate: 24000},
		{name: "twilio forces 8k", protocol: "twilio", sampleRate: 16000, wantRate: 8000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dialer := &fakeDialer{callID: "call-status"}
			cfg := outboundTestConfig("ws://127.0.0.1:1/voice")
			cfg.Protocol = tc.protocol
			cfg.SampleRate = tc.sampleRate
			m := newOutboundModule(t, dialer, cfg)
			st := m.status()
			if st.SampleRate != tc.wantRate {
				t.Fatalf("sample_rate = %d, want %d", st.SampleRate, tc.wantRate)
			}
			if tc.protocol == "twilio" && st.Protocol != "twilio" {
				t.Fatalf("protocol = %q, want twilio", st.Protocol)
			}
		})
	}
}

package gb28181

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	sipmod "github.com/im-pingo/liveforge/module/sip"
)

// recordingSIPService is a SIPService fake that records outgoing requests and
// answers them through an optional responder.
type recordingSIPService struct {
	mu         sync.Mutex
	requests   []*sip.Request
	responder  func(req *sip.Request) (*sip.Response, error)
	inviteErr  error
	inviteHook func(ctx context.Context, req *sip.Request) error
	serverID   string
	domain     string
	localAddr  string
}

func newRecordingSIPService() *recordingSIPService {
	return &recordingSIPService{
		serverID:  "34020000002000000001",
		domain:    "3402000000",
		localAddr: "127.0.0.1:5060",
	}
}

func (f *recordingSIPService) OnRegister(sipmod.RegisterHandler)   {}
func (f *recordingSIPService) OnInvite(sipmod.InviteHandler)       {}
func (f *recordingSIPService) OnBye(sipmod.ByeHandler)             {}
func (f *recordingSIPService) OnMessage(sipmod.MessageHandler)     {}
func (f *recordingSIPService) OnInfo(sipmod.InfoHandler)           {}
func (f *recordingSIPService) OnSubscribe(sipmod.SubscribeHandler) {}
func (f *recordingSIPService) OnNotify(sipmod.NotifyHandler)       {}

func (f *recordingSIPService) SendRequest(ctx context.Context, req *sip.Request) (*sip.Response, error) {
	// Record a clone: sipgo parses headers lazily and caches the result on
	// the request, so the test goroutine must never share the instance the
	// sender is still reading.
	f.mu.Lock()
	f.requests = append(f.requests, req.Clone())
	responder := f.responder
	f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if responder != nil {
		return responder(req)
	}
	return sip.NewResponseFromRequest(req, 200, "OK", nil), nil
}

func (f *recordingSIPService) SendInvite(ctx context.Context, req *sip.Request) (*sipmod.InviteTransaction, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req.Clone())
	inviteErr := f.inviteErr
	inviteHook := f.inviteHook
	f.mu.Unlock()
	if inviteHook != nil {
		if err := inviteHook(ctx, req); err != nil {
			return nil, err
		}
	}
	if inviteErr != nil {
		return nil, inviteErr
	}
	return nil, errors.New("recording SIP service has no invite transport")
}

func (f *recordingSIPService) LocalAddr() string { return f.localAddr }
func (f *recordingSIPService) ServerID() string  { return f.serverID }
func (f *recordingSIPService) Domain() string    { return f.domain }

func (f *recordingSIPService) setResponder(responder func(req *sip.Request) (*sip.Response, error)) {
	f.mu.Lock()
	f.responder = responder
	f.mu.Unlock()
}

func (f *recordingSIPService) setInviteHook(hook func(ctx context.Context, req *sip.Request) error) {
	f.mu.Lock()
	f.inviteHook = hook
	f.mu.Unlock()
}

func (f *recordingSIPService) snapshotRequests() []*sip.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*sip.Request(nil), f.requests...)
}

func (f *recordingSIPService) requestsByMethod(method sip.RequestMethod) []*sip.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*sip.Request
	for _, req := range f.requests {
		if req.Method == method {
			out = append(out, req)
		}
	}
	return out
}

// waitForCondition polls cond until it succeeds or the timeout elapses.
func waitForCondition(t *testing.T, timeout time.Duration, description string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for %s", timeout, description)
}

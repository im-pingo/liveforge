package analyze

import (
	"errors"
	"sync"
	"testing"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

// stubQuota is a registered module that also implements core.QuotaService, so
// the analyze module resolves it exactly like the real quota module.
type stubQuota struct {
	mu         sync.Mutex
	acquireErr error
	acquired   []string
	released   []string
	recorded   []int64
}

func (s *stubQuota) Name() string                   { return "quota" }
func (s *stubQuota) Init(*core.Server) error        { return nil }
func (s *stubQuota) Hooks() []core.HookRegistration { return nil }
func (s *stubQuota) Close() error                   { return nil }

func (s *stubQuota) AcquireAnalyzeSession(_, sessionID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.acquireErr != nil {
		return s.acquireErr
	}
	s.acquired = append(s.acquired, sessionID)
	return nil
}

func (s *stubQuota) ReleaseAnalyzeSession(sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.released = append(s.released, sessionID)
}

func (s *stubQuota) AcquireVoiceCall(string, string) error { return nil }
func (s *stubQuota) ReleaseVoiceCall(string)               {}
func (s *stubQuota) AllowCapture(string) error             { return nil }
func (s *stubQuota) RecordCaptureBytes(string, int64)      {}
func (s *stubQuota) RecordAnalyzeBytes(_ string, bytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recorded = append(s.recorded, bytes)
}
func (s *stubQuota) RecordVoiceSeconds(string, int64) {}

func analyzeTestModule(t *testing.T, quota *stubQuota) (*Module, *core.Server) {
	t.Helper()
	cfg := config.Defaults()
	cfg.Analyze.Enabled = true
	cfg.Analyze.StreamPattern = "*"
	server := core.NewServer(cfg)
	if quota != nil {
		server.RegisterModule(quota)
	}
	m := NewModule()
	if err := m.Init(server); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m, server
}

func TestManualSessionRejectedByQuota(t *testing.T) {
	quota := &stubQuota{acquireErr: core.ErrQuotaExceeded}
	m, server := analyzeTestModule(t, quota)
	stream, err := server.StreamHub().GetOrCreate("live/test")
	if err != nil {
		t.Fatal(err)
	}

	_, err = m.startManualSession(stream, "live/test", "pub-1", 1, server.Config().Analyze)
	if !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("startManualSession error = %v, want ErrQuotaExceeded", err)
	}
	if got := m.quotaRejects.Load(); got != 1 {
		t.Fatalf("quota rejects = %d, want 1", got)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.sessions) != 0 {
		t.Fatalf("sessions = %d, want 0", len(m.sessions))
	}
}

func TestManualSessionReleasesQuotaOnStop(t *testing.T) {
	quota := &stubQuota{}
	m, server := analyzeTestModule(t, quota)
	stream, err := server.StreamHub().GetOrCreate("live/test")
	if err != nil {
		t.Fatal(err)
	}

	sess, err := m.startManualSession(stream, "live/test", "pub-1", 1, server.Config().Analyze)
	if err != nil {
		t.Fatalf("startManualSession: %v", err)
	}
	quota.mu.Lock()
	if len(quota.acquired) != 1 || quota.acquired[0] != sess.id {
		t.Fatalf("acquired = %v, want [%s]", quota.acquired, sess.id)
	}
	quota.mu.Unlock()

	sess.stop()
	sess.wait()

	quota.mu.Lock()
	defer quota.mu.Unlock()
	if len(quota.released) != 1 || quota.released[0] != sess.id {
		t.Fatalf("released = %v, want [%s]", quota.released, sess.id)
	}
}

func TestAutomaticSessionSkippedByQuota(t *testing.T) {
	quota := &stubQuota{acquireErr: core.ErrQuotaExceeded}
	m, server := analyzeTestModule(t, quota)
	if _, err := server.StreamHub().GetOrCreate("live/test"); err != nil {
		t.Fatal(err)
	}

	if err := m.onPublish(&core.EventContext{StreamKey: "live/test", PublisherID: "pub-1"}); err != nil {
		t.Fatalf("onPublish: %v", err)
	}
	if got := m.quotaRejects.Load(); got != 1 {
		t.Fatalf("quota rejects = %d, want 1", got)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.sessions) != 0 {
		t.Fatalf("sessions = %d, want 0", len(m.sessions))
	}
}

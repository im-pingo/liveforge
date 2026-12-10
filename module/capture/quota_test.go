package capture

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

// quotaStub is a registered module that implements core.QuotaService.
type quotaStub struct {
	allowErr error
}

func (s *quotaStub) Name() string                   { return "quota" }
func (s *quotaStub) Init(*core.Server) error        { return nil }
func (s *quotaStub) Hooks() []core.HookRegistration { return nil }
func (s *quotaStub) Close() error                   { return nil }

func (s *quotaStub) AcquireAnalyzeSession(string, string) error { return nil }
func (s *quotaStub) ReleaseAnalyzeSession(string)               {}
func (s *quotaStub) AcquireVoiceCall(string, string) error      { return nil }
func (s *quotaStub) ReleaseVoiceCall(string)                    {}
func (s *quotaStub) AllowCapture(string) error                  { return s.allowErr }
func (s *quotaStub) RecordCaptureBytes(string, int64)           {}
func (s *quotaStub) RecordAnalyzeBytes(string, int64)           {}
func (s *quotaStub) RecordVoiceSeconds(string, int64)           {}

func TestCaptureHTTPStatusQuota(t *testing.T) {
	err := fmt.Errorf("%w: tenant %q capture byte limit 1 reached", core.ErrQuotaExceeded, "a")
	if got := captureHTTPStatus(err); got != http.StatusTooManyRequests {
		t.Fatalf("captureHTTPStatus = %d, want 429", got)
	}
}

func TestAllowCaptureAppliesQuota(t *testing.T) {
	quota := &quotaStub{allowErr: fmt.Errorf("%w: budget", core.ErrQuotaExceeded)}
	server := core.NewServer(config.Defaults())
	server.RegisterModule(quota)
	m := NewModule()
	if err := m.Init(server); err != nil {
		t.Fatalf("Init: %v", err)
	}

	if err := m.allowCapture("live/cam"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("allowCapture error = %v, want ErrQuotaExceeded", err)
	}
	if got := m.quotaHits.Load(); got != 1 {
		t.Fatalf("quota hits = %d, want 1", got)
	}
}

func TestStoreOnReadyReportsArtifact(t *testing.T) {
	store, err := NewStore(t.TempDir(), 4, time.Hour, nil)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	var got Artifact
	store.onReady = func(artifact Artifact) { got = artifact }

	artifact, err := store.create(KindSnapshot, "live/cam")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	store.complete(artifact.ID, 4321, 0, "image/jpeg", false)

	if got.ID != artifact.ID || got.StreamKey != "live/cam" || got.SizeBytes != 4321 {
		t.Fatalf("onReady artifact = %+v", got)
	}
	if got.State != StateReady || got.ContentType != "image/jpeg" {
		t.Fatalf("onReady state = %+v", got)
	}
}

package analyze

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

type stubConsent struct {
	allow bool
	calls []string
}

func (s *stubConsent) Name() string                   { return "privacy" }
func (s *stubConsent) Init(*core.Server) error        { return nil }
func (s *stubConsent) Hooks() []core.HookRegistration { return nil }
func (s *stubConsent) Close() error                   { return nil }

func (s *stubConsent) ConsentAllowed(streamKey string, purpose core.ConsentPurpose) bool {
	s.calls = append(s.calls, streamKey+"|"+string(purpose))
	return s.allow
}

func (s *stubConsent) ConsentRecord(streamKey string) core.ConsentRecord {
	return core.ConsentRecord{StreamKey: streamKey}
}

func TestStartAnalyzeSessionRejectsDeniedConsent(t *testing.T) {
	consent := &stubConsent{allow: false}
	cfg := config.Defaults()
	cfg.Analyze.Enabled = true
	cfg.Analyze.StreamPattern = "*"
	server := core.NewServer(cfg)
	server.RegisterModule(consent)
	m := NewModule()
	if err := m.Init(server); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })

	stream, err := server.StreamHub().GetOrCreate("live/test")
	if err != nil {
		t.Fatal(err)
	}
	if setErr := stream.SetPublisher(&testPublisher{
		id:   "pub-1",
		info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264, AudioCodec: avframe.CodecAAC, SampleRate: 44100, Channels: 2},
	}); setErr != nil {
		t.Fatal(setErr)
	}

	_, err = m.StartAnalyzeSession(context.Background(), core.AnalyzeSessionRequest{StreamKey: "live/test"})
	if !errors.Is(err, core.ErrConsentDenied) {
		t.Fatalf("StartAnalyzeSession error = %v, want ErrConsentDenied", err)
	}
	if got := analyzeHTTPStatus(err); got != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", got)
	}
	if len(consent.calls) != 1 || consent.calls[0] != "live/test|analyze" {
		t.Fatalf("consent calls = %v", consent.calls)
	}
	if got := m.consentSkips.Load(); got != 0 {
		t.Fatalf("manual rejection counted as auto skip: %d", got)
	}
}

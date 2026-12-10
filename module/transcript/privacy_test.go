package transcript

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

type stubPrivacy struct {
	allow    bool
	mappings [][2]string
}

func (s *stubPrivacy) Name() string                   { return "privacy" }
func (s *stubPrivacy) Init(*core.Server) error        { return nil }
func (s *stubPrivacy) Hooks() []core.HookRegistration { return nil }
func (s *stubPrivacy) Close() error                   { return nil }

func (s *stubPrivacy) ConsentAllowed(string, core.ConsentPurpose) bool { return s.allow }
func (s *stubPrivacy) ConsentRecord(key string) core.ConsentRecord {
	return core.ConsentRecord{StreamKey: key}
}

func (s *stubPrivacy) Redact(text string) (string, int) {
	count := 0
	for _, mapping := range s.mappings {
		if strings.Contains(text, mapping[0]) {
			text = strings.ReplaceAll(text, mapping[0], mapping[1])
			count++
		}
	}
	return text, count
}

func newPrivacyTestModule(t *testing.T, cfg config.TranscriptConfig, p *stubPrivacy) *Module {
	t.Helper()
	server := core.NewServer(config.Defaults())
	if p != nil {
		server.RegisterModule(p)
	}
	m := NewModule()
	m.server = server
	m.cfg.Store(&cfg)
	m.store = newStore()
	return m
}

func TestAnalysisIngestConsentDenied(t *testing.T) {
	cfg := testConfig()
	m := newPrivacyTestModule(t, cfg, &stubPrivacy{allow: false})
	ctx := analysisContext("live/test",
		core.AnalysisEvent{Type: "transcript", Text: "hello", StartMS: 0, EndMS: 1000},
		core.AnalysisEvent{Type: "transcript", Text: "world", StartMS: 1000, EndMS: 2000},
	)
	if err := m.onAnalysisResult(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.accepted.Load(); got != 0 {
		t.Fatalf("accepted = %d, want 0", got)
	}
	if got := m.consentDrops.Load(); got != 2 {
		t.Fatalf("consent drops = %d, want 2", got)
	}
	if result := m.store.query("live/test", 0, 0, "", 10, cfg.Retention); len(result.Segments) != 0 {
		t.Fatalf("segments stored despite denial: %+v", result.Segments)
	}
}

func TestAnalysisIngestRedactsText(t *testing.T) {
	cfg := testConfig()
	m := newPrivacyTestModule(t, cfg, &stubPrivacy{
		allow:    true,
		mappings: [][2]string{{"alice@example.com", "[redacted:email]"}},
	})
	ctx := analysisContext("live/test",
		core.AnalysisEvent{Type: "transcript", Text: "write to alice@example.com", StartMS: 0, EndMS: 1000},
	)
	if err := m.onAnalysisResult(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.redacted.Load(); got != 1 {
		t.Fatalf("redactions = %d, want 1", got)
	}
	result := m.store.query("live/test", 0, 0, "", 10, cfg.Retention)
	if len(result.Segments) != 1 || result.Segments[0].Text != "write to [redacted:email]" {
		t.Fatalf("unexpected segment: %+v", result.Segments)
	}
}

func TestIngestConsentDenied(t *testing.T) {
	cfg := testConfig()
	m := newPrivacyTestModule(t, cfg, &stubPrivacy{allow: false})
	body := `{"segments":[{"start_ms":0,"end_ms":1000,"text":"a"},{"start_ms":1000,"end_ms":2000,"text":"b"}]}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/transcripts/live/test", strings.NewReader(body))
	req.SetPathValue("stream_key", "live/test")
	w := httptest.NewRecorder()
	m.handleIngest(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d body %s, want 403", w.Code, w.Body.String())
	}
	if got := m.consentDrops.Load(); got != 2 {
		t.Fatalf("consent drops = %d, want 2", got)
	}
	if result := m.store.query("live/test", 0, 0, "", 10, cfg.Retention); len(result.Segments) != 0 {
		t.Fatalf("segments stored despite denial: %+v", result.Segments)
	}
}

func TestIngestRedactsText(t *testing.T) {
	cfg := testConfig()
	m := newPrivacyTestModule(t, cfg, &stubPrivacy{
		allow:    true,
		mappings: [][2]string{{"123-45-6789", "[redacted:ssn]"}},
	})
	body := `{"segments":[{"start_ms":0,"end_ms":1000,"text":"ssn 123-45-6789"}]}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/transcripts/live/test", strings.NewReader(body))
	req.SetPathValue("stream_key", "live/test")
	w := httptest.NewRecorder()
	m.handleIngest(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body %s", w.Code, w.Body.String())
	}
	result := m.store.query("live/test", 0, 0, "", 10, cfg.Retention)
	if len(result.Segments) != 1 || result.Segments[0].Text != "ssn [redacted:ssn]" {
		t.Fatalf("unexpected segment: %+v", result.Segments)
	}
	if got := m.redacted.Load(); got != 1 {
		t.Fatalf("redactions = %d, want 1", got)
	}
}

func TestAppendTranscriptConsentDenied(t *testing.T) {
	cfg := testConfig()
	m := newPrivacyTestModule(t, cfg, &stubPrivacy{allow: false})
	_, err := m.AppendTranscript("live/test", []core.TranscriptSegment{{StartMS: 0, EndMS: 1000, Text: "hello"}})
	if !errors.Is(err, core.ErrConsentDenied) {
		t.Fatalf("AppendTranscript error = %v, want ErrConsentDenied", err)
	}
}

func TestAppendTranscriptRedacts(t *testing.T) {
	cfg := testConfig()
	m := newPrivacyTestModule(t, cfg, &stubPrivacy{
		allow:    true,
		mappings: [][2]string{{"alice@example.com", "[redacted:email]"}},
	})
	accepted, err := m.AppendTranscript("live/test", []core.TranscriptSegment{
		{StartMS: 0, EndMS: 1000, Text: "mail alice@example.com"},
	})
	if err != nil || accepted != 1 {
		t.Fatalf("AppendTranscript = %d, %v", accepted, err)
	}
	result := m.store.query("live/test", 0, 0, "", 10, cfg.Retention)
	if len(result.Segments) != 1 || result.Segments[0].Text != "mail [redacted:email]" {
		t.Fatalf("unexpected segment: %+v", result.Segments)
	}
}

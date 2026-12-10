package moderation

import (
	"testing"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

type stubRedactor struct{}

func (s *stubRedactor) Name() string                   { return "privacy" }
func (s *stubRedactor) Init(*core.Server) error        { return nil }
func (s *stubRedactor) Hooks() []core.HookRegistration { return nil }
func (s *stubRedactor) Close() error                   { return nil }

func (s *stubRedactor) Redact(text string) (string, int) {
	if text == "secret" {
		return "[redacted:test]", 1
	}
	return text, 0
}

func TestRedactTextUsesPrivacyModule(t *testing.T) {
	server := core.NewServer(config.Defaults())
	server.RegisterModule(&stubRedactor{})
	m := &Module{server: server}
	if got := m.redactText("secret"); got != "[redacted:test]" {
		t.Fatalf("redacted text = %q", got)
	}
	if got := m.redacted.Load(); got != 1 {
		t.Fatalf("redaction counter = %d, want 1", got)
	}
	if got := m.redactText("plain"); got != "plain" {
		t.Fatalf("plain text changed: %q", got)
	}
	if got := (&Module{}).redactText("secret"); got != "secret" {
		t.Fatalf("text changed without a privacy module: %q", got)
	}
}

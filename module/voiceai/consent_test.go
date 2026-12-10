package voiceai

import (
	"testing"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

type stubPrivacyConsent struct{ allow bool }

func (s *stubPrivacyConsent) Name() string                   { return "privacy" }
func (s *stubPrivacyConsent) Init(*core.Server) error        { return nil }
func (s *stubPrivacyConsent) Hooks() []core.HookRegistration { return nil }
func (s *stubPrivacyConsent) Close() error                   { return nil }

func (s *stubPrivacyConsent) ConsentAllowed(string, core.ConsentPurpose) bool { return s.allow }
func (s *stubPrivacyConsent) ConsentRecord(key string) core.ConsentRecord {
	return core.ConsentRecord{StreamKey: key}
}

func TestRecordingAllowedConsent(t *testing.T) {
	denied := core.NewServer(config.Defaults())
	denied.RegisterModule(&stubPrivacyConsent{allow: false})
	if (&Module{server: denied}).recordingAllowed("live/test") {
		t.Fatal("recording allowed despite denial")
	}

	allowed := core.NewServer(config.Defaults())
	allowed.RegisterModule(&stubPrivacyConsent{allow: true})
	if !(&Module{server: allowed}).recordingAllowed("live/test") {
		t.Fatal("recording denied despite grant")
	}

	if !(&Module{}).recordingAllowed("live/test") {
		t.Fatal("recording must be allowed without the privacy module")
	}
}

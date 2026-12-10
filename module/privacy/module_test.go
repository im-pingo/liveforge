package privacy

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func privacyTestModule(t *testing.T, mutate func(*config.PrivacyConfig)) *Module {
	t.Helper()
	cfg := config.Defaults()
	cfg.Privacy.Enabled = true
	cfg.Privacy.Redaction.Enabled = true
	cfg.Privacy.Redaction.Patterns = []string{"email", "credit_card", "phone"}
	cfg.Privacy.Consent.Default = "allow"
	if mutate != nil {
		mutate(&cfg.Privacy)
	}
	server := core.NewServer(cfg)
	m := NewModule()
	if err := m.Init(server); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func TestConsentDefaultAllow(t *testing.T) {
	m := privacyTestModule(t, nil)
	for _, purpose := range core.ConsentPurposes {
		if !m.ConsentAllowed("live/a", purpose) {
			t.Fatalf("default allow denied %q", purpose)
		}
	}
	record := m.ConsentRecord("live/a")
	if !record.Default || record.Status != core.ConsentStatusGranted || record.StreamKey != "live/a" {
		t.Fatalf("unexpected default record: %+v", record)
	}
}

func TestConsentDefaultDeny(t *testing.T) {
	m := privacyTestModule(t, func(cfg *config.PrivacyConfig) {
		cfg.Consent.Default = "deny"
	})
	if m.ConsentAllowed("live/a", core.ConsentAnalyze) {
		t.Fatal("default deny allowed analyze")
	}
	record := m.ConsentRecord("live/a")
	if !record.Default || record.Status != core.ConsentStatusDenied {
		t.Fatalf("unexpected default record: %+v", record)
	}
}

func TestConsentPurposes(t *testing.T) {
	m := privacyTestModule(t, nil)
	record, err := m.SetConsent("live/a", "granted", []string{"analyze", "transcript", "analyze"}, "note", "operator")
	if err != nil {
		t.Fatalf("SetConsent: %v", err)
	}
	if record.Default || record.Status != core.ConsentStatusGranted || record.UpdatedBy != "operator" || record.Note != "note" {
		t.Fatalf("unexpected record: %+v", record)
	}
	if len(record.Purposes) != 2 {
		t.Fatalf("purposes = %v, want deduplicated analyze+transcript", record.Purposes)
	}
	if !m.ConsentAllowed("live/a", core.ConsentAnalyze) || !m.ConsentAllowed("live/a", core.ConsentTranscript) {
		t.Fatal("granted purposes were denied")
	}
	if m.ConsentAllowed("live/a", core.ConsentRecording) {
		t.Fatal("recording was allowed without a grant")
	}
}

func TestConsentEmptyPurposesCoversAll(t *testing.T) {
	m := privacyTestModule(t, func(cfg *config.PrivacyConfig) {
		cfg.Consent.Default = "deny"
	})
	if _, err := m.SetConsent("live/a", "granted", nil, "", "operator"); err != nil {
		t.Fatalf("SetConsent: %v", err)
	}
	for _, purpose := range core.ConsentPurposes {
		if !m.ConsentAllowed("live/a", purpose) {
			t.Fatalf("blanket grant denied %q", purpose)
		}
	}
}

func TestWithdrawConsent(t *testing.T) {
	m := privacyTestModule(t, nil)
	if _, err := m.SetConsent("live/a", "granted", nil, "", "operator"); err != nil {
		t.Fatalf("SetConsent: %v", err)
	}
	record, err := m.WithdrawConsent("live/a", "subject request", "operator")
	if err != nil {
		t.Fatalf("WithdrawConsent: %v", err)
	}
	if record.Status != core.ConsentStatusDenied || len(record.Purposes) != 0 || record.Note != "subject request" {
		t.Fatalf("unexpected withdrawal record: %+v", record)
	}
	if m.ConsentAllowed("live/a", core.ConsentAnalyze) {
		t.Fatal("analyze allowed after withdrawal")
	}
}

func TestSetConsentValidation(t *testing.T) {
	m := privacyTestModule(t, nil)
	cases := []struct {
		name      string
		streamKey string
		status    string
		purposes  []string
		note      string
	}{
		{"empty key", "", "granted", nil, ""},
		{"long key", strings.Repeat("a", 257), "granted", nil, ""},
		{"invalid status", "live/a", "maybe", nil, ""},
		{"invalid purpose", "live/a", "granted", []string{"moderation"}, ""},
		{"long note", "live/a", "granted", nil, strings.Repeat("a", 513)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := m.SetConsent(tc.streamKey, tc.status, tc.purposes, tc.note, ""); err == nil {
				t.Fatal("invalid consent accepted")
			}
		})
	}
}

func TestConsentRecordLimit(t *testing.T) {
	m := privacyTestModule(t, nil)
	for i := 0; i < maxConsentRecords; i++ {
		if _, err := m.SetConsent(fmt.Sprintf("live/s%d", i), "granted", nil, "", ""); err != nil {
			t.Fatalf("record %d: %v", i, err)
		}
	}
	if _, err := m.SetConsent("live/overflow", "granted", nil, "", ""); !errors.Is(err, errConsentLimit) {
		t.Fatalf("overflow error = %v, want errConsentLimit", err)
	}
	if _, err := m.SetConsent("live/s0", "denied", nil, "", ""); err != nil {
		t.Fatalf("updating an existing record must succeed: %v", err)
	}
}

func TestRedactBuiltins(t *testing.T) {
	m := privacyTestModule(t, nil)
	text := "mail a@b.com, call +1 555 123 4567, card 4111 1111 1111 1111"
	cleaned, count := m.Redact(text)
	for _, want := range []string{"[redacted:email]", "[redacted:phone]", "[redacted:credit_card]"} {
		if !strings.Contains(cleaned, want) {
			t.Errorf("redacted text %q is missing %q", cleaned, want)
		}
	}
	if count != 3 {
		t.Fatalf("redactions = %d, want 3 (%q)", count, cleaned)
	}
	if strings.Contains(cleaned, "a@b.com") || strings.Contains(cleaned, "4111") {
		t.Fatalf("sensitive value survived redaction: %q", cleaned)
	}
}

func TestRedactCustomPattern(t *testing.T) {
	m := privacyTestModule(t, func(cfg *config.PrivacyConfig) {
		cfg.Redaction.Custom = []config.PrivacyCustomRegexp{{Name: "ssn", Pattern: `\b\d{3}-\d{2}-\d{4}\b`}}
	})
	cleaned, count := m.Redact("ssn 123-45-6789")
	if cleaned != "ssn [redacted:ssn]" || count != 1 {
		t.Fatalf("redacted = %q count = %d", cleaned, count)
	}
}

func TestRedactDisabled(t *testing.T) {
	m := privacyTestModule(t, func(cfg *config.PrivacyConfig) {
		cfg.Redaction.Enabled = false
	})
	cleaned, count := m.Redact("a@b.com")
	if cleaned != "a@b.com" || count != 0 {
		t.Fatalf("disabled redaction changed text: %q count=%d", cleaned, count)
	}
}

func TestCompileRedactorRejectsInvalidInput(t *testing.T) {
	if _, err := compileRedactor(config.PrivacyConfig{Redaction: config.PrivacyRedactionConfig{
		Enabled:  true,
		Patterns: []string{"passport"},
	}}); err == nil {
		t.Fatal("unknown built-in pattern accepted")
	}
	if _, err := compileRedactor(config.PrivacyConfig{Redaction: config.PrivacyRedactionConfig{
		Enabled: true,
		Custom:  []config.PrivacyCustomRegexp{{Name: "broken", Pattern: "["}},
	}}); err == nil {
		t.Fatal("invalid custom pattern accepted")
	}
}

func TestPrivacyStatus(t *testing.T) {
	m := privacyTestModule(t, func(cfg *config.PrivacyConfig) {
		cfg.Consent.Default = "deny"
	})
	st := m.status()
	if !st.Enabled || !st.RedactionEnabled || st.ConsentDefault != "deny" {
		t.Fatalf("unexpected status: %+v", st)
	}
	if len(st.Patterns) != 3 || st.CustomPatterns != 0 {
		t.Fatalf("unexpected pattern status: %+v", st)
	}
	if _, err := m.SetConsent("live/a", "granted", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if got := m.status().ConsentRecords; got != 1 {
		t.Fatalf("consent records = %d, want 1", got)
	}
}

func TestConsentAPI(t *testing.T) {
	m := privacyTestModule(t, nil)

	put := func(streamKey, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPut, "/api/v1/privacy/consent/"+streamKey, strings.NewReader(body))
		req.SetPathValue("stream_key", streamKey)
		w := httptest.NewRecorder()
		m.handlePutConsent(w, req)
		return w
	}

	w := put("live/a", `{"status":"granted","purposes":["transcript"],"note":"ok"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT status = %d body %s", w.Code, w.Body.String())
	}
	var record core.ConsentRecord
	if err := json.Unmarshal(w.Body.Bytes(), &record); err != nil {
		t.Fatalf("decode record: %v", err)
	}
	if record.Status != core.ConsentStatusGranted || record.UpdatedBy != "api" {
		t.Fatalf("unexpected record: %+v", record)
	}

	if w = put("live/a", `{"status":"maybe"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid status code = %d, want 400", w.Code)
	}
	if w = put("live/a", `{"status":"granted","extra":1}`); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown field code = %d, want 400", w.Code)
	}

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/privacy/consent/live/a", nil)
	req.SetPathValue("stream_key", "live/a")
	w = httptest.NewRecorder()
	m.handleDeleteConsent(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"denied"`) {
		t.Fatalf("DELETE status = %d body %s", w.Code, w.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/privacy/consent/live/a", nil)
	req.SetPathValue("stream_key", "live/a")
	w = httptest.NewRecorder()
	m.handleGetConsent(w, req)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), `"default":true`) {
		t.Fatalf("GET after DELETE must return the explicit record: status = %d body %s", w.Code, w.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/privacy/status", nil)
	w = httptest.NewRecorder()
	m.handleStatus(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"redaction_enabled":true`) {
		t.Fatalf("status = %d body %s", w.Code, w.Body.String())
	}
}

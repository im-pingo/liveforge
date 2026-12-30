package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func TestSecurityStatusReportsEnterpriseAuthState(t *testing.T) {
	_, _, state, handler := newAuthAPITestServer(t, func(cfg *config.Config) {
		withConsoleLogin(cfg, true)
		cfg.API.Auth.OIDC.Enabled = true
		cfg.API.Auth.OIDC.Issuer = "https://idp.example.com"
		cfg.API.Auth.OIDC.ClientID = "liveforge-console"
	})
	status := func() SecurityStatus {
		t.Helper()
		w := authRequest(t, handler, http.MethodGet, "/api/v1/security/status", "root-token", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("security status = %d body = %s", w.Code, w.Body.String())
		}
		var out SecurityStatus
		decodeAPIEnvelope(t, w, &out)
		return out
	}
	initial := status()
	if !initial.APIKeysEnabled || initial.APIKeysActive != 0 || !initial.MFAEnabled || initial.MFAEnrolled ||
		!initial.OIDCEnabled || initial.OIDCIssuer != "https://idp.example.com" {
		t.Fatalf("initial status = %#v", initial)
	}
	mustCreateAPIKey(t, handler, "root-token", map[string]any{"name": "ci", "role": "operator"})
	now := time.Now()
	secret, _, err := state.beginMFAEnrollment("LiveForge", "admin", now)
	if err != nil {
		t.Fatalf("beginMFAEnrollment: %v", err)
	}
	code, err := totpCodeAt(secret, now)
	if err != nil {
		t.Fatalf("totpCodeAt: %v", err)
	}
	if err := state.activateMFA(code, 4, now); err != nil {
		t.Fatalf("activateMFA: %v", err)
	}
	enrolled := status()
	if enrolled.APIKeysActive != 1 || !enrolled.MFAEnrolled {
		t.Fatalf("status after enrollment = %#v", enrolled)
	}
}

func TestSecurityStatusWithoutAuthState(t *testing.T) {
	cfg := newTestConfig()
	cfg.API.Auth.APIKeys.Enabled = true
	cfg.API.Auth.MFA.Enabled = true
	server := core.NewServer(cfg)
	h := NewHandlers(server)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/security/status", nil)
	w := httptest.NewRecorder()
	h.handleSecurityStatus(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("security status without auth state = %d body = %s", w.Code, w.Body.String())
	}
	var status SecurityStatus
	decodeAPIEnvelope(t, w, &status)
	if !status.APIKeysEnabled || status.APIKeysActive != 0 || !status.MFAEnabled || status.MFAEnrolled || status.OIDCEnabled {
		t.Fatalf("status without auth state = %#v", status)
	}
}

package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
)

func consoleFormRequest(t *testing.T, handler http.Handler, form url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/console/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w
}

func responseCookie(w *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func withConsoleLogin(cfg *config.Config, mfa bool) {
	cfg.API.Console.Username = "admin"
	cfg.API.Console.Password = "pass123"
	cfg.API.Console.Role = "admin"
	cfg.API.Auth.MFA.Enabled = mfa
}

func TestMFAEnrollmentLoginAndDisableFlow(t *testing.T) {
	_, audit, state, handler := newAuthAPITestServer(t, func(cfg *config.Config) {
		withConsoleLogin(cfg, true)
	})
	now := time.Now()

	w := authRequest(t, handler, http.MethodGet, "/api/v1/auth/mfa/status", "root-token", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("mfa status = %d body = %s", w.Code, w.Body.String())
	}
	var status mfaStatusResponse
	decodeAPIEnvelope(t, w, &status)
	if !status.Enabled || status.Enrolled || status.Pending || status.RecoveryCodesRemaining != 0 {
		t.Fatalf("initial mfa status = %#v", status)
	}

	w = authRequest(t, handler, http.MethodPost, "/api/v1/auth/mfa/enroll", "root-token", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("mfa enroll = %d body = %s", w.Code, w.Body.String())
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("enroll cache-control = %q", w.Header().Get("Cache-Control"))
	}
	var enrollment mfaEnrollResponse
	decodeAPIEnvelope(t, w, &enrollment)
	if enrollment.Secret == "" || !strings.HasPrefix(enrollment.OtpauthURL, "otpauth://totp/") ||
		!strings.Contains(enrollment.OtpauthURL, "issuer=LiveForge") || !strings.Contains(enrollment.OtpauthURL, "secret="+enrollment.Secret) {
		t.Fatalf("enrollment = %#v", enrollment)
	}

	w = authRequest(t, handler, http.MethodGet, "/api/v1/auth/mfa/status", "root-token", nil)
	decodeAPIEnvelope(t, w, &status)
	if status.Enrolled || !status.Pending {
		t.Fatalf("pending mfa status = %#v", status)
	}

	if w = authRequest(t, handler, http.MethodPost, "/api/v1/auth/mfa/activate", "root-token", map[string]any{"code": "000000"}); w.Code != http.StatusBadRequest {
		t.Fatalf("activate wrong code = %d body = %s", w.Code, w.Body.String())
	}
	code, err := totpCodeAt(enrollment.Secret, now)
	if err != nil {
		t.Fatalf("totpCodeAt: %v", err)
	}
	w = authRequest(t, handler, http.MethodPost, "/api/v1/auth/mfa/activate", "root-token", map[string]any{"code": code})
	if w.Code != http.StatusOK {
		t.Fatalf("mfa activate = %d body = %s", w.Code, w.Body.String())
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("activate cache-control = %q", w.Header().Get("Cache-Control"))
	}
	var activated mfaActivateResponse
	decodeAPIEnvelope(t, w, &activated)
	if !activated.Enabled || len(activated.RecoveryCodes) != 8 {
		t.Fatalf("activated = %#v", activated)
	}
	for _, recovery := range activated.RecoveryCodes {
		if len(recovery) != 11 || recovery[5] != '-' {
			t.Fatalf("recovery code shape = %q", recovery)
		}
	}

	w = authRequest(t, handler, http.MethodGet, "/api/v1/auth/mfa/status", "root-token", nil)
	decodeAPIEnvelope(t, w, &status)
	if !status.Enrolled || status.Pending || status.RecoveryCodesRemaining != 8 || status.ActivatedAt == nil {
		t.Fatalf("enrolled mfa status = %#v", status)
	}
	if w = authRequest(t, handler, http.MethodPost, "/api/v1/auth/mfa/enroll", "root-token", nil); w.Code != http.StatusConflict {
		t.Fatalf("enroll twice = %d body = %s", w.Code, w.Body.String())
	}

	// Password login now stops at the MFA step instead of issuing a session.
	w = consoleFormRequest(t, handler, url.Values{"username": {"admin"}, "password": {"pass123"}, "redirect": {"/console"}})
	if w.Code != http.StatusOK {
		t.Fatalf("password login with mfa = %d body = %s", w.Code, w.Body.String())
	}
	if body := w.Body.String(); !strings.Contains(body, `name="stage" value="mfa"`) || !strings.Contains(body, `name="code"`) {
		t.Fatalf("mfa page missing code form: %s", body)
	}
	if cookie := responseCookie(w, "lf_session"); cookie != nil {
		t.Fatalf("password login issued a session before MFA: %#v", cookie)
	}
	pending := responseCookie(w, "lf_mfa")
	if pending == nil || pending.Value == "" || !pending.HttpOnly || pending.MaxAge != 300 || pending.SameSite != http.SameSiteStrictMode {
		t.Fatalf("pending cookie = %#v", pending)
	}
	if w = authRequest(t, handler, http.MethodGet, "/console", "", nil); w.Code != http.StatusFound || w.Header().Get("Location") != "/console/login" {
		t.Fatalf("console without session = %d location=%q", w.Code, w.Header().Get("Location"))
	}

	// Wrong code is rejected, the pending cookie alone never grants access.
	w = consoleFormRequest(t, handler, url.Values{"stage": {"mfa"}, "code": {"999999"}, "redirect": {"/console"}}, pending)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "Invalid verification code") {
		t.Fatalf("wrong mfa code = %d body = %s", w.Code, w.Body.String())
	}
	if cookie := responseCookie(w, "lf_session"); cookie != nil {
		t.Fatalf("wrong mfa code issued a session: %#v", cookie)
	}

	// A stage=mfa post without the pending cookie is bounced back to login.
	w = consoleFormRequest(t, handler, url.Values{"stage": {"mfa"}, "code": {code}, "redirect": {"/console"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/console/login" {
		t.Fatalf("mfa without pending cookie = %d location=%q", w.Code, w.Header().Get("Location"))
	}

	// The activation code cannot be replayed; the next step code succeeds.
	nextCode, err := totpCodeAt(enrollment.Secret, now.Add(30*time.Second))
	if err != nil {
		t.Fatalf("next totpCodeAt: %v", err)
	}
	w = consoleFormRequest(t, handler, url.Values{"stage": {"mfa"}, "code": {nextCode}, "redirect": {"/console"}}, pending)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/console" {
		t.Fatalf("mfa login = %d location=%q body=%s", w.Code, w.Header().Get("Location"), w.Body.String())
	}
	session := responseCookie(w, "lf_session")
	if session == nil || !strings.HasPrefix(session.Value, "v2.") || !session.HttpOnly || session.SameSite != http.SameSiteStrictMode || session.MaxAge != 86400 {
		t.Fatalf("session cookie = %#v", session)
	}
	cleared := responseCookie(w, "lf_mfa")
	if cleared == nil || cleared.MaxAge >= 0 {
		t.Fatalf("pending cookie was not cleared: %#v", cleared)
	}
	req := httptest.NewRequest(http.MethodGet, "/console", nil)
	req.AddCookie(session)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("console with mfa session = %d", w.Code)
	}

	// A session minted without the MFA flag is rejected while MFA is enrolled.
	unverified := generateSessionTokenV2(state.sessionSecretValue(), "admin", "admin", time.Hour, false, time.Now())
	req = httptest.NewRequest(http.MethodGet, "/console", nil)
	req.AddCookie(&http.Cookie{Name: "lf_session", Value: unverified}) // #nosec G124 -- request cookies carry only name/value; response cookie attributes are asserted separately.
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/console/login" {
		t.Fatalf("unverified v2 session = %d location=%q", w.Code, w.Header().Get("Location"))
	}

	// Failed MFA attempts are audited; successful enrollment is audited too.
	var sawMFAAudit, sawLoginFailure bool
	for _, entry := range audit.Entries() {
		if entry.Action == "mfa:write" && entry.Result == "success" {
			sawMFAAudit = true
		}
		if entry.Action == "console:login" && entry.Result == "unauthorized" {
			sawLoginFailure = true
		}
	}
	if !sawMFAAudit || !sawLoginFailure {
		t.Fatalf("audit entries = %#v", audit.Entries())
	}

	// Disable requires a valid code; a recovery code works and is consumed.
	if w = authRequest(t, handler, http.MethodPost, "/api/v1/auth/mfa/disable", "root-token", map[string]any{"code": "wrong-code"}); w.Code != http.StatusBadRequest {
		t.Fatalf("disable wrong code = %d body = %s", w.Code, w.Body.String())
	}
	w = authRequest(t, handler, http.MethodPost, "/api/v1/auth/mfa/disable", "root-token", map[string]any{"code": activated.RecoveryCodes[0]})
	if w.Code != http.StatusOK {
		t.Fatalf("disable with recovery code = %d body = %s", w.Code, w.Body.String())
	}
	if w = authRequest(t, handler, http.MethodPost, "/api/v1/auth/mfa/disable", "root-token", map[string]any{"code": activated.RecoveryCodes[1]}); w.Code != http.StatusConflict {
		t.Fatalf("disable when not enrolled = %d body = %s", w.Code, w.Body.String())
	}
	w = authRequest(t, handler, http.MethodGet, "/api/v1/auth/mfa/status", "root-token", nil)
	decodeAPIEnvelope(t, w, &status)
	if status.Enabled != true || status.Enrolled || status.RecoveryCodesRemaining != 0 {
		t.Fatalf("status after disable = %#v", status)
	}

	// Without enrolled MFA the password login issues a v2 session directly.
	w = consoleFormRequest(t, handler, url.Values{"username": {"admin"}, "password": {"pass123"}, "redirect": {"/console"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("password login after disable = %d body = %s", w.Code, w.Body.String())
	}
	if session := responseCookie(w, "lf_session"); session == nil || !strings.HasPrefix(session.Value, "v2.") {
		t.Fatalf("session after disable = %#v", session)
	}

	// Wrong passwords keep the legacy failure page.
	w = consoleFormRequest(t, handler, url.Values{"username": {"admin"}, "password": {"wrong"}})
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "Invalid username or password") {
		t.Fatalf("wrong password = %d body = %s", w.Code, w.Body.String())
	}
}

func TestMFAEndpointGuards(t *testing.T) {
	t.Run("feature disabled", func(t *testing.T) {
		_, _, _, handler := newAuthAPITestServer(t, func(cfg *config.Config) {
			withConsoleLogin(cfg, false)
		})
		if w := authRequest(t, handler, http.MethodPost, "/api/v1/auth/mfa/enroll", "root-token", nil); w.Code != http.StatusForbidden {
			t.Fatalf("enroll while disabled = %d body = %s", w.Code, w.Body.String())
		}
		w := authRequest(t, handler, http.MethodGet, "/api/v1/auth/mfa/status", "root-token", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("status while disabled = %d body = %s", w.Code, w.Body.String())
		}
		var status mfaStatusResponse
		decodeAPIEnvelope(t, w, &status)
		if status.Enabled || status.Enrolled {
			t.Fatalf("status while disabled = %#v", status)
		}
	})

	t.Run("no state path", func(t *testing.T) {
		_, _, _, handler := newAuthAPITestServer(t, func(cfg *config.Config) {
			withConsoleLogin(cfg, true)
			cfg.API.Auth.StatePath = ""
		})
		if w := authRequest(t, handler, http.MethodPost, "/api/v1/auth/mfa/enroll", "root-token", nil); w.Code != http.StatusForbidden {
			t.Fatalf("enroll without state path = %d body = %s", w.Code, w.Body.String())
		}
		if w := authRequest(t, handler, http.MethodPost, "/api/v1/auth/mfa/activate", "root-token", map[string]any{"code": "123456"}); w.Code != http.StatusForbidden {
			t.Fatalf("activate without state path = %d body = %s", w.Code, w.Body.String())
		}
		if w := authRequest(t, handler, http.MethodPost, "/api/v1/auth/mfa/disable", "root-token", map[string]any{"code": "123456"}); w.Code != http.StatusForbidden {
			t.Fatalf("disable without state path = %d body = %s", w.Code, w.Body.String())
		}
	})

	t.Run("roles and validation", func(t *testing.T) {
		_, _, state, handler := newAuthAPITestServer(t, func(cfg *config.Config) {
			withConsoleLogin(cfg, true)
			withTenantTokens(cfg, tenantTestToken("team-a-admin", "admin", "team-a"))
		})
		viewer := tokenForTest(t, state)
		if w := authRequest(t, handler, http.MethodGet, "/api/v1/auth/mfa/status", viewer, nil); w.Code != http.StatusOK {
			t.Fatalf("viewer status = %d body = %s", w.Code, w.Body.String())
		}
		if w := authRequest(t, handler, http.MethodPost, "/api/v1/auth/mfa/enroll", viewer, nil); w.Code != http.StatusForbidden {
			t.Fatalf("viewer enroll = %d body = %s", w.Code, w.Body.String())
		}
		if w := authRequest(t, handler, http.MethodPost, "/api/v1/auth/mfa/enroll", "team-a-admin-token", nil); w.Code != http.StatusForbidden {
			t.Fatalf("tenant enroll = %d body = %s", w.Code, w.Body.String())
		}
		if w := authRequest(t, handler, http.MethodGet, "/api/v1/auth/mfa/status", "team-a-admin-token", nil); w.Code != http.StatusForbidden {
			t.Fatalf("tenant status = %d body = %s", w.Code, w.Body.String())
		}
		if w := authRequest(t, handler, http.MethodPost, "/api/v1/auth/mfa/activate", "root-token", map[string]any{"code": "123456"}); w.Code != http.StatusBadRequest {
			t.Fatalf("activate without enrollment = %d body = %s", w.Code, w.Body.String())
		}
		if w := authRequest(t, handler, http.MethodPost, "/api/v1/auth/mfa/disable", "root-token", map[string]any{"code": "123456"}); w.Code != http.StatusConflict {
			t.Fatalf("disable without enrollment = %d body = %s", w.Code, w.Body.String())
		}
		if w := rawAuthRequest(t, handler, http.MethodPost, "/api/v1/auth/mfa/activate", "root-token", `{"code":"123456","extra":true}`); w.Code != http.StatusBadRequest {
			t.Fatalf("activate unknown field = %d body = %s", w.Code, w.Body.String())
		}
		if w := rawAuthRequest(t, handler, http.MethodPost, "/api/v1/auth/mfa/disable", "root-token", `not-json`); w.Code != http.StatusBadRequest {
			t.Fatalf("disable invalid json = %d body = %s", w.Code, w.Body.String())
		}
	})
}

package api

import (
	"bytes"
	"html"
	"net/http"
	"net/url"
	"time"

	"github.com/im-pingo/liveforge/config"
)

// handleSecuredLoginWithAuth serves /console/login for password logins, the
// TOTP second step, and session issuance. When an auth state is configured the
// session is a v2 token signed with the state secret, so MFA enrollment can be
// enforced on every later request.
func handleSecuredLoginWithAuth(w http.ResponseWriter, r *http.Request, cfg config.APIConfig, state *authState, secure bool, audit *AuditStore, counters *SecurityCounters) {
	sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
	handleLoginWithAuth(sw, r, cfg, state, secure, audit)
	if r.Method != http.MethodPost || sw.status != http.StatusUnauthorized {
		return
	}
	if counters != nil {
		counters.authenticationFailures.Add(1)
	}
	audit.Record(AuditEntry{
		RequestID:  newRequestID(),
		Principal:  "unknown",
		Action:     "console:login",
		Resource:   "/console/login",
		Result:     "unauthorized",
		RemoteAddr: r.RemoteAddr,
	})
}

func handleLoginWithAuth(w http.ResponseWriter, r *http.Request, cfg config.APIConfig, state *authState, secure bool, audit *AuditStore) {
	passwordEnabled := cfg.Console.Username != ""
	switch r.Method {
	case http.MethodGet:
		redirect := consoleLoginRedirect(r.URL.Query().Get("redirect"))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(renderLoginVariant(loginHTML, redirect, cfg.Auth.OIDC.Enabled, passwordEnabled)) // #nosec G705 -- renderLoginPage HTML-escapes the sanitized redirect target.
		return
	case http.MethodPost:
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	if r.FormValue("stage") == mfaPendingStage {
		handleMFALoginStep(w, r, cfg, state, secure, audit)
		return
	}
	redirect := consoleLoginRedirect(r.FormValue("redirect"))
	username := r.FormValue("username")
	password := r.FormValue("password")
	// An OIDC-only deployment has no local password; empty credentials must
	// never match an empty configured username.
	if !passwordEnabled || !secureEqual(username, cfg.Console.Username) || !secureEqual(password, cfg.Console.Password) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write(renderLoginVariant(loginFailHTML, redirect, cfg.Auth.OIDC.Enabled, passwordEnabled))
		return
	}
	if state.enabled() {
		if enrolled, _ := state.mfaStatus(); enrolled {
			http.SetCookie(w, &http.Cookie{ // #nosec G124 -- Secure follows the console's TLS policy, including explicitly configured HTTP listeners.
				Name:     mfaPendingCookie,
				Value:    signMFAPending(state.sessionSecretValue(), redirect, time.Now()),
				Path:     "/",
				HttpOnly: true,
				Secure:   secure,
				SameSite: http.SameSiteStrictMode,
				MaxAge:   int(mfaPendingTTL / time.Second),
			})
			writeMFAPage(w, http.StatusOK, "")
			return
		}
	}
	issueConsoleSession(w, r, cfg, state, secure, false, redirect)
}

// handleMFALoginStep completes a password login that stopped at the MFA step.
// The redirect target and expiry come from the signed pending cookie, never
// from the form body.
func handleMFALoginStep(w http.ResponseWriter, r *http.Request, cfg config.APIConfig, state *authState, secure bool, audit *AuditStore) {
	if !state.enabled() {
		http.Redirect(w, r, "/console/login", http.StatusSeeOther)
		return
	}
	pending, err := r.Cookie(mfaPendingCookie)
	if err != nil {
		http.Redirect(w, r, "/console/login", http.StatusSeeOther)
		return
	}
	now := time.Now()
	redirect, ok := parseMFAPending(state.sessionSecretValue(), pending.Value, now)
	if !ok {
		http.SetCookie(w, clearConsoleCookie(mfaPendingCookie, secure))
		http.Redirect(w, r, "/console/login", http.StatusSeeOther)
		return
	}
	if err := state.verifyMFACode(r.FormValue("code"), now); err != nil {
		writeMFAPage(w, http.StatusUnauthorized, "Invalid verification code")
		return
	}
	http.SetCookie(w, clearConsoleCookie(mfaPendingCookie, secure))
	audit.Record(AuditEntry{
		RequestID:  newRequestID(),
		Principal:  cfg.Console.Username,
		Role:       defaultRole(cfg.Console.Role),
		Action:     "console:login",
		Resource:   "/console/login",
		Result:     "success",
		RemoteAddr: r.RemoteAddr,
	})
	issueConsoleSession(w, r, cfg, state, secure, true, redirect)
}

func clearConsoleCookie(name string, secure bool) *http.Cookie {
	return &http.Cookie{ // #nosec G124 -- Secure follows the console's TLS policy, including explicitly configured HTTP listeners.
		Name: name, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode,
	}
}

func issueConsoleSession(w http.ResponseWriter, r *http.Request, cfg config.APIConfig, state *authState, secure, mfa bool, redirect string) {
	var token string
	if state.enabled() {
		token = generateSessionTokenV2(state.sessionSecretValue(), cfg.Console.Username, defaultRole(cfg.Console.Role), consoleSessionTTL, mfa, time.Now())
	} else {
		token = generateSessionToken(cfg.Console)
	}
	http.SetCookie(w, &http.Cookie{ // #nosec G124 -- Secure follows the console's TLS policy, including explicitly configured HTTP listeners.
		Name:     "lf_session",
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(consoleSessionTTL / time.Second),
	})
	http.Redirect(w, r, consoleLoginRedirect(redirect), http.StatusSeeOther)
}

func writeMFAPage(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(renderMFAPage(message))
}

func renderMFAPage(message string) []byte {
	block := []byte("")
	if message != "" {
		block = []byte(`<div class="error">` + html.EscapeString(message) + `</div>`)
	}
	return bytes.Replace(mfaHTML, []byte("<!--LF_ERROR-->"), block, 1)
}

// renderLoginVariant extends renderLoginPage with the OIDC single sign-on link
// and hides the password form when no local console username is configured.
func renderLoginVariant(page []byte, redirect string, oidcEnabled, passwordEnabled bool) []byte {
	out := renderLoginPage(page, redirect)
	if !passwordEnabled {
		const startMarker = "<!--LF_PASSWORD_START-->"
		const endMarker = "<!--LF_PASSWORD_END-->"
		start := bytes.Index(out, []byte(startMarker))
		end := bytes.Index(out, []byte(endMarker))
		if start >= 0 && end > start {
			out = append(out[:start], out[end+len(endMarker):]...)
		}
	}
	sso := []byte("")
	if oidcEnabled {
		sso = []byte(`<a class="sso" href="/console/oidc/login?redirect=` + url.QueryEscape(consoleLoginRedirect(redirect)) + `">Sign in with SSO</a>`)
	}
	return bytes.Replace(out, []byte("<!--LF_OIDC-->"), sso, 1)
}

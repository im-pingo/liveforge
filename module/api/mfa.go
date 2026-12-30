package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	mfaMaxBodyBytes   = 16 << 10
	mfaPendingCookie  = "lf_mfa"
	mfaPendingStage   = "mfa"
	mfaPendingTTL     = 5 * time.Minute
	consoleSessionTTL = 24 * time.Hour
)

// mfaStatusResponse describes TOTP enrollment for the console principal.
type mfaStatusResponse struct {
	Enabled                bool       `json:"enabled"`
	Enrolled               bool       `json:"enrolled"`
	Pending                bool       `json:"pending"`
	ActivatedAt            *time.Time `json:"activated_at,omitempty"`
	RecoveryCodesRemaining int        `json:"recovery_codes_remaining"`
	Issuer                 string     `json:"issuer,omitempty"`
}

// mfaEnrollResponse returns the pending TOTP secret and otpauth URI. The
// secret is only shown while enrollment is pending.
type mfaEnrollResponse struct {
	Secret     string `json:"secret"`
	OtpauthURL string `json:"otpauth_url"`
}

// mfaActivateResponse returns the single-use recovery codes exactly once.
type mfaActivateResponse struct {
	Enabled       bool     `json:"enabled"`
	RecoveryCodes []string `json:"recovery_codes"`
}

type mfaCodeRequest struct {
	Code string `json:"code"`
}

func (h *Handlers) mfaIssuer() string {
	issuer := strings.TrimSpace(h.server.Config().API.Auth.MFA.Issuer)
	if issuer == "" {
		return "LiveForge"
	}
	return issuer
}

func (h *Handlers) handleMFAStatus(w http.ResponseWriter, r *http.Request) {
	cfg := h.server.Config().API
	status := mfaStatusResponse{Enabled: cfg.Auth.MFA.Enabled, Issuer: h.mfaIssuer()}
	if h.auth.enabled() {
		enrolled, activatedAt, pending, remaining := h.auth.mfaSummary()
		status.Enrolled = enrolled
		status.Pending = pending
		status.RecoveryCodesRemaining = remaining
		if !activatedAt.IsZero() {
			activated := activatedAt
			status.ActivatedAt = &activated
		}
	}
	writeJSON(w, http.StatusOK, status)
}

func (h *Handlers) handleMFAEnroll(w http.ResponseWriter, r *http.Request) {
	cfg := h.server.Config().API
	if !cfg.Auth.MFA.Enabled {
		writeError(w, http.StatusForbidden, "mfa is disabled")
		return
	}
	if !h.auth.enabled() {
		writeError(w, http.StatusForbidden, "mfa requires api.auth.state_path")
		return
	}
	p, _ := principalFromContext(r.Context())
	account := strings.TrimSpace(cfg.Console.Username)
	if account == "" {
		account = p.Name
	}
	secret, uri, err := h.auth.beginMFAEnrollment(h.mfaIssuer(), account, time.Now())
	if err != nil {
		switch {
		case errors.Is(err, errMFAEnrolled):
			writeError(w, http.StatusConflict, "mfa is already enrolled")
		case errors.Is(err, errAuthDisabled):
			writeError(w, http.StatusForbidden, "mfa requires api.auth.state_path")
		default:
			writeError(w, http.StatusInternalServerError, "failed to start mfa enrollment")
		}
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, mfaEnrollResponse{Secret: secret, OtpauthURL: uri})
}

func (h *Handlers) handleMFAActivate(w http.ResponseWriter, r *http.Request) {
	cfg := h.server.Config().API
	if !cfg.Auth.MFA.Enabled {
		writeError(w, http.StatusForbidden, "mfa is disabled")
		return
	}
	if !h.auth.enabled() {
		writeError(w, http.StatusForbidden, "mfa requires api.auth.state_path")
		return
	}
	code, ok := decodeMFACode(w, r)
	if !ok {
		return
	}
	codes, err := h.auth.activateMFAAndReturnCodes(code, cfg.Auth.MFA.RecoveryCodes, time.Now())
	if err != nil {
		writeMFAError(w, err, "failed to activate mfa")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, mfaActivateResponse{Enabled: true, RecoveryCodes: codes})
}

func (h *Handlers) handleMFADisable(w http.ResponseWriter, r *http.Request) {
	if !h.auth.enabled() {
		writeError(w, http.StatusForbidden, "mfa requires api.auth.state_path")
		return
	}
	code, ok := decodeMFACode(w, r)
	if !ok {
		return
	}
	if err := h.auth.disableMFA(code, time.Now()); err != nil {
		writeMFAError(w, err, "failed to disable mfa")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"enabled": false})
}

// decodeMFACode leans on strict JSON decoding so unknown fields and trailing
// data are rejected before any TOTP verification happens.
func decodeMFACode(w http.ResponseWriter, r *http.Request) (string, bool) {
	var body mfaCodeRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, mfaMaxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return "", false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return "", false
	}
	code := strings.TrimSpace(body.Code)
	if code == "" {
		writeError(w, http.StatusBadRequest, "code is required")
		return "", false
	}
	return code, true
}

func writeMFAError(w http.ResponseWriter, err error, fallback string) {
	switch {
	case errors.Is(err, errMFAInvalidCode):
		writeError(w, http.StatusBadRequest, "invalid verification code")
	case errors.Is(err, errMFAEnrolled):
		writeError(w, http.StatusConflict, "mfa is already enrolled")
	case errors.Is(err, errMFAPending):
		writeError(w, http.StatusBadRequest, "mfa enrollment has not started")
	case errors.Is(err, errMFANotEnrolled):
		writeError(w, http.StatusConflict, "mfa is not enrolled")
	case errors.Is(err, errAuthDisabled):
		writeError(w, http.StatusForbidden, "mfa requires api.auth.state_path")
	default:
		writeError(w, http.StatusInternalServerError, fallback)
	}
}

// mfaPendingKey derives the cookie-signing key from the auth state session
// secret so pending logins survive restarts and cannot be forged.
func mfaPendingKey(secret []byte) []byte {
	h := sha256.New()
	h.Write([]byte("liveforge-mfa-pending:"))
	h.Write(secret)
	return h.Sum(nil)
}

// signMFAPending returns the signed short-lived cookie value carrying the
// post-login redirect target.
func signMFAPending(secret []byte, redirect string, now time.Time) string {
	payload := "v1." + strconv.FormatInt(now.Add(mfaPendingTTL).Unix(), 10) + "." +
		base64.RawURLEncoding.EncodeToString([]byte(consoleLoginRedirect(redirect)))
	mac := hmac.New(sha256.New, mfaPendingKey(secret))
	mac.Write([]byte(payload))
	return payload + "." + hex.EncodeToString(mac.Sum(nil))
}

// parseMFAPending verifies the pending-login cookie and returns its validated
// redirect target.
func parseMFAPending(secret []byte, value string, now time.Time) (string, bool) {
	parts := strings.Split(value, ".")
	if len(parts) != 4 || parts[0] != "v1" {
		return "", false
	}
	payload := strings.Join(parts[:3], ".")
	mac := hmac.New(sha256.New, mfaPendingKey(secret))
	mac.Write([]byte(payload))
	expected := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(parts[3]), []byte(expected)) {
		return "", false
	}
	expiry, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || now.Unix() >= expiry {
		return "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return "", false
	}
	return consoleLoginRedirect(string(raw)), true
}

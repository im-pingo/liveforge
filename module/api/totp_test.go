package api

import (
	"strings"
	"testing"
	"time"
)

// TestHOTPMatchesRFC6238Vectors pins the HOTP core used by TOTP to the RFC 6238
// reference vectors (SHA-1, ASCII secret "12345678901234567890", eight digits).
func TestHOTPMatchesRFC6238Vectors(t *testing.T) {
	secret := []byte("12345678901234567890")
	vectors := []struct {
		at   int64
		code string
	}{
		{59, "94287082"},
		{1111111109, "07081804"},
		{1111111111, "14050471"},
		{1234567890, "89005924"},
		{2000000000, "69279037"},
		{20000000000, "65353130"},
	}
	for _, v := range vectors {
		if got := hotpCode(secret, uint64(v.at/30), 8); got != v.code { // #nosec G115 -- RFC 6238 test vectors use non-negative times.
			t.Errorf("hotpCode(at=%d)=%q want %q", v.at, got, v.code)
		}
	}
}

func TestTOTPCodeAtUsesSixDigits(t *testing.T) {
	secret := totpEncoding.EncodeToString([]byte("12345678901234567890"))
	code, err := totpCodeAt(secret, time.Unix(59, 0))
	if err != nil {
		t.Fatalf("totpCodeAt: %v", err)
	}
	if code != "287082" {
		t.Fatalf("totpCodeAt(59)=%q want 287082", code)
	}
	code, err = totpCodeAt(secret, time.Unix(1111111109, 0))
	if err != nil {
		t.Fatalf("totpCodeAt: %v", err)
	}
	if code != "081804" {
		t.Fatalf("totpCodeAt(1111111109)=%q want 081804", code)
	}
}

func TestGenerateTOTPSecretIsBase32AndValidatesCodes(t *testing.T) {
	secret, err := generateTOTPSecret()
	if err != nil {
		t.Fatalf("generateTOTPSecret: %v", err)
	}
	if strings.Contains(secret, "=") || len(secret) != 32 {
		t.Fatalf("secret = %q, want 32 unpadded base32 characters", secret)
	}
	raw, err := totpEncoding.DecodeString(secret)
	if err != nil || len(raw) != totpSecretBytes {
		t.Fatalf("decode secret: %v len=%d", err, len(raw))
	}

	now := time.Unix(1_800_000_000, 0)
	code, err := totpCodeAt(secret, now)
	if err != nil {
		t.Fatalf("totpCodeAt: %v", err)
	}
	step, ok := validateTOTPCode(secret, code, now, 0)
	if !ok {
		t.Fatalf("validateTOTPCode rejected the current code")
	}
	if step != totpStep(now) {
		t.Fatalf("step = %d, want %d", step, totpStep(now))
	}
	for _, offset := range []time.Duration{-30 * time.Second, 30 * time.Second} {
		skewed, skewErr := totpCodeAt(secret, now.Add(offset))
		if skewErr != nil {
			t.Fatalf("totpCodeAt: %v", skewErr)
		}
		if _, ok := validateTOTPCode(secret, skewed, now, 0); !ok {
			t.Errorf("validateTOTPCode rejected a code within one period (%s)", offset)
		}
	}
	stale, err := totpCodeAt(secret, now.Add(-2*totpPeriod))
	if err != nil {
		t.Fatalf("totpCodeAt: %v", err)
	}
	if _, ok := validateTOTPCode(secret, stale, now, 0); ok {
		t.Errorf("validateTOTPCode accepted a code two periods old")
	}
	if _, ok := validateTOTPCode(secret, "12345", now, 0); ok {
		t.Errorf("validateTOTPCode accepted a five-digit code")
	}
	if _, ok := validateTOTPCode(secret, "abcdef", now, 0); ok {
		t.Errorf("validateTOTPCode accepted a non-numeric code")
	}
	if _, ok := validateTOTPCode("not-base32!", code, now, 0); ok {
		t.Errorf("validateTOTPCode accepted a malformed secret")
	}
	// Replay prevention: a code already used at this step must not validate
	// again when its step is recorded.
	if _, ok := validateTOTPCode(secret, code, now, step); ok {
		t.Errorf("validateTOTPCode replayed an already-used step")
	}
}

func TestRecoveryCodesAreUniqueAndNormalized(t *testing.T) {
	codes, err := generateRecoveryCodes(8)
	if err != nil {
		t.Fatalf("generateRecoveryCodes: %v", err)
	}
	if len(codes) != 8 {
		t.Fatalf("len(codes) = %d, want 8", len(codes))
	}
	seen := make(map[string]struct{}, len(codes))
	for _, code := range codes {
		if len(code) != 11 || code[5] != '-' {
			t.Fatalf("recovery code %q must be five base32 characters, a dash, and five more", code)
		}
		body := strings.ReplaceAll(code, "-", "")
		if _, ok := seen[body]; ok {
			t.Fatalf("duplicate recovery code %q", code)
		}
		seen[body] = struct{}{}
		for _, r := range body {
			if (r < 'a' || r > 'z') && (r < '2' || r > '7') {
				t.Fatalf("recovery code %q contains %q outside the lowercase base32 alphabet", code, r)
			}
		}
		if hashRecoveryCode(code) != hashRecoveryCode(strings.ToUpper(code)) {
			t.Errorf("hashRecoveryCode is not case-insensitive for %q", code)
		}
		if hashRecoveryCode(code) != hashRecoveryCode(strings.ReplaceAll(code, "-", " ")) {
			t.Errorf("hashRecoveryCode does not ignore separators for %q", code)
		}
	}
	if _, err := generateRecoveryCodes(0); err != nil {
		t.Errorf("generateRecoveryCodes(0): %v", err)
	}
}

package api

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" // #nosec G505 -- RFC 6238 TOTP authenticators require HMAC-SHA1.
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

const (
	totpPeriod      = 30 * time.Second
	totpDigits      = 6
	totpSkew        = 1
	totpSecretBytes = 20
)

// totpEncoding is RFC 4648 base32 without padding, the encoding authenticator
// apps expect in otpauth URLs.
var totpEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// generateTOTPSecret returns a fresh 160-bit secret encoded as unpadded base32.
func generateTOTPSecret() (string, error) {
	var raw [totpSecretBytes]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate TOTP secret: %w", err)
	}
	return totpEncoding.EncodeToString(raw[:]), nil
}

func decodeTOTPSecret(secret string) ([]byte, error) {
	secret = strings.ToUpper(strings.TrimSpace(secret))
	raw, err := totpEncoding.DecodeString(secret)
	if err != nil || len(raw) < 10 || len(raw) > 64 {
		return nil, fmt.Errorf("invalid TOTP secret")
	}
	return raw, nil
}

// hotpCode implements RFC 4226 dynamic truncation.
func hotpCode(secret []byte, counter uint64, digits int) string {
	var message [8]byte
	binary.BigEndian.PutUint64(message[:], counter)
	mac := hmac.New(sha1.New, secret)
	mac.Write(message[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	value := (uint32(sum[offset])&0x7f)<<24 |
		uint32(sum[offset+1])<<16 |
		uint32(sum[offset+2])<<8 |
		uint32(sum[offset+3])
	mod := uint32(1)
	for i := 0; i < digits; i++ {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", digits, value%mod)
}

func totpStep(at time.Time) int64 {
	return at.Unix() / int64(totpPeriod/time.Second)
}

func totpCodeAt(secret string, at time.Time) (string, error) {
	raw, err := decodeTOTPSecret(secret)
	if err != nil {
		return "", err
	}
	return hotpCode(raw, uint64(totpStep(at)), totpDigits), nil // #nosec G115 -- TOTP steps are non-negative.
}

// validateTOTPCode checks code against the current step plus one step of clock
// skew in each direction. Steps at or before afterStep are rejected so a code
// cannot be replayed after a successful use; pass 0 when replay tracking does
// not apply.
func validateTOTPCode(secret, code string, at time.Time, afterStep int64) (int64, bool) {
	code = strings.TrimSpace(code)
	if len(code) != totpDigits {
		return 0, false
	}
	for _, r := range code {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	raw, err := decodeTOTPSecret(secret)
	if err != nil {
		return 0, false
	}
	current := totpStep(at)
	for delta := int64(-totpSkew); delta <= int64(totpSkew); delta++ {
		step := current + delta
		if step <= afterStep {
			continue
		}
		candidate := hotpCode(raw, uint64(step), totpDigits) // #nosec G115 -- steps at or before afterStep are skipped above.
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(code)) == 1 {
			return step, true
		}
	}
	return 0, false
}

// generateRecoveryCodes returns n unique single-use codes shaped as
// "xxxxx-xxxxx" over the lowercase base32 alphabet.
func generateRecoveryCodes(n int) ([]string, error) {
	if n <= 0 {
		return nil, nil
	}
	codes := make([]string, 0, n)
	seen := make(map[string]struct{}, n)
	for len(codes) < n {
		var raw [7]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return nil, fmt.Errorf("generate recovery codes: %w", err)
		}
		encoded := strings.ToLower(totpEncoding.EncodeToString(raw[:]))[:10]
		code := encoded[:5] + "-" + encoded[5:]
		if _, ok := seen[code]; ok {
			continue
		}
		seen[code] = struct{}{}
		codes = append(codes, code)
	}
	return codes, nil
}

// normalizeRecoveryCode makes recovery code comparison forgiving across case,
// spaces, and the display dash.
func normalizeRecoveryCode(code string) string {
	code = strings.ToLower(strings.TrimSpace(code))
	code = strings.ReplaceAll(code, "-", "")
	code = strings.ReplaceAll(code, " ", "")
	return code
}

func hashRecoveryCode(code string) string {
	sum := sha256.Sum256([]byte(normalizeRecoveryCode(code)))
	return hex.EncodeToString(sum[:])
}

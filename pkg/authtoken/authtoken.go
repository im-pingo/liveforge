// Package authtoken mints HS256 JWTs compatible with the auth module's token
// mode. The CLI and the management API share it so viewer tokens issued from
// either path verify identically.
package authtoken

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Header is the fixed HS256 header accepted by the auth module.
const Header = `{"alg":"HS256","typ":"JWT"}`

// Claims is the JWT payload verified by the auth module.
type Claims struct {
	Sub    string `json:"sub"`
	Action string `json:"action"`
	Exp    int64  `json:"exp"`
	Iat    int64  `json:"iat"`
}

// Mint signs an HS256 JWT for the given action and stream key. The server
// verifies the signature with the auth rule's token secret and checks exp,
// action, and sub (the stream key) when present.
func Mint(secret, action, stream string, issuedAt, expiresAt time.Time) (string, error) {
	if strings.TrimSpace(secret) == "" {
		return "", errors.New("token secret is empty")
	}
	if strings.TrimSpace(action) == "" {
		return "", errors.New("token action is empty")
	}
	if !expiresAt.After(issuedAt) {
		return "", errors.New("token expiry must be after issue time")
	}
	claims := Claims{
		Sub:    stream,
		Action: action,
		Exp:    expiresAt.Unix(),
		Iat:    issuedAt.Unix(),
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", fmt.Errorf("encode token claims: %w", err)
	}
	headerPart := base64.RawURLEncoding.EncodeToString([]byte(Header))
	payloadPart := base64.RawURLEncoding.EncodeToString(payload)
	signingInput := headerPart + "." + payloadPart
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(signingInput))
	sigPart := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return signingInput + "." + sigPart, nil
}

// Verify checks a token minted by Mint. It returns the decoded claims when the
// signature matches, the token is not expired, and action and stream match the
// expected values. Empty expected action or stream skip those checks.
func Verify(secret, token, action, stream string, now time.Time) (Claims, error) {
	claims := Claims{}
	if strings.TrimSpace(secret) == "" {
		return claims, errors.New("token secret is empty")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return claims, errors.New("token format is invalid")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if !hmac.Equal(mac.Sum(nil), mustDecode(parts[2])) {
		return claims, errors.New("token signature is invalid")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return claims, errors.New("token payload is invalid")
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return claims, errors.New("token claims are invalid")
	}
	if claims.Exp > 0 && now.Unix() > claims.Exp {
		return claims, errors.New("token is expired")
	}
	if action != "" && claims.Action != action {
		return claims, errors.New("token action does not match")
	}
	if stream != "" && claims.Sub != "" && claims.Sub != stream {
		return claims, errors.New("token stream does not match")
	}
	return claims, nil
}

func mustDecode(value string) []byte {
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return nil
	}
	return decoded
}

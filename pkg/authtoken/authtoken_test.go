package authtoken

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestMintSignsHS256Token(t *testing.T) {
	issued := time.Unix(1700000000, 0)
	expires := issued.Add(15 * time.Minute)
	token, err := Mint("secret-value", "subscribe", "live/demo", issued, expires)
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d parts, want 3", len(parts))
	}
	header, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("decode header: %v", err)
	}
	if string(header) != Header {
		t.Fatalf("header = %s, want %s", header, Header)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	var claims Claims
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatalf("unmarshal claims: %v", err)
	}
	if claims.Sub != "live/demo" || claims.Action != "subscribe" || claims.Exp != expires.Unix() || claims.Iat != issued.Unix() {
		t.Fatalf("claims = %+v", claims)
	}
	mac := hmac.New(sha256.New, []byte("secret-value"))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(want), []byte(parts[2])) {
		t.Fatalf("signature mismatch: got %s want %s", parts[2], want)
	}
}

func TestMintRejectsInvalidInputs(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name   string
		secret string
		action string
		issued time.Time
		expiry time.Time
	}{
		{"empty secret", "", "subscribe", now, now.Add(time.Minute)},
		{"blank secret", "   ", "subscribe", now, now.Add(time.Minute)},
		{"empty action", "secret", " ", now, now.Add(time.Minute)},
		{"expiry not after issue", "secret", "subscribe", now, now},
		{"expiry before issue", "secret", "subscribe", now, now.Add(-time.Second)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Mint(tc.secret, tc.action, "live/demo", tc.issued, tc.expiry); err == nil {
				t.Fatal("expected error, got nil")
			}
		})
	}
}

func TestVerifyAcceptsMintedToken(t *testing.T) {
	issued := time.Unix(1700000000, 0)
	expires := issued.Add(10 * time.Minute)
	token, err := Mint("secret-value", "subscribe", "live/demo", issued, expires)
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	claims, err := Verify("secret-value", token, "subscribe", "live/demo", issued.Add(time.Minute))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if claims.Sub != "live/demo" || claims.Action != "subscribe" || claims.Exp != expires.Unix() {
		t.Fatalf("claims = %+v", claims)
	}
}

func TestVerifyRejectsBadTokens(t *testing.T) {
	issued := time.Unix(1700000000, 0)
	expires := issued.Add(10 * time.Minute)
	token, err := Mint("secret-value", "subscribe", "live/demo", issued, expires)
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	parts := strings.Split(token, ".")
	tampered := parts[0] + "." + parts[1] + "." + parts[2][:len(parts[2])-2] + "AA"
	cases := []struct {
		name    string
		secret  string
		token   string
		action  string
		stream  string
		now     time.Time
		wantErr bool
	}{
		{"wrong secret", "other-secret", token, "subscribe", "live/demo", issued, true},
		{"expired", "secret-value", token, "subscribe", "live/demo", expires.Add(time.Second), true},
		{"wrong action", "secret-value", token, "publish", "live/demo", issued, true},
		{"wrong stream", "secret-value", token, "subscribe", "live/other", issued, true},
		{"tampered signature", "secret-value", tampered, "subscribe", "live/demo", issued, true},
		{"malformed", "secret-value", "not-a-token", "subscribe", "live/demo", issued, true},
		{"empty secret", "", token, "subscribe", "live/demo", issued, true},
		{"valid", "secret-value", token, "subscribe", "live/demo", issued, false},
		{"unscoped checks", "secret-value", token, "", "", issued, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Verify(tc.secret, tc.token, tc.action, tc.stream, tc.now)
			if tc.wantErr && err == nil {
				t.Fatal("expected error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

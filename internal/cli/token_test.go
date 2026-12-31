package cli

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
)

func runSubcommand(t *testing.T, version string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code, handled := Main(args, version, &stdout, &stderr)
	if !handled {
		t.Fatalf("subcommand was not dispatched: %v", args)
	}
	return code, stdout.String(), stderr.String()
}

func verifyHS256(t *testing.T, token, secret string) bool {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d parts, want 3", len(parts))
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(want), []byte(parts[2]))
}

func decodeClaims(t *testing.T, token string) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d parts, want 3", len(parts))
	}
	header, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("decode header: %v", err)
	}
	if string(header) != jwtHeader {
		t.Fatalf("header = %s, want %s", header, jwtHeader)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatalf("unmarshal claims: %v", err)
	}
	return claims
}

func TestTokenMintsPublishAndSubscribeTokens(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "liveforge.yaml")
	if code, _, stderr := runInitCommand(t, "init", "-o", path); code != 0 {
		t.Fatalf("init failed: %s", stderr)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}

	cases := []struct {
		action string
		secret string
		other  string
	}{
		{"publish", cfg.Auth.Publish.Token.Secret, cfg.Auth.Subscribe.Token.Secret},
		{"subscribe", cfg.Auth.Subscribe.Token.Secret, cfg.Auth.Publish.Token.Secret},
	}
	for _, tc := range cases {
		t.Run(tc.action, func(t *testing.T) {
			before := time.Now().Unix()
			code, stdout, stderr := runSubcommand(t, "test", "token", "-c", path, "--action", tc.action, "--stream", "live/demo", "--ttl", "15m")
			after := time.Now().Unix()
			if code != 0 {
				t.Fatalf("token exit = %d, stderr = %s", code, stderr)
			}
			token := strings.TrimSpace(stdout)
			if strings.Count(token, ".") != 2 || strings.ContainsAny(token, " \n") {
				t.Fatalf("unexpected token output: %q", stdout)
			}
			if !verifyHS256(t, token, tc.secret) {
				t.Fatal("token signature does not verify with the configured secret")
			}
			if verifyHS256(t, token, tc.other) {
				t.Fatal("token signature must not verify with the other action secret")
			}
			claims := decodeClaims(t, token)
			if claims["sub"] != "live/demo" {
				t.Fatalf("sub = %v, want live/demo", claims["sub"])
			}
			if claims["action"] != tc.action {
				t.Fatalf("action = %v, want %s", claims["action"], tc.action)
			}
			exp, ok := claims["exp"].(float64)
			if !ok {
				t.Fatalf("exp claim missing or not a number: %v", claims["exp"])
			}
			if int64(exp) < before+15*60 || int64(exp) > after+15*60 {
				t.Fatalf("exp = %d, want within [%d, %d]", int64(exp), before+900, after+900)
			}
			iat, ok := claims["iat"].(float64)
			if !ok || int64(iat) < before || int64(iat) > after {
				t.Fatalf("iat = %v, want within [%d, %d]", claims["iat"], before, after)
			}
		})
	}
}

func TestTokenRejectsAuthDisabled(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "liveforge.yaml")
	content := "rtmp:\n  enabled: true\napi:\n  enabled: true\n  auth:\n    bearer_token: lf_test\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	code, stdout, stderr := runSubcommand(t, "test", "token", "-c", path, "--action", "subscribe", "--stream", "live/demo")
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	if stdout != "" {
		t.Fatalf("no token should be printed on failure, got %q", stdout)
	}
	if !strings.Contains(stderr, "auth is disabled") {
		t.Fatalf("stderr = %q, want auth disabled message", stderr)
	}
}

func TestTokenRejectsNonTokenMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "liveforge.yaml")
	if code, _, stderr := runInitCommand(t, "init", "-o", path); code != 0 {
		t.Fatalf("init failed: %s", stderr)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	replaced := strings.ReplaceAll(string(raw), "mode: token", "mode: callback")
	if replaced == string(raw) {
		t.Fatal("generated config did not contain token mode")
	}
	if err := os.WriteFile(path, []byte(replaced), 0o600); err != nil { // #nosec G703 -- path is the test temp config.
		t.Fatalf("write: %v", err)
	}
	code, _, stderr := runSubcommand(t, "test", "token", "-c", path, "--action", "publish", "--stream", "live/demo")
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr, "token mode is required") {
		t.Fatalf("stderr = %q, want token mode message", stderr)
	}
}

func TestTokenUsageErrors(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "liveforge.yaml")
	if code, _, stderr := runInitCommand(t, "init", "-o", path); code != 0 {
		t.Fatalf("init failed: %s", stderr)
	}
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"missing stream", []string{"token", "-c", path, "--action", "publish"}, "--stream is required"},
		{"bad action", []string{"token", "-c", path, "--action", "kick", "--stream", "live/demo"}, "--action must be publish or subscribe"},
		{"zero ttl", []string{"token", "-c", path, "--action", "publish", "--stream", "live/demo", "--ttl", "0s"}, "--ttl must be greater than zero"},
		{"negative ttl", []string{"token", "-c", path, "--action", "publish", "--stream", "live/demo", "--ttl", "-1m"}, "--ttl must be greater than zero"},
		{"stream whitespace", []string{"token", "-c", path, "--action", "publish", "--stream", "live/ de mo"}, "--stream must not contain whitespace"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runSubcommand(t, "test", tc.args...)
			if code != 2 {
				t.Fatalf("exit = %d, want 2 (stderr %s)", code, stderr)
			}
			if stdout != "" {
				t.Fatalf("stdout = %q, want empty", stdout)
			}
			if !strings.Contains(stderr, tc.want) {
				t.Fatalf("stderr = %q, want %q", stderr, tc.want)
			}
		})
	}
}

func TestTokenMissingConfig(t *testing.T) {
	code, _, stderr := runSubcommand(t, "test", "token", "-c", filepath.Join(t.TempDir(), "absent.yaml"), "--action", "publish", "--stream", "live/demo")
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr, "load config") {
		t.Fatalf("stderr = %q, want load config error", stderr)
	}
}

func TestMintAuthTokenRejectsEmptySecret(t *testing.T) {
	now := time.Now()
	if _, err := MintAuthToken("  ", "publish", "live/demo", now, now.Add(time.Minute)); err == nil {
		t.Fatal("expected error for empty secret")
	}
}

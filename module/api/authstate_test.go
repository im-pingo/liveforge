package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
)

func authStateConfig(t *testing.T, dir string) config.APIAuthConfig {
	t.Helper()
	cfg := config.Defaults()
	cfg.API.Auth.StatePath = filepath.Join(dir, "auth-state.json")
	cfg.API.Auth.APIKeys.Enabled = true
	cfg.API.Auth.APIKeys.MaxKeys = 5
	cfg.API.Auth.MFA.Enabled = true
	return cfg.API.Auth
}

func TestAuthStateCreatesPrivateFileAndStoresOnlyHashes(t *testing.T) {
	dir := t.TempDir()
	cfg := authStateConfig(t, dir)

	state, err := openAuthState(cfg)
	if err != nil {
		t.Fatalf("openAuthState: %v", err)
	}
	path := cfg.StatePath
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("state file was not created: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("state file mode = %04o, want 0600", info.Mode().Perm())
	}

	now := time.Unix(1_800_000_000, 0)
	expires := now.Add(time.Hour)
	token, record, err := state.createAPIKey(apiKeySpec{
		Name: "ci", Role: "operator", Scopes: []string{"streams:read"}, Tenant: "acme", ExpiresAt: &expires,
	}, "admin", 5, now)
	if err != nil {
		t.Fatalf("createAPIKey: %v", err)
	}
	if !strings.HasPrefix(token, "lfk_") || !strings.Contains(token, record.ID) {
		t.Fatalf("token = %q, want lfk_ prefix carrying id %q", token, record.ID)
	}
	if record.Role != "operator" || record.Tenant != "acme" || len(record.Scopes) != 1 {
		t.Fatalf("record = %+v", record)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if strings.Contains(string(raw), token) {
		t.Fatalf("state file must not contain the plaintext API key")
	}
	var stored struct {
		Version       int            `json:"version"`
		SessionSecret string         `json:"session_secret"`
		APIKeys       []apiKeyRecord `json:"api_keys"`
	}
	if err = json.Unmarshal(raw, &stored); err != nil {
		t.Fatalf("state file is not valid JSON: %v", err)
	}
	if stored.Version != 1 || len(stored.APIKeys) != 1 || len(stored.APIKeys[0].Hash) != 64 {
		t.Fatalf("stored state = %+v", stored)
	}
	if stored.SessionSecret == "" {
		t.Fatalf("session_secret was not generated")
	}

	// Verification succeeds for the live token and reports the record.
	got, ok := state.verifyAPIKey(token, now)
	if !ok || got.ID != record.ID || got.Tenant != "acme" {
		t.Fatalf("verifyAPIKey = %+v, %v", got, ok)
	}
	if _, ok := state.verifyAPIKey(token+"x", now); ok {
		t.Fatalf("verifyAPIKey accepted a modified token")
	}
	if _, ok := state.verifyAPIKey(token, expires.Add(time.Second)); ok {
		t.Fatalf("verifyAPIKey accepted an expired token")
	}
	if views := state.listAPIKeys(expires.Add(time.Second)); len(views) != 1 {
		t.Fatalf("listAPIKeys should still list expired records")
	}

	// Reopening restores the same session secret and accepts the token.
	reopened, err := openAuthState(cfg)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if string(reopened.sessionSecretValue()) != string(state.sessionSecretValue()) {
		t.Fatalf("session secret changed across reopen")
	}
	if _, ok := reopened.verifyAPIKey(token, now); !ok {
		t.Fatalf("reopened state rejected a valid token")
	}
}

func TestAuthStateRevokeAndLimit(t *testing.T) {
	dir := t.TempDir()
	cfg := authStateConfig(t, dir)
	cfg.APIKeys.MaxKeys = 2
	state, err := openAuthState(cfg)
	if err != nil {
		t.Fatalf("openAuthState: %v", err)
	}
	now := time.Unix(1_800_000_000, 0)
	token1, rec1, err := state.createAPIKey(apiKeySpec{Name: "one", Role: "viewer"}, "admin", cfg.APIKeys.MaxKeys, now)
	if err != nil {
		t.Fatalf("create first: %v", err)
	}
	if _, _, err := state.createAPIKey(apiKeySpec{Name: "two", Role: "viewer"}, "admin", cfg.APIKeys.MaxKeys, now); err != nil {
		t.Fatalf("create second: %v", err)
	}
	if _, _, err := state.createAPIKey(apiKeySpec{Name: "three", Role: "viewer"}, "admin", cfg.APIKeys.MaxKeys, now); err == nil {
		t.Fatalf("createAPIKey exceeded max_keys without an error")
	}
	if err := state.revokeAPIKey("missing", now); err == nil {
		t.Fatalf("revokeAPIKey accepted an unknown id")
	}
	if err := state.revokeAPIKey(rec1.ID, now); err != nil {
		t.Fatalf("revokeAPIKey: %v", err)
	}
	if _, ok := state.verifyAPIKey(token1, now); ok {
		t.Fatalf("verifyAPIKey accepted a revoked token")
	}
	if err := state.revokeAPIKey(rec1.ID, now); err == nil {
		t.Fatalf("revokeAPIKey accepted an already revoked key")
	}
	views := state.listAPIKeys(now)
	if len(views) != 2 || views[0].RevokedAt == nil || views[0].Active {
		t.Fatalf("listAPIKeys after revoke = %+v", views)
	}
	if _, _, err := state.createAPIKey(apiKeySpec{Name: "four", Role: "viewer"}, "admin", cfg.APIKeys.MaxKeys, now); err != nil {
		t.Fatalf("create after revoke should free a slot: %v", err)
	}
}

func TestAuthStateRejectsUnsafeOrCorruptFiles(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	for _, tt := range []struct {
		name  string
		setup func(t *testing.T, path string)
	}{
		{"world readable", func(t *testing.T, path string) {
			t.Helper()
			if err := os.WriteFile(path, []byte(`{"version":1,"session_secret":"00"}`), 0o644); err != nil { // #nosec G306 -- intentional world-readable fixture verifies rejection.
				t.Fatal(err)
			}
		}},
		{"symlink", func(t *testing.T, path string) {
			t.Helper()
			target := path + ".target"
			if err := os.WriteFile(target, []byte(`{"version":1}`), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
		}},
		{"corrupt", func(t *testing.T, path string) {
			t.Helper()
			if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"unknown version", func(t *testing.T, path string) {
			t.Helper()
			if err := os.WriteFile(path, []byte(`{"version":99}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := authStateConfig(t, dir)
			tt.setup(t, cfg.StatePath)
			if _, err := openAuthState(cfg); err == nil {
				t.Fatalf("openAuthState accepted an unsafe or corrupt state file")
			}
		})
	}
	_ = now
}

func TestAuthStateMFAEnrollmentLifecycle(t *testing.T) {
	dir := t.TempDir()
	cfg := authStateConfig(t, dir)
	state, err := openAuthState(cfg)
	if err != nil {
		t.Fatalf("openAuthState: %v", err)
	}
	now := time.Unix(1_800_000_000, 0)
	if enrolled, _ := state.mfaStatus(); enrolled {
		t.Fatalf("fresh state reports MFA enrolled")
	}
	secret, uri, err := state.beginMFAEnrollment("LiveForge", "admin")
	if err != nil {
		t.Fatalf("beginMFAEnrollment: %v", err)
	}
	if !strings.HasPrefix(uri, "otpauth://totp/") || !strings.Contains(uri, "secret="+secret) {
		t.Fatalf("otpauth URI = %q", uri)
	}
	code, err := totpCodeAt(secret, now)
	if err != nil {
		t.Fatalf("totpCodeAt: %v", err)
	}
	if err = state.activateMFA("000000", 8, now); err == nil {
		t.Fatalf("activateMFA accepted a wrong code")
	}
	recovery, err := state.activateMFAAndReturnCodes(code, 8, now)
	if err != nil {
		t.Fatalf("activateMFA: %v", err)
	}
	if len(recovery) != 8 {
		t.Fatalf("recovery codes = %d, want 8", len(recovery))
	}
	if enrolled, activated := state.mfaStatus(); !enrolled || activated.IsZero() {
		t.Fatalf("mfaStatus after activation = %v, %v", enrolled, activated)
	}
	// The activation code must not be replayable at login.
	if err := state.verifyMFACode(code, now); err == nil {
		t.Fatalf("verifyMFACode replayed the activation step")
	}
	// A recovery code works exactly once.
	if err := state.verifyMFACode(recovery[0], now); err != nil {
		t.Fatalf("verifyMFACode with recovery code: %v", err)
	}
	if err := state.verifyMFACode(recovery[0], now); err == nil {
		t.Fatalf("verifyMFACode accepted a reused recovery code")
	}
	// Disabling requires a valid recovery code; the used one no longer works.
	if err := state.disableMFA(recovery[0], now); err == nil {
		t.Fatalf("disableMFA accepted a used recovery code")
	}
	if err := state.disableMFA(recovery[1], now); err != nil {
		t.Fatalf("disableMFA: %v", err)
	}
	if enrolled, _ := state.mfaStatus(); enrolled {
		t.Fatalf("MFA still enrolled after disable")
	}
}

func TestSessionTokenV2RoundTripAndTamperResistance(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	now := time.Unix(1_800_000_000, 0)
	token := generateSessionTokenV2(key, "alice", "operator", 12*time.Hour, true, now)
	info, ok := parseSessionTokenV2(key, token, now)
	if !ok || info.Name != "alice" || info.Role != "operator" || !info.MFA {
		t.Fatalf("parseSessionTokenV2 = %+v, %v", info, ok)
	}
	if _, ok := parseSessionTokenV2(key, token, now.Add(13*time.Hour)); ok {
		t.Fatalf("expired session token accepted")
	}
	if _, ok := parseSessionTokenV2([]byte("another-secret-another-secret!!"), token, now); ok {
		t.Fatalf("session token accepted under a different key")
	}
	if _, ok := parseSessionTokenV2(key, strings.Replace(token, ".operator.", ".admin.", 1), now); ok {
		t.Fatalf("tampered session token accepted")
	}
	if _, ok := parseSessionTokenV2(key, generateSessionTokenV2(key, "a\nb", "viewer", time.Hour, false, now), now); ok {
		t.Fatalf("session token accepted a name containing the field separator")
	}
}

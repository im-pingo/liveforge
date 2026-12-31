package config

import (
	"strings"
	"testing"
	"time"
)

func enterpriseOIDCConfig() OIDCConfig {
	return OIDCConfig{
		Enabled:       true,
		Issuer:        "https://id.example.com",
		ClientID:      "liveforge-console",
		ClientSecret:  "client-secret",
		Scopes:        []string{"openid", "profile", "email"},
		UsernameClaim: "preferred_username",
		RoleClaim:     "roles",
		RoleMapping:   map[string][]string{"admin": {"liveforge-admins"}, "operator": {"liveforge-operators"}},
		DefaultRole:   "viewer",
		SessionTTL:    12 * time.Hour,
	}
}

func TestDefaultsIncludeEnterpriseAuthSettings(t *testing.T) {
	cfg := Defaults()
	if cfg.API.Auth.APIKeys.MaxKeys != 100 {
		t.Fatalf("api.auth.api_keys.max_keys default = %d, want 100", cfg.API.Auth.APIKeys.MaxKeys)
	}
	if cfg.API.Auth.MFA.Issuer != "LiveForge" || cfg.API.Auth.MFA.RecoveryCodes != 8 {
		t.Fatalf("api.auth.mfa defaults = %+v", cfg.API.Auth.MFA)
	}
	oidc := cfg.API.Auth.OIDC
	if oidc.DefaultRole != "viewer" || oidc.UsernameClaim != "preferred_username" || oidc.RoleClaim != "roles" || oidc.SessionTTL != 12*time.Hour {
		t.Fatalf("api.auth.oidc defaults = %+v", oidc)
	}
	if strings.Join(oidc.Scopes, " ") != "openid profile email" {
		t.Fatalf("api.auth.oidc.scopes default = %v", oidc.Scopes)
	}
	if cfg.Quota.Persist.Interval != 30*time.Second {
		t.Fatalf("quota.persist.interval default = %s, want 30s", cfg.Quota.Persist.Interval)
	}
	if err := Validate(cfg); err != nil {
		t.Fatalf("defaults must validate: %v", err)
	}
}

func TestValidateAPIAuthConfigAcceptsEnterpriseSettings(t *testing.T) {
	cfg := Defaults()
	cfg.API.Auth.StatePath = "~/liveforge/auth-state.json"
	cfg.API.Auth.APIKeys.Enabled = true
	cfg.API.Auth.MFA.Enabled = true
	cfg.API.Auth.OIDC = enterpriseOIDCConfig()
	cfg.API.Auth.Tokens = []APIAuthToken{{Name: "tenant-a", Token: "tok-a", Role: "operator", Tenant: "acme"}}
	cfg.Quota.Persist = QuotaPersistConfig{Enabled: true, Path: "~/liveforge/quota-state.json", Interval: time.Minute}
	if err := Validate(cfg); err != nil {
		t.Fatalf("Validate rejected valid enterprise auth config: %v", err)
	}
}

func TestValidateAPIAuthConfigRequiresStatePathForStatefulAuth(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Config)
	}{
		{"api keys", func(c *Config) { c.API.Auth.APIKeys.Enabled = true }},
		{"mfa", func(c *Config) { c.API.Auth.MFA.Enabled = true }},
		{"oidc", func(c *Config) { c.API.Auth.OIDC = enterpriseOIDCConfig() }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Defaults()
			tt.mutate(cfg)
			err := Validate(cfg)
			if err == nil || !strings.Contains(err.Error(), "api.auth.state_path") {
				t.Fatalf("Validate error = %v, want api.auth.state_path requirement", err)
			}
			cfg.API.Auth.StatePath = "/tmp/auth-state.json"
			if err := Validate(cfg); err != nil {
				t.Fatalf("Validate with state_path = %v", err)
			}
		})
	}
}

func TestValidateAPIAuthConfigRejectsInvalidValues(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"api keys max", func(c *Config) { c.API.Auth.StatePath = "/tmp/state.json"; c.API.Auth.APIKeys.MaxKeys = 10001 }, "api.auth.api_keys.max_keys"},
		{"api keys negative", func(c *Config) { c.API.Auth.StatePath = "/tmp/state.json"; c.API.Auth.APIKeys.MaxKeys = -1 }, "api.auth.api_keys.max_keys"},
		{"mfa issuer blank", func(c *Config) {
			c.API.Auth.StatePath = "/tmp/state.json"
			c.API.Auth.MFA.Enabled = true
			c.API.Auth.MFA.Issuer = "  "
		}, "api.auth.mfa.issuer"},
		{"mfa issuer newline", func(c *Config) { c.API.Auth.StatePath = "/tmp/state.json"; c.API.Auth.MFA.Issuer = "line\nbreak" }, "api.auth.mfa.issuer"},
		{"mfa recovery low", func(c *Config) { c.API.Auth.StatePath = "/tmp/state.json"; c.API.Auth.MFA.RecoveryCodes = 3 }, "api.auth.mfa.recovery_codes"},
		{"mfa recovery high", func(c *Config) { c.API.Auth.StatePath = "/tmp/state.json"; c.API.Auth.MFA.RecoveryCodes = 21 }, "api.auth.mfa.recovery_codes"},
		{"state path directory", func(c *Config) { c.API.Auth.StatePath = "/tmp/" }, "api.auth.state_path"},
		{"token tenant whitespace", func(c *Config) { c.API.Auth.Tokens = []APIAuthToken{{Token: "t", Role: "viewer", Tenant: "acme "}} }, "tenant"},
		{"token tenant long", func(c *Config) {
			c.API.Auth.Tokens = []APIAuthToken{{Token: "t", Role: "viewer", Tenant: strings.Repeat("a", 65)}}
		}, "tenant"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Defaults()
			tt.mutate(cfg)
			err := Validate(cfg)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Validate error = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestValidateAPIOIDCConfig(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*OIDCConfig)
		want   string
	}{
		{"issuer required", func(c *OIDCConfig) { c.Issuer = "" }, "api.auth.oidc.issuer"},
		{"issuer http", func(c *OIDCConfig) { c.Issuer = "http://id.example.com" }, "api.auth.oidc.issuer"},
		{"issuer query", func(c *OIDCConfig) { c.Issuer = "https://id.example.com?x=1" }, "api.auth.oidc.issuer"},
		{"client id required", func(c *OIDCConfig) { c.ClientID = " " }, "api.auth.oidc.client_id"},
		{"redirect relative", func(c *OIDCConfig) { c.RedirectURL = "/console/oidc/callback" }, "api.auth.oidc.redirect_url"},
		{"redirect http remote", func(c *OIDCConfig) { c.RedirectURL = "http://liveforge.example.com/console/oidc/callback" }, "api.auth.oidc.redirect_url"},
		{"bootstrap scope", func(c *OIDCConfig) { c.Scopes = []string{"openid", "bad scope"} }, "api.auth.oidc.scopes"},
		{"default role", func(c *OIDCConfig) { c.DefaultRole = "superuser" }, "api.auth.oidc.default_role"},
		{"role mapping role", func(c *OIDCConfig) { c.RoleMapping = map[string][]string{"superuser": {"x"}} }, "api.auth.oidc.role_mapping"},
		{"role mapping empty", func(c *OIDCConfig) { c.RoleMapping = map[string][]string{"admin": {}} }, "api.auth.oidc.role_mapping"},
		{"role mapping blank value", func(c *OIDCConfig) { c.RoleMapping = map[string][]string{"admin": {" "}} }, "api.auth.oidc.role_mapping"},
		{"session ttl low", func(c *OIDCConfig) { c.SessionTTL = time.Minute }, "api.auth.oidc.session_ttl"},
		{"session ttl high", func(c *OIDCConfig) { c.SessionTTL = 8 * 24 * time.Hour }, "api.auth.oidc.session_ttl"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oidc := enterpriseOIDCConfig()
			tt.mutate(&oidc)
			cfg := Defaults()
			cfg.API.Auth.StatePath = "/tmp/state.json"
			cfg.API.Auth.OIDC = oidc
			err := Validate(cfg)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Validate error = %v, want substring %q", err, tt.want)
			}
		})
	}

	loopback := enterpriseOIDCConfig()
	loopback.Issuer = "http://127.0.0.1:9999"
	loopback.RedirectURL = "http://127.0.0.1:8090/console/oidc/callback"
	loopback.RoleMapping = nil
	loopback.DefaultRole = ""
	cfg := Defaults()
	cfg.API.Auth.StatePath = "/tmp/state.json"
	cfg.API.Auth.OIDC = loopback
	if err := Validate(cfg); err != nil {
		t.Fatalf("loopback OIDC config rejected: %v", err)
	}
}

func TestValidateQuotaPersistConfig(t *testing.T) {
	tests := []struct {
		name string
		cfg  QuotaPersistConfig
		want string
	}{
		{"enabled without path", QuotaPersistConfig{Enabled: true}, "quota.persist.path"},
		{"path is directory", QuotaPersistConfig{Enabled: true, Path: "/tmp/"}, "quota.persist.path"},
		{"interval too small", QuotaPersistConfig{Enabled: true, Path: "/tmp/q.json", Interval: 100 * time.Millisecond}, "quota.persist.interval"},
		{"interval too large", QuotaPersistConfig{Enabled: true, Path: "/tmp/q.json", Interval: 2 * time.Hour}, "quota.persist.interval"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Defaults()
			cfg.Quota.Persist = tt.cfg
			err := Validate(cfg)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Validate error = %v, want substring %q", err, tt.want)
			}
		})
	}
	cfg := Defaults()
	cfg.Quota.Persist = QuotaPersistConfig{Enabled: true, Path: "~/liveforge/quota-state.json"}
	if err := Validate(cfg); err != nil {
		t.Fatalf("valid quota persist rejected: %v", err)
	}
}

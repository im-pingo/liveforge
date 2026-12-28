package config

import (
	"strings"
	"testing"
)

func TestValidateAPIOAuthConfigDisabledAllowsZeroValues(t *testing.T) {
	if err := ValidateAPIOAuthConfig(APIOAuthConfig{}); err != nil {
		t.Fatalf("disabled OAuth should accept zero values: %v", err)
	}
}

func TestValidateAPIOAuthConfigAcceptsEnabled(t *testing.T) {
	cfg := APIOAuthConfig{
		Enabled:              true,
		Resource:             "https://mcp.example.com/mcp",
		AuthorizationServers: []string{"https://auth.example.com", "http://127.0.0.1:9000", "http://localhost:9001"},
		ScopesSupported:      []string{"mcp:read", "openid"},
	}
	if err := ValidateAPIOAuthConfig(cfg); err != nil {
		t.Fatalf("enabled OAuth config should be valid: %v", err)
	}
}

func TestValidateAPIOAuthConfigRejectsInvalidValues(t *testing.T) {
	cases := []struct {
		name string
		cfg  APIOAuthConfig
		want string
	}{
		{
			name: "enabled without authorization servers",
			cfg:  APIOAuthConfig{Enabled: true},
			want: "authorization_servers must list at least one",
		},
		{
			name: "relative resource",
			cfg:  APIOAuthConfig{Resource: "/mcp"},
			want: "api.oauth.resource",
		},
		{
			name: "non-http resource",
			cfg:  APIOAuthConfig{Resource: "ftp://mcp.example.com/mcp"},
			want: "api.oauth.resource",
		},
		{
			name: "resource with query",
			cfg:  APIOAuthConfig{Resource: "https://mcp.example.com/mcp?x=1"},
			want: "api.oauth.resource",
		},
		{
			name: "empty authorization server",
			cfg:  APIOAuthConfig{AuthorizationServers: []string{"  "}},
			want: "authorization_servers[0] must not be empty",
		},
		{
			name: "plain http authorization server",
			cfg:  APIOAuthConfig{AuthorizationServers: []string{"http://auth.example.com"}},
			want: "must use https",
		},
		{
			name: "authorization server with query",
			cfg:  APIOAuthConfig{AuthorizationServers: []string{"https://auth.example.com?x=1"}},
			want: "issuer URL",
		},
		{
			name: "duplicate authorization server",
			cfg:  APIOAuthConfig{AuthorizationServers: []string{"https://auth.example.com", "https://auth.example.com"}},
			want: "duplicate issuer",
		},
		{
			name: "empty scope",
			cfg:  APIOAuthConfig{ScopesSupported: []string{""}},
			want: "scopes_supported[0]",
		},
		{
			name: "scope with space",
			cfg:  APIOAuthConfig{ScopesSupported: []string{"mcp read"}},
			want: "scopes_supported[0]",
		},
		{
			name: "scope with surrounding whitespace",
			cfg:  APIOAuthConfig{ScopesSupported: []string{" mcp:read"}},
			want: "scopes_supported[0]",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateAPIOAuthConfig(tc.cfg)
			if err == nil {
				t.Fatalf("expected error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestValidateAPITokenResources(t *testing.T) {
	base := func() *Config {
		cfg := Defaults()
		cfg.API.Auth.Tokens = []APIAuthToken{
			{Name: "ok", Token: "ok-token", Role: "viewer", Resources: []string{"https://mcp.example.com", "https://mcp.example.com/"}},
		}
		return cfg
	}
	if err := Validate(base()); err != nil {
		t.Fatalf("expected valid token resources config: %v", err)
	}

	cases := []struct {
		name      string
		resources []string
		want      string
	}{
		{name: "relative resource", resources: []string{"/mcp"}, want: "api.auth.tokens[0].resources[0]"},
		{name: "resource with fragment", resources: []string{"https://mcp.example.com#frag"}, want: "api.auth.tokens[0].resources[0]"},
		{name: "duplicate resource", resources: []string{"https://mcp.example.com", "https://mcp.example.com"}, want: "duplicate resource"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base()
			cfg.API.Auth.Tokens[0].Resources = tc.resources
			err := Validate(cfg)
			if err == nil {
				t.Fatalf("expected error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

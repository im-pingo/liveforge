package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/im-pingo/liveforge/config"
)

const mcpInitializeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2026-07-28","capabilities":{},"clientInfo":{"name":"oauth-test","version":"1"}}}`

func oauthEnabledConfig() *config.Config {
	cfg := mcpTestAuthConfig()
	cfg.API.OAuth = config.APIOAuthConfig{
		Enabled:              true,
		Resource:             "https://mcp.example.com",
		AuthorizationServers: []string{"https://auth.example.com"},
		ScopesSupported:      []string{"mcp:read", "mcp:write"},
	}
	return cfg
}

// mcpOAuthResponse keeps the parts of a response the OAuth tests inspect; the
// body is read and closed inside mcpOAuthRequest.
type mcpOAuthResponse struct {
	StatusCode int
	Header     http.Header
}

func mcpOAuthRequest(t *testing.T, method, url, token, body string) (mcpOAuthResponse, []byte) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return mcpOAuthResponse{StatusCode: resp.StatusCode, Header: resp.Header}, data
}

func parseMCPChallenge(t *testing.T, resp mcpOAuthResponse) oauthex.Challenge {
	t.Helper()
	values := resp.Header.Values("WWW-Authenticate")
	if len(values) == 0 {
		t.Fatalf("missing WWW-Authenticate header (status %d)", resp.StatusCode)
	}
	challenges, err := oauthex.ParseWWWAuthenticate(values)
	if err != nil {
		t.Fatalf("parse WWW-Authenticate %q: %v", values, err)
	}
	if len(challenges) != 1 {
		t.Fatalf("expected 1 challenge, got %d: %+v", len(challenges), challenges)
	}
	return challenges[0]
}

func TestMCPOAuthMetadataDisabled(t *testing.T) {
	ts, _, _ := newMCPTestServer(t, mcpTestAuthConfig())

	for _, path := range []string{mcpProtectedResourceMetadataPath, mcpProtectedResourceMetadataPath + mcpPath} {
		resp, _ := mcpOAuthRequest(t, http.MethodGet, ts.URL+path, "", "")
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s with OAuth disabled: status %d, want 404", path, resp.StatusCode)
		}
	}
}

func TestMCPOAuthMetadataConfiguredResource(t *testing.T) {
	ts, _, _ := newMCPTestServer(t, oauthEnabledConfig())

	resp, body := mcpOAuthRequest(t, http.MethodGet, ts.URL+mcpProtectedResourceMetadataPath+mcpPath, "", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET path-scoped metadata: status %d body %s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want *", got)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
	var metadata oauthex.ProtectedResourceMetadata
	if err := json.Unmarshal(body, &metadata); err != nil {
		t.Fatalf("decode metadata: %v (%s)", err, body)
	}
	if metadata.Resource != "https://mcp.example.com" {
		t.Fatalf("resource = %q, want configured MCP resource", metadata.Resource)
	}
	if len(metadata.AuthorizationServers) != 1 || metadata.AuthorizationServers[0] != "https://auth.example.com" {
		t.Fatalf("authorization_servers = %v", metadata.AuthorizationServers)
	}
	if len(metadata.ScopesSupported) != 2 || metadata.ScopesSupported[0] != "mcp:read" || metadata.ScopesSupported[1] != "mcp:write" {
		t.Fatalf("scopes_supported = %v", metadata.ScopesSupported)
	}
	if len(metadata.BearerMethodsSupported) != 1 || metadata.BearerMethodsSupported[0] != "header" {
		t.Fatalf("bearer_methods_supported = %v", metadata.BearerMethodsSupported)
	}
	if metadata.ResourceName != mcpResourceName {
		t.Fatalf("resource_name = %q", metadata.ResourceName)
	}

	resp, _ = mcpOAuthRequest(t, http.MethodOptions, ts.URL+mcpProtectedResourceMetadataPath+mcpPath, "", "")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("OPTIONS metadata: status %d, want 204", resp.StatusCode)
	}

	resp, body = mcpOAuthRequest(t, http.MethodGet, ts.URL+mcpProtectedResourceMetadataPath, "", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET root metadata: status %d body %s", resp.StatusCode, body)
	}
	var root oauthex.ProtectedResourceMetadata
	if err := json.Unmarshal(body, &root); err != nil {
		t.Fatalf("decode root metadata: %v (%s)", err, body)
	}
	// The configured resource has no path, so it is the resource identifier
	// for the whole origin.
	if root.Resource != "https://mcp.example.com" {
		t.Fatalf("root resource = %q, want configured resource", root.Resource)
	}

	resp, _ = mcpOAuthRequest(t, http.MethodGet, ts.URL+mcpProtectedResourceMetadataPath+"/other", "", "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET unknown path-scoped metadata: status %d, want 404", resp.StatusCode)
	}
}

func TestMCPOAuthMetadataDerivedResource(t *testing.T) {
	cfg := mcpTestAuthConfig()
	cfg.API.OAuth = config.APIOAuthConfig{
		Enabled:              true,
		AuthorizationServers: []string{"https://auth.example.com"},
	}
	ts, _, _ := newMCPTestServer(t, cfg)

	resp, body := mcpOAuthRequest(t, http.MethodGet, ts.URL+mcpProtectedResourceMetadataPath+mcpPath, "", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET path-scoped metadata: status %d body %s", resp.StatusCode, body)
	}
	var metadata oauthex.ProtectedResourceMetadata
	if err := json.Unmarshal(body, &metadata); err != nil {
		t.Fatalf("decode metadata: %v (%s)", err, body)
	}
	if metadata.Resource != ts.URL+mcpPath {
		t.Fatalf("resource = %q, want %q", metadata.Resource, ts.URL+mcpPath)
	}
}

func TestMCPAuthChallengeOnUnauthorized(t *testing.T) {
	ts, _, _ := newMCPTestServer(t, mcpTestAuthConfig())

	resp, _ := mcpOAuthRequest(t, http.MethodPost, ts.URL+mcpPath, "", mcpInitializeBody)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", resp.StatusCode)
	}
	if got := resp.Header.Get("WWW-Authenticate"); got != "" {
		t.Fatalf("OAuth disabled must not send a challenge, got %q", got)
	}

	ts, _, _ = newMCPTestServer(t, oauthEnabledConfig())

	resp, _ = mcpOAuthRequest(t, http.MethodPost, ts.URL+mcpPath, "wrong-token", mcpInitializeBody)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", resp.StatusCode)
	}
	challenge := parseMCPChallenge(t, resp)
	if challenge.Scheme != "bearer" {
		t.Fatalf("challenge scheme = %q", challenge.Scheme)
	}
	if got := challenge.Params["error"]; got != "invalid_token" {
		t.Fatalf("challenge error = %q, want invalid_token", got)
	}
	wantMetadata := "https://mcp.example.com" + mcpProtectedResourceMetadataPath
	if got := challenge.Params["resource_metadata"]; got != wantMetadata {
		t.Fatalf("challenge resource_metadata = %q, want %q", got, wantMetadata)
	}
	if _, ok := challenge.Params["scope"]; ok {
		t.Fatalf("401 challenge must not carry a scope: %v", challenge.Params)
	}

	resp, _ = mcpOAuthRequest(t, http.MethodPost, ts.URL+mcpPath, "", mcpInitializeBody)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", resp.StatusCode)
	}
	challenge = parseMCPChallenge(t, resp)
	if _, ok := challenge.Params["error"]; ok {
		t.Fatalf("unauthenticated request must not carry an error code: %v", challenge.Params)
	}
	if got := challenge.Params["resource_metadata"]; got != wantMetadata {
		t.Fatalf("challenge resource_metadata = %q, want %q", got, wantMetadata)
	}
}

func TestSetMCPAuthChallengeForbidden(t *testing.T) {
	cfg := oauthEnabledConfig()
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	rec := httptest.NewRecorder()
	setMCPAuthChallenge(rec, req, cfg.API, true)

	challenges, err := oauthex.ParseWWWAuthenticate(rec.Header().Values("WWW-Authenticate"))
	if err != nil {
		t.Fatal(err)
	}
	if len(challenges) != 1 {
		t.Fatalf("expected 1 challenge, got %+v", challenges)
	}
	params := challenges[0].Params
	if params["error"] != "insufficient_scope" {
		t.Fatalf("error = %q, want insufficient_scope", params["error"])
	}
	if params["scope"] != "mcp:read mcp:write" {
		t.Fatalf("scope = %q, want configured scopes joined", params["scope"])
	}
	if params["resource_metadata"] != "https://mcp.example.com"+mcpProtectedResourceMetadataPath {
		t.Fatalf("resource_metadata = %q", params["resource_metadata"])
	}

	// Non-MCP paths and disabled OAuth never get an MCP challenge.
	rec = httptest.NewRecorder()
	setMCPAuthChallenge(rec, httptest.NewRequest(http.MethodGet, "/api/v1/streams", nil), cfg.API, true)
	if got := rec.Header().Get("WWW-Authenticate"); got != "" {
		t.Fatalf("non-MCP path got challenge %q", got)
	}
	disabled := mcpTestAuthConfig()
	rec = httptest.NewRecorder()
	setMCPAuthChallenge(rec, req, disabled.API, false)
	if got := rec.Header().Get("WWW-Authenticate"); got != "" {
		t.Fatalf("disabled OAuth got challenge %q", got)
	}
}

func TestProtectedResourceMetadataURL(t *testing.T) {
	cases := []struct {
		resource string
		want     string
	}{
		{resource: "https://mcp.example.com/mcp", want: "https://mcp.example.com/.well-known/oauth-protected-resource/mcp"},
		{resource: "https://mcp.example.com/mcp/", want: "https://mcp.example.com/.well-known/oauth-protected-resource/mcp"},
		{resource: "https://mcp.example.com", want: "https://mcp.example.com/.well-known/oauth-protected-resource"},
		{resource: "http://127.0.0.1:8090/mcp", want: "http://127.0.0.1:8090/.well-known/oauth-protected-resource/mcp"},
		{resource: "not a url", want: ""},
		{resource: "/relative/path", want: ""},
	}
	for _, tc := range cases {
		if got := protectedResourceMetadataURL(tc.resource); got != tc.want {
			t.Errorf("protectedResourceMetadataURL(%q) = %q, want %q", tc.resource, got, tc.want)
		}
	}
}

func TestMCPTokenResourceAudience(t *testing.T) {
	cfg := oauthEnabledConfig()
	cfg.API.Auth.Tokens = []config.APIAuthToken{
		{Name: "mcp-only", Token: "mcp-only-token", Role: "viewer", Resources: []string{"https://mcp.example.com"}},    // #nosec G101 -- test fixture, not a credential.
		{Name: "mcp-slash", Token: "mcp-slash-token", Role: "viewer", Resources: []string{"https://mcp.example.com/"}}, // #nosec G101 -- test fixture, not a credential.
		{Name: "other", Token: "other-token", Role: "viewer", Resources: []string{"https://other.example.com"}},
		{Name: "any", Token: "any-token", Role: "viewer"},
	}
	ts, _, _ := newMCPTestServer(t, cfg)

	resp, body := mcpOAuthRequest(t, http.MethodPost, ts.URL+mcpPath, "mcp-only-token", mcpInitializeBody)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resource-bound token on /mcp: status %d body %s", resp.StatusCode, body)
	}
	resp, body = mcpOAuthRequest(t, http.MethodPost, ts.URL+mcpPath, "mcp-slash-token", mcpInitializeBody)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resource-bound token with trailing slash on /mcp: status %d body %s", resp.StatusCode, body)
	}
	resp, _ = mcpOAuthRequest(t, http.MethodPost, ts.URL+mcpPath, "other-token", mcpInitializeBody)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("token bound to another audience on /mcp: status %d, want 401", resp.StatusCode)
	}
	challenge := parseMCPChallenge(t, resp)
	if challenge.Params["error"] != "invalid_token" {
		t.Fatalf("challenge error = %q, want invalid_token", challenge.Params["error"])
	}
	resp, _ = mcpOAuthRequest(t, http.MethodPost, ts.URL+mcpPath, "any-token", mcpInitializeBody)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unbound token on /mcp: status %d, want 200", resp.StatusCode)
	}

	// The same tokens on the management API target the server origin, not the
	// MCP resource.
	resp, body = mcpOAuthRequest(t, http.MethodGet, ts.URL+"/api/v1/streams", "any-token", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unbound token on management API: status %d body %s", resp.StatusCode, body)
	}
	resp, _ = mcpOAuthRequest(t, http.MethodGet, ts.URL+"/api/v1/streams", "mcp-only-token", "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("MCP-bound token on management API: status %d, want 401", resp.StatusCode)
	}
	if got := resp.Header.Get("WWW-Authenticate"); got != "" {
		t.Fatalf("management API 401 must not send an MCP challenge, got %q", got)
	}
	resp, _ = mcpOAuthRequest(t, http.MethodGet, ts.URL+"/api/v1/streams", "other-token", "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("token bound to another audience on management API: status %d, want 401", resp.StatusCode)
	}
}

func TestTokenAllowedForRequest(t *testing.T) {
	cfg := oauthEnabledConfig()
	mcpReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8090/mcp", nil)
	apiReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8090/api/v1/streams", nil)

	if !tokenAllowedForRequest(nil, mcpReq, cfg.API) {
		t.Error("unbound token must be allowed on /mcp")
	}
	if !tokenAllowedForRequest([]string{"https://mcp.example.com"}, mcpReq, cfg.API) {
		t.Error("configured MCP resource must match /mcp")
	}
	if tokenAllowedForRequest([]string{"https://mcp.example.com"}, apiReq, cfg.API) {
		t.Error("MCP resource binding must not match the management API origin")
	}
	if !tokenAllowedForRequest([]string{"http://127.0.0.1:8090"}, apiReq, cfg.API) {
		t.Error("origin binding must match the management API origin")
	}
	if tokenAllowedForRequest([]string{"http://127.0.0.1:8090"}, mcpReq, cfg.API) {
		t.Error("origin binding must not match the configured MCP resource")
	}
}

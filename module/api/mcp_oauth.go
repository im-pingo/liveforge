package api

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

const (
	mcpProtectedResourceMetadataPath = "/.well-known/oauth-protected-resource"
	mcpResourceName                  = "LiveForge MCP control plane"
)

// registerMCPOAuthRoutes publishes the RFC 9728 protected-resource metadata for
// the MCP endpoint. The routes are always mounted and return 404 while
// api.oauth.enabled is false so the switch stays hot-reloadable. The management
// security middleware passes /.well-known/ requests through unauthenticated.
func registerMCPOAuthRoutes(mux *http.ServeMux, s *core.Server) {
	mux.Handle(mcpProtectedResourceMetadataPath, mcpOAuthMetadataHandler(s, false))
	mux.Handle(mcpProtectedResourceMetadataPath+"/", mcpOAuthMetadataHandler(s, true))
}

func mcpOAuthMetadataHandler(s *core.Server, pathScoped bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfg := s.Config().API.OAuth
		if !cfg.Enabled {
			http.NotFound(w, r)
			return
		}
		resource := mcpOAuthMetadataResource(r, cfg, pathScoped)
		if resource == "" {
			http.NotFound(w, r)
			return
		}
		metadata := &oauthex.ProtectedResourceMetadata{
			Resource:               resource,
			AuthorizationServers:   append([]string(nil), cfg.AuthorizationServers...),
			ScopesSupported:        append([]string(nil), cfg.ScopesSupported...),
			BearerMethodsSupported: []string{"header"},
			ResourceName:           mcpResourceName,
		}
		auth.ProtectedResourceMetadataHandler(metadata).ServeHTTP(w, r)
	})
}

// mcpOAuthMetadataResource resolves the protected resource identifier for a
// well-known request. Path-scoped requests name the MCP endpoint
// (api.oauth.resource or scheme://host/mcp); the root document names the server
// origin.
func mcpOAuthMetadataResource(r *http.Request, cfg config.APIOAuthConfig, pathScoped bool) string {
	if !pathScoped {
		if resource := strings.TrimSpace(cfg.Resource); resource != "" {
			if u, err := url.Parse(resource); err == nil && strings.Trim(u.Path, "/") == "" {
				return resource
			}
		}
		return requestScheme(r) + "://" + r.Host
	}
	suffix := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, mcpProtectedResourceMetadataPath), "/")
	if resource := strings.TrimSpace(cfg.Resource); resource != "" {
		if u, err := url.Parse(resource); err == nil && strings.TrimRight(u.Path, "/") == suffix {
			return resource
		}
	}
	if suffix == mcpPath {
		return mcpResourceIdentifier(r, cfg)
	}
	return ""
}

func requestScheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	return "http"
}

// mcpResourceIdentifier returns the protected resource identifier for the MCP
// control plane: api.oauth.resource when configured, otherwise
// scheme://host/mcp.
func mcpResourceIdentifier(r *http.Request, cfg config.APIOAuthConfig) string {
	if resource := strings.TrimSpace(cfg.Resource); resource != "" {
		return resource
	}
	return requestScheme(r) + "://" + r.Host + mcpPath
}

// requestResourceIdentifier returns the RFC 8707 resource identifier targeted
// by a management request. MCP requests target the MCP protected resource;
// other management API requests target the server origin.
func requestResourceIdentifier(r *http.Request, cfg config.APIConfig) string {
	if isMCPPath(r.URL.Path) {
		return mcpResourceIdentifier(r, cfg.OAuth)
	}
	return requestScheme(r) + "://" + r.Host
}

// tokenAllowedForRequest applies the optional resource audience restriction on
// an api.auth token binding.
func tokenAllowedForRequest(resources []string, r *http.Request, cfg config.APIConfig) bool {
	if len(resources) == 0 {
		return true
	}
	return oauthex.MatchesResource(resources, requestResourceIdentifier(r, cfg))
}

// protectedResourceMetadataURL derives the RFC 9728 metadata URL for a resource
// identifier by inserting the well-known segment between host and path.
func protectedResourceMetadataURL(resource string) string {
	u, err := url.Parse(strings.TrimSpace(resource))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host + mcpProtectedResourceMetadataPath + strings.TrimRight(u.Path, "/")
}

// setMCPAuthChallenge writes the RFC 9728 WWW-Authenticate challenge on MCP
// responses when OAuth protected-resource metadata is enabled.
func setMCPAuthChallenge(w http.ResponseWriter, r *http.Request, cfg config.APIConfig, forbidden bool) {
	if !cfg.OAuth.Enabled || !isMCPPath(r.URL.Path) {
		return
	}
	metadataURL := protectedResourceMetadataURL(mcpResourceIdentifier(r, cfg.OAuth))
	if metadataURL == "" {
		return
	}
	params := make([]string, 0, 3)
	switch {
	case forbidden:
		params = append(params, `error="insufficient_scope"`)
	case r.Header.Get("Authorization") != "":
		params = append(params, `error="invalid_token"`)
	}
	params = append(params, `resource_metadata="`+metadataURL+`"`)
	if forbidden {
		if scope := strings.Join(cfg.OAuth.ScopesSupported, " "); scope != "" {
			params = append(params, `scope="`+scope+`"`)
		}
	}
	w.Header().Set("WWW-Authenticate", "Bearer "+strings.Join(params, ", "))
}

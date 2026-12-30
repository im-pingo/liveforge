package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

type principal struct {
	Name string
	Role string
	// Scopes narrows the role permissions when non-empty (API keys only).
	Scopes []string
	// Tenant binds the principal to one tenant; tenant-bound principals may
	// only reach tenant-scoped endpoints for their own streams.
	Tenant string
}

// SecurityMetricsSnapshot contains bounded-label management security totals.
type SecurityMetricsSnapshot struct {
	AuthenticationFailures uint64 `json:"authentication_failures"`
	AuthorizationFailures  uint64 `json:"authorization_failures"`
	RateLimitDenials       uint64 `json:"rate_limit_denials"`
	AuditEvents            uint64 `json:"audit_events"`
}

// SecurityCounters is shared by the middleware and metrics collector.
type SecurityCounters struct {
	authenticationFailures atomic.Uint64
	authorizationFailures  atomic.Uint64
	rateLimitDenials       atomic.Uint64
}

func (c *SecurityCounters) Snapshot() SecurityMetricsSnapshot {
	if c == nil {
		return SecurityMetricsSnapshot{}
	}
	return SecurityMetricsSnapshot{
		AuthenticationFailures: c.authenticationFailures.Load(),
		AuthorizationFailures:  c.authorizationFailures.Load(),
		RateLimitDenials:       c.rateLimitDenials.Load(),
	}
}

type principalContextKey struct{}

// principalFromContext returns the authenticated management principal stored by
// buildSecurityHandler.
func principalFromContext(ctx context.Context) (principal, bool) {
	p, ok := ctx.Value(principalContextKey{}).(principal)
	return p, ok
}

var rolePermissions = map[string]map[string]bool{
	"viewer": {
		"server:read": true, "streams:read": true, "cluster:read": true,
		"sip:read": true, "recordings:read": true, "audit:read": true, "gb28181:read": true,
		"config:read":  true,
		"apikeys:read": true, "mfa:read": true, "tenants:read": true,
		"billing:read": true,
	},
	"operator": {
		"server:read": true, "streams:read": true, "cluster:read": true,
		"sip:read": true, "recordings:read": true, "audit:read": true, "gb28181:read": true,
		"config:read":  true,
		"streams:kick": true, "sip:calls": true, "config:reload": true, "gb28181:control": true,
		"subtitles:write":   true,
		"metadata:write":    true,
		"analyze:write":     true,
		"transcripts:write": true,
		"moderation:review": true,
		"voiceai:call":      true,
		"privacy:manage":    true,
		"aigc:write":        true,
		"recordings:share":  true,
		"chat:write":        true,
		"chat:moderate":     true,
		"playout:control":   true,
		"apikeys:read":      true,
		"apikeys:write":     true,
		"mfa:read":          true,
		"mfa:write":         true,
		"tenants:read":      true,
		"billing:read":      true,
	},
	"admin": {"*": true},
}

// roleRank orders the built-in roles from least to most privileged. Unknown
// roles rank below viewer so they can never grant or revoke anything.
func roleRank(role string) int {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "admin":
		return 3
	case "operator":
		return 2
	case "viewer":
		return 1
	default:
		return 0
	}
}

// validScopePattern reports whether scope is "*", "resource:action", or
// "resource:*".
func validScopePattern(scope string) bool {
	if scope == "*" {
		return true
	}
	resource, action, ok := strings.Cut(scope, ":")
	if !ok || !validScopeToken(resource) || action == "" {
		return false
	}
	return action == "*" || validScopeToken(action)
}

func validScopeToken(token string) bool {
	for i := 0; i < len(token); i++ {
		c := token[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return len(token) > 0
}

// scopeAllowed reports whether the scope list grants permission. An empty
// list is unrestricted.
func scopeAllowed(scopes []string, permission string) bool {
	if len(scopes) == 0 {
		return true
	}
	for _, scope := range scopes {
		scope = strings.TrimSpace(scope)
		if scope == "*" || scope == permission {
			return true
		}
		if resource, ok := strings.CutSuffix(scope, ":*"); ok && resource != "" && strings.HasPrefix(permission, resource+":") {
			return true
		}
	}
	return false
}

// allowsPermission combines the role matrix with the per-key scope narrowing.
func (p principal) allowsPermission(permission string) bool {
	return roleAllows(p.Role, permission) && scopeAllowed(p.Scopes, permission)
}

func roleAllows(role, permission string) bool {
	permissions := rolePermissions[strings.ToLower(role)]
	return permissions["*"] || permissions[permission]
}

func defaultRole(role string) string {
	role = strings.ToLower(strings.TrimSpace(role))
	if role == "" {
		return "admin"
	}
	if _, ok := rolePermissions[role]; ok {
		return role
	}
	return "invalid"
}

func permissionForRequest(r *http.Request) string {
	p := r.URL.Path
	switch {
	case strings.HasPrefix(p, "/debug/"):
		return "debug:read"
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/api/v1/streams/"):
		return "streams:delete"
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/api/v1/streams/") && strings.HasSuffix(p, "/kick"):
		return "streams:kick"
	case r.Method == http.MethodPost && (p == "/api/v1/server/config/refresh" || p == "/api/v1/server/config/apply" || p == "/api/v1/server/config/rollback"):
		return "config:reload"
	case r.Method == http.MethodPost && p == "/api/v1/server/config/validate":
		return "config:read"
	case strings.HasPrefix(p, "/api/v1/server/config"):
		return "config:read"
	case strings.HasPrefix(p, "/api/v1/sipgateway/calls") && r.Method != http.MethodGet:
		return "sip:calls"
	case p == "/api/v1/sipgateway/test":
		return "sip:read"
	case strings.HasPrefix(p, "/api/v1/sipgateway/lab/sessions") && r.Method != http.MethodGet:
		return "sip:calls"
	case strings.HasPrefix(p, "/api/v1/sipgateway/"):
		return "sip:read"
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/api/v1/recordings/"):
		return "recordings:delete"
	case r.Method == http.MethodDelete && (strings.HasPrefix(p, "/api/v1/gb28181/devices/") || strings.HasPrefix(p, "/api/v1/gb28181/sessions/")):
		return "gb28181:delete"
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/api/v1/gb28181/channels/"):
		return "gb28181:control"
	case strings.HasPrefix(p, "/api/v1/gb28181/lab/sessions") && r.Method != http.MethodGet:
		return "gb28181:control"
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/api/v1/gb28181/channels/") && (strings.HasSuffix(p, "/play") || strings.HasSuffix(p, "/playback")):
		return "gb28181:control"
	case strings.HasPrefix(p, "/api/v1/gb28181/") && r.Method != http.MethodGet:
		return "gb28181:manage"
	case strings.HasPrefix(p, "/api/v1/gb28181"):
		return "gb28181:read"
	case strings.HasPrefix(p, "/api/v1/recordings") || strings.HasPrefix(p, "/api/v1/dvr"):
		return "recordings:read"
	case strings.HasPrefix(p, "/api/v1/replays"):
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			return "recordings:read"
		}
		return "recordings:share"
	case strings.HasPrefix(p, "/api/v1/cluster"):
		return "cluster:read"
	case strings.HasPrefix(p, "/api/v1/audit"):
		return "audit:read"
	case strings.HasPrefix(p, "/api/v1/security"):
		return "audit:read"
	case strings.HasPrefix(p, "/api/v1/auth/api-keys"):
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			return "apikeys:read"
		}
		return "apikeys:write"
	case strings.HasPrefix(p, "/api/v1/auth/mfa/"):
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			return "mfa:read"
		}
		return "mfa:write"
	case strings.HasPrefix(p, "/api/v1/tenants"):
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			return "tenants:read"
		}
		return "server:mutate"
	case r.Method == http.MethodPost && p == "/api/v1/watch/tokens":
		return "streams:read"
	case strings.HasPrefix(p, "/api/v1/billing"):
		if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
			return "billing:read"
		}
		return "server:mutate"
	case strings.HasPrefix(p, "/api/v1/playout"):
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			return "playout:control"
		}
		if p == "/api/v1/playout" || strings.HasPrefix(p, "/api/v1/playout/status") {
			return "server:read"
		}
		return "streams:read"
	case strings.HasPrefix(p, "/api/v1/streams"):
		return "streams:read"
	case strings.HasPrefix(p, "/api/") && r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions:
		return "server:mutate"
	default:
		return "server:read"
	}
}

// apiKeyPrincipalPrefix labels API key principals in audit entries. It avoids
// "api-key:" because the audit sanitizer redacts credential-like "key:" text.
const apiKeyPrincipalPrefix = "api-key/"

func resolvePrincipal(r *http.Request, cfg config.APIConfig, state *authState) (principal, bool) {
	authz := r.Header.Get("Authorization")
	if strings.HasPrefix(authz, "Bearer ") {
		token := strings.TrimPrefix(authz, "Bearer ")
		if cfg.Auth.BearerToken != "" && secureEqual(token, cfg.Auth.BearerToken) {
			return principal{Name: "legacy-bearer", Role: "admin"}, true
		}
		for _, binding := range cfg.Auth.Tokens {
			if binding.Token != "" && secureEqual(token, binding.Token) && tokenAllowedForRequest(binding.Resources, r, cfg) {
				name := binding.Name
				if name == "" {
					name = "bearer"
				}
				return principal{Name: name, Role: defaultRole(binding.Role), Tenant: strings.TrimSpace(binding.Tenant)}, true
			}
		}
		if cfg.Auth.APIKeys.Enabled && state.enabled() && strings.HasPrefix(token, apiKeyTokenPrefix) {
			if record, ok := state.verifyAPIKey(token, time.Now()); ok {
				name := strings.TrimSpace(record.Name)
				if name == "" {
					name = record.ID
				}
				return principal{
					Name:   apiKeyPrincipalPrefix + name,
					Role:   defaultRole(record.Role),
					Scopes: append([]string(nil), record.Scopes...),
					Tenant: strings.TrimSpace(record.Tenant),
				}, true
			}
		}
	}
	if name, role, ok := sessionPrincipal(r, cfg, state); ok {
		return principal{Name: name, Role: role}, true
	}
	if anonymousManagementAccessAllowed(cfg) {
		return principal{Name: "anonymous", Role: "admin"}, true
	}
	return principal{}, false
}

// anonymousManagementAccessAllowed keeps the zero-config local development
// default: without any credential configuration every request is an anonymous
// admin. Enabling API keys or OIDC turns authentication on.
func anonymousManagementAccessAllowed(cfg config.APIConfig) bool {
	return cfg.Auth.BearerToken == "" && len(cfg.Auth.Tokens) == 0 && !cfg.Auth.APIKeys.Enabled && !cfg.Auth.OIDC.Enabled
}

// sessionPrincipal resolves the console session cookie. Console sessions are
// issued as v2 tokens signed by the auth state secret when enterprise auth is
// configured; legacy password-derived sessions stay valid until MFA is
// enrolled.
func sessionPrincipal(r *http.Request, cfg config.APIConfig, state *authState) (string, string, bool) {
	cookie, err := r.Cookie("lf_session")
	if err != nil {
		return "", "", false
	}
	if state.enabled() {
		if info, ok := parseSessionTokenV2(state.sessionSecretValue(), cookie.Value, time.Now()); ok {
			if enrolled, _ := state.mfaStatus(); enrolled && !info.MFA {
				return "", "", false
			}
			return info.Name, defaultRole(info.Role), true
		}
	}
	if cfg.Console.Username != "" && validateSession(r, cfg.Console) {
		if state.enabled() {
			if enrolled, _ := state.mfaStatus(); enrolled {
				return "", "", false
			}
		}
		return cfg.Console.Username, defaultRole(cfg.Console.Role), true
	}
	return "", "", false
}

// consoleAuthRequired reports whether console pages require a session.
func consoleAuthRequired(cfg config.APIConfig) bool {
	return cfg.Console.Username != "" || cfg.Auth.OIDC.Enabled
}

func secureEqual(got, want string) bool {
	return len(got) == len(want) && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func newRequestID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "unavailable"
	}
	return hex.EncodeToString(b[:])
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type managementPermissionResolver func(*http.Request) (permission string, registered bool, selfAuthenticated bool)

func newManagementPermissionResolver(next http.Handler, server *core.Server) managementPermissionResolver {
	registeredHandlers := server.APIHandlers()
	registered := http.NewServeMux()
	for pattern, handler := range registeredHandlers {
		registered.Handle(pattern, handler)
	}
	// Match the serving mux when available: a built-in endpoint may be more
	// specific than a registered subtree and must retain its own policy.
	if mux, ok := next.(*http.ServeMux); ok {
		registered = mux
	}
	return func(r *http.Request) (string, bool, bool) {
		_, pattern := registered.Handler(r)
		if handler, ok := registeredHandlers[pattern]; ok {
			return registeredAPIPermission(handler, r), true, core.IsSelfAuthenticatedAPI(handler)
		}
		return permissionForRequest(r), false, false
	}
}

func buildSecurityHandler(next http.Handler, server *core.Server, audit *AuditStore, optionalCounters ...*SecurityCounters) http.Handler {
	return buildSecurityHandlerWithAuth(next, server, audit, nil, optionalCounters...)
}

// buildSecurityHandlerWithAuth wraps next with authentication, RBAC, scope and
// tenant enforcement, and audit. state may be nil for legacy setups without a
// state file.
func buildSecurityHandlerWithAuth(next http.Handler, server *core.Server, audit *AuditStore, state *authState, optionalCounters ...*SecurityCounters) http.Handler {
	permissionFor := newManagementPermissionResolver(next, server)
	var counters *SecurityCounters
	if len(optionalCounters) > 0 {
		counters = optionalCounters[0]
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfg := server.Config().API
		permission, customAPI, selfAuthenticated := permissionFor(r)
		if customAPI && selfAuthenticated {
			next.ServeHTTP(w, r)
			return
		}
		if !customAPI && r.URL.Path == "/console/login" {
			secure := server.HasTLS() && (cfg.TLS == nil || *cfg.TLS)
			handleSecuredLoginWithAuth(w, r, cfg, state, secure, audit, counters)
			return
		}
		if !customAPI && cfg.Auth.OIDC.Enabled && strings.HasPrefix(r.URL.Path, "/console/oidc/") {
			next.ServeHTTP(w, r)
			return
		}
		if !customAPI && r.URL.Path == "/api/v1/server/health" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			next.ServeHTTP(w, r)
			return
		}
		// Viewer QoE beacons arrive from watch and embed pages that are not
		// authenticated; the handler bounds body size and store capacity.
		if !customAPI && r.URL.Path == "/api/v1/qoe" && r.Method == http.MethodPost {
			next.ServeHTTP(w, r)
			return
		}
		if !customAPI && r.URL.Path == "/console/logout" {
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", http.MethodPost)
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			secureLogout := server.HasTLS() && (cfg.TLS == nil || *cfg.TLS)
			http.SetCookie(w, &http.Cookie{ // #nosec G124 -- Deletion matches login's TLS policy, including explicitly configured HTTP listeners.
				Name: "lf_session", Value: "", Path: "/", MaxAge: -1,
				HttpOnly: true, SameSite: http.SameSiteStrictMode,
				Secure: secureLogout,
			})
			http.SetCookie(w, &http.Cookie{ // #nosec G124 -- Deletion matches login's TLS policy, including explicitly configured HTTP listeners.
				Name: mfaPendingCookie, Value: "", Path: "/", MaxAge: -1,
				HttpOnly: true, SameSite: http.SameSiteStrictMode,
				Secure: secureLogout,
			})
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, "/console/login", http.StatusSeeOther)
			return
		}
		if !customAPI && strings.HasPrefix(r.URL.Path, "/console") && !strings.HasPrefix(r.URL.Path, "/console/static/") && !strings.HasPrefix(r.URL.Path, "/console/oidc/") {
			if consoleAuthRequired(cfg) {
				if _, _, ok := sessionPrincipal(r, cfg, state); !ok {
					loginURL := "/console/login"
					if consoleShellRoute(r.URL.Path) {
						loginURL += "?redirect=" + url.QueryEscape(r.URL.Path)
					}
					http.Redirect(w, r, loginURL, http.StatusFound)
					return
				}
			}
			next.ServeHTTP(w, r)
			return
		}
		if !customAPI && !strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, "/debug/") && !isMCPPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}

		requestID := newRequestID()
		p, ok := resolvePrincipal(r, cfg, state)
		if !ok {
			if counters != nil {
				counters.authenticationFailures.Add(1)
			}
			audit.Record(AuditEntry{RequestID: requestID, Principal: "unknown", Action: permission, Resource: r.URL.Path, Result: "unauthorized", RemoteAddr: r.RemoteAddr})
			setMCPAuthChallenge(w, r, cfg, false)
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if !p.allowsPermission(permission) || (p.Tenant != "" && !tenantAllowsRequest(server, p.Tenant, r)) {
			if counters != nil {
				counters.authorizationFailures.Add(1)
			}
			audit.Record(AuditEntry{RequestID: requestID, Principal: p.Name, Role: p.Role, Tenant: p.Tenant, Action: permission, Resource: r.URL.Path, Result: "denied", RemoteAddr: r.RemoteAddr})
			setMCPAuthChallenge(w, r, cfg, true)
			writeError(w, http.StatusForbidden, "forbidden")
			return
		}

		ctx := context.WithValue(r.Context(), principalContextKey{}, p)
		ctx = core.WithPrincipal(ctx, core.Principal{Name: p.Name, Role: p.Role})
		if !isAuditedOperation(permission) {
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r.WithContext(ctx))
		result := "success"
		if sw.status >= 400 {
			result = "failed"
		}
		audit.Record(AuditEntry{RequestID: requestID, Principal: p.Name, Role: p.Role, Tenant: p.Tenant, Action: permission, Resource: r.URL.Path, Result: result, RemoteAddr: r.RemoteAddr})
	})
}

func registeredAPIPermission(handler http.Handler, r *http.Request) string {
	if declared, ok := handler.(core.APIPermissionHandler); ok && declared.APIPermission() != "" {
		return declared.APIPermission()
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
		return "server:mutate"
	}
	if strings.HasPrefix(r.URL.Path, "/debug/") {
		return "debug:read"
	}
	return "server:read"
}

func isAuditedOperation(permission string) bool {
	switch permission {
	case "streams:delete", "streams:kick", "sip:calls", "recordings:delete", "recordings:share", "config:reload", "gb28181:delete", "gb28181:control", "gb28181:manage", "server:mutate", "subtitles:write", "metadata:write", "analyze:write", "transcripts:write", "moderation:review", "voiceai:call", "privacy:manage", "aigc:write", "chat:moderate", "playout:control", "apikeys:write", "mfa:write":
		return true
	default:
		return false
	}
}

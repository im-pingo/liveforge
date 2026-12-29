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

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

type principal struct {
	Name string
	Role string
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
		"config:read": true,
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
	},
	"admin": {"*": true},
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
	case r.Method == http.MethodPost && p == "/api/v1/watch/tokens":
		return "streams:read"
	case strings.HasPrefix(p, "/api/v1/streams"):
		return "streams:read"
	case strings.HasPrefix(p, "/api/") && r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions:
		return "server:mutate"
	default:
		return "server:read"
	}
}

func resolvePrincipal(r *http.Request, cfg config.APIConfig) (principal, bool) {
	auth := r.Header.Get("Authorization")
	if strings.HasPrefix(auth, "Bearer ") {
		token := strings.TrimPrefix(auth, "Bearer ")
		if cfg.Auth.BearerToken != "" && secureEqual(token, cfg.Auth.BearerToken) {
			return principal{Name: "legacy-bearer", Role: "admin"}, true
		}
		for _, binding := range cfg.Auth.Tokens {
			if binding.Token != "" && secureEqual(token, binding.Token) && tokenAllowedForRequest(binding.Resources, r, cfg) {
				name := binding.Name
				if name == "" {
					name = "bearer"
				}
				return principal{Name: name, Role: defaultRole(binding.Role)}, true
			}
		}
	}
	if cfg.Console.Username != "" && validateSession(r, cfg.Console) {
		return principal{Name: cfg.Console.Username, Role: defaultRole(cfg.Console.Role)}, true
	}
	if cfg.Auth.BearerToken == "" && len(cfg.Auth.Tokens) == 0 {
		return principal{Name: "anonymous", Role: "admin"}, true
	}
	return principal{}, false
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
			handleSecuredLogin(w, r, cfg.Console, secure, audit, counters)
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
			http.SetCookie(w, &http.Cookie{ // #nosec G124 -- Deletion matches login's TLS policy, including explicitly configured HTTP listeners.
				Name: "lf_session", Value: "", Path: "/", MaxAge: -1,
				HttpOnly: true, SameSite: http.SameSiteStrictMode,
				Secure: server.HasTLS() && (cfg.TLS == nil || *cfg.TLS),
			})
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, "/console/login", http.StatusSeeOther)
			return
		}
		if !customAPI && strings.HasPrefix(r.URL.Path, "/console") && !strings.HasPrefix(r.URL.Path, "/console/static/") {
			if cfg.Console.Username != "" && !validateSession(r, cfg.Console) {
				loginURL := "/console/login"
				if consoleShellRoute(r.URL.Path) {
					loginURL += "?redirect=" + url.QueryEscape(r.URL.Path)
				}
				http.Redirect(w, r, loginURL, http.StatusFound)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		if !customAPI && !strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, "/debug/") && !isMCPPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}

		requestID := newRequestID()
		p, ok := resolvePrincipal(r, cfg)
		if !ok {
			if counters != nil {
				counters.authenticationFailures.Add(1)
			}
			audit.Record(AuditEntry{RequestID: requestID, Principal: "unknown", Action: permission, Resource: r.URL.Path, Result: "unauthorized", RemoteAddr: r.RemoteAddr})
			setMCPAuthChallenge(w, r, cfg, false)
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if !roleAllows(p.Role, permission) {
			if counters != nil {
				counters.authorizationFailures.Add(1)
			}
			audit.Record(AuditEntry{RequestID: requestID, Principal: p.Name, Role: p.Role, Action: permission, Resource: r.URL.Path, Result: "denied", RemoteAddr: r.RemoteAddr})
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
		audit.Record(AuditEntry{RequestID: requestID, Principal: p.Name, Role: p.Role, Action: permission, Resource: r.URL.Path, Result: result, RemoteAddr: r.RemoteAddr})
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

func handleSecuredLogin(w http.ResponseWriter, r *http.Request, cfg config.ConsoleConfig, secure bool, audit *AuditStore, counters *SecurityCounters) {
	sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
	handleLogin(sw, r, cfg, secure)
	if r.Method != http.MethodPost || sw.status != http.StatusUnauthorized {
		return
	}
	if counters != nil {
		counters.authenticationFailures.Add(1)
	}
	audit.Record(AuditEntry{
		RequestID:  newRequestID(),
		Principal:  "unknown",
		Action:     "console:login",
		Resource:   "/console/login",
		Result:     "unauthorized",
		RemoteAddr: r.RemoteAddr,
	})
}

func isAuditedOperation(permission string) bool {
	switch permission {
	case "streams:delete", "streams:kick", "sip:calls", "recordings:delete", "recordings:share", "config:reload", "gb28181:delete", "gb28181:control", "gb28181:manage", "server:mutate", "subtitles:write", "metadata:write", "analyze:write", "transcripts:write", "moderation:review", "voiceai:call", "privacy:manage", "aigc:write", "chat:moderate":
		return true
	default:
		return false
	}
}

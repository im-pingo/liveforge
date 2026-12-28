package core

import "net/http"

// APIPermissionHandler declares a registered handler's management permission
// independently from its configurable URL. The API middleware enforces it.
type APIPermissionHandler interface {
	http.Handler
	APIPermission() string
}

type permissionedAPIHandler struct {
	http.Handler
	permission string
}

func (h permissionedAPIHandler) APIPermission() string { return h.permission }

// WithAPIPermission attaches authorization metadata without changing dispatch.
func WithAPIPermission(permission string, handler http.Handler) http.Handler {
	return permissionedAPIHandler{Handler: handler, permission: permission}
}

// SelfAuthenticatedAPIHandler marks a registered handler that performs its own
// authentication (for example a protocol-compatible webhook or REST endpoint).
// The management API middleware dispatches to it without requiring a liveforge
// bearer token or console session.
type SelfAuthenticatedAPIHandler interface {
	http.Handler
	SelfAuthenticatedAPI() bool
}

type selfAuthenticatedAPIHandler struct {
	http.Handler
}

func (selfAuthenticatedAPIHandler) SelfAuthenticatedAPI() bool { return true }

// WithSelfAuthentication marks a registered handler as self-authenticating.
func WithSelfAuthentication(handler http.Handler) http.Handler {
	return selfAuthenticatedAPIHandler{Handler: handler}
}

// IsSelfAuthenticatedAPI reports whether a registered handler authenticates
// itself and must bypass management API authorization.
func IsSelfAuthenticatedAPI(handler http.Handler) bool {
	selfAuthenticated, ok := handler.(SelfAuthenticatedAPIHandler)
	return ok && selfAuthenticated.SelfAuthenticatedAPI()
}

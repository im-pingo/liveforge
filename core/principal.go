package core

import "context"

// Principal identifies the authenticated management caller for request-scoped
// handlers. Modules use it to attribute review actions without importing the
// management package.
type Principal struct {
	Name string
	Role string
}

type principalContextKey struct{}

// WithPrincipal stores the authenticated management principal in ctx.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalContextKey{}, p)
}

// PrincipalFrom returns the authenticated management principal, if the
// management middleware injected one.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalContextKey{}).(Principal)
	return p, ok
}

package runtime

import "testing"

// TestClassifyEnterpriseAuthReloadPaths pins the reload policy for the
// enterprise auth surface: only the state file location is fixed at startup,
// everything else is re-read by the API module per request.
func TestClassifyEnterpriseAuthReloadPaths(t *testing.T) {
	for _, path := range []string{
		"api.auth.api_keys.enabled", "api.auth.api_keys.max_keys",
		"api.auth.mfa.enabled", "api.auth.mfa.issuer", "api.auth.mfa.recovery_codes",
		"api.auth.oidc.enabled", "api.auth.oidc.issuer", "api.auth.oidc.client_id",
		"api.auth.oidc.client_secret", "api.auth.oidc.redirect_url", "api.auth.oidc.scopes",
		"api.auth.oidc.username_claim", "api.auth.oidc.role_claim", "api.auth.oidc.role_mapping",
		"api.auth.oidc.default_role", "api.auth.oidc.session_ttl",
		"api.auth.tokens", "api.auth.tokens.0.tenant", "api.auth.bearer_token",
		"quota.tenants", "quota.tenants.0.max_publishers",
	} {
		if got := classifyPath(path); got != ChangeHot {
			t.Errorf("classifyPath(%q)=%q want hot_reload", path, got)
		}
	}
	for _, path := range []string{
		"api.auth.state_path",
		"quota.persist.enabled", "quota.persist.path", "quota.persist.interval",
	} {
		if got := classifyPath(path); got != ChangeRestart {
			t.Errorf("classifyPath(%q)=%q want restart_required", path, got)
		}
	}
}

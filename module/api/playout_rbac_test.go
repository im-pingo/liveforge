package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func TestPlayoutRolePermissions(t *testing.T) {
	tests := []struct {
		role, permission string
		want             bool
	}{
		{"viewer", "playout:control", false},
		{"operator", "playout:control", true},
		{"admin", "playout:control", true},
		{"unknown", "playout:control", false},
	}
	for _, tt := range tests {
		if got := roleAllows(tt.role, tt.permission); got != tt.want {
			t.Errorf("roleAllows(%q, %q) = %v, want %v", tt.role, tt.permission, got, tt.want)
		}
	}
}

func TestPlayoutPermissionForRequest(t *testing.T) {
	tests := []struct {
		method, path, want string
	}{
		{http.MethodGet, "/api/v1/playout/status", "server:read"},
		{http.MethodGet, "/api/v1/playout/epg", "streams:read"},
		{http.MethodGet, "/api/v1/playout/epg.xml", "streams:read"},
		{http.MethodPost, "/api/v1/playout/channels/news/start", "playout:control"},
		{http.MethodPost, "/api/v1/playout/channels/news/stop", "playout:control"},
		{http.MethodPost, "/api/v1/playout/channels/news/switch", "playout:control"},
	}
	for _, tt := range tests {
		if got := permissionForRequest(httptest.NewRequest(tt.method, tt.path, nil)); got != tt.want {
			t.Errorf("permissionForRequest(%s %s) = %q, want %q", tt.method, tt.path, got, tt.want)
		}
	}
	if !isAuditedOperation("playout:control") {
		t.Error("isAuditedOperation(playout:control) = false, want true")
	}
}

func TestViewerCannotControlPlayoutAndDenialIsAudited(t *testing.T) {
	cfg := config.Defaults()
	cfg.API.Auth.Tokens = []config.APIAuthToken{{Name: "readonly", Token: "view-token", Role: "viewer"}}
	server := core.NewServer(cfg)
	audit := NewAuditStore(16)
	handler := buildSecurityHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), server, audit)

	// No playout handler is registered here, so the path-based fallback policy
	// applies and must still require playout:control.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/playout/channels/news/stop", nil)
	req.Header.Set("Authorization", "Bearer view-token")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", w.Code)
	}
	entries := audit.Entries()
	if len(entries) != 1 || entries[0].Action != "playout:control" || entries[0].Result != "denied" {
		t.Fatalf("audit entries = %#v", entries)
	}
}

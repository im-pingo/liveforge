package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/authtoken"
)

func TestValidStreamKey(t *testing.T) {
	cases := []struct {
		key  string
		want bool
	}{
		{"live/demo", true},
		{"demo", true},
		{"live/a-b_c.d", true},
		{"a/b/c", true},
		{"", false},
		{"/live/demo", false},
		{"live/demo/", false},
		{"live//demo", false},
		{"live/./demo", false},
		{"live/../demo", false},
		{".", false},
		{"..", false},
		{"live demo", false},
		{"live/demo\n", false},
		{"live/\x7fdemo", false},
		{strings.Repeat("a", watchStreamKeyMaxLen+1), false},
		{strings.Repeat("a", watchStreamKeyMaxLen), true},
	}
	for _, tc := range cases {
		if got := validStreamKey(tc.key); got != tc.want {
			t.Errorf("validStreamKey(%q) = %v, want %v", tc.key, got, tc.want)
		}
	}
}

func TestStreamKeyPathEscapesSegments(t *testing.T) {
	got := streamKeyPath("live/a b/c?d")
	want := "live/a%20b/c%3Fd"
	if got != want {
		t.Fatalf("streamKeyPath = %q, want %q", got, want)
	}
}

func TestSubscribeAuthRequiresToken(t *testing.T) {
	cases := []struct {
		name string
		cfg  config.AuthConfig
		want bool
	}{
		{"disabled", config.AuthConfig{Enabled: false, Subscribe: config.AuthRuleConfig{Mode: "token"}}, false},
		{"token mode", config.AuthConfig{Enabled: true, Subscribe: config.AuthRuleConfig{Mode: "token"}}, true},
		{"token+callback mode", config.AuthConfig{Enabled: true, Subscribe: config.AuthRuleConfig{Mode: "token+callback"}}, true},
		{"callback mode", config.AuthConfig{Enabled: true, Subscribe: config.AuthRuleConfig{Mode: "callback"}}, false},
		{"empty mode", config.AuthConfig{Enabled: true}, false},
		{"none mode", config.AuthConfig{Enabled: true, Subscribe: config.AuthRuleConfig{Mode: " none "}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := newTestConfig()
			cfg.Auth = tc.cfg
			s := core.NewServer(cfg)
			if got := subscribeAuthRequiresToken(s); got != tc.want {
				t.Fatalf("subscribeAuthRequiresToken = %v, want %v", got, tc.want)
			}
		})
	}
}

func newWatchTestHandlers(t *testing.T, configure func(*config.Config)) *Handlers {
	t.Helper()
	cfg := newTestConfig()
	if configure != nil {
		configure(cfg)
	}
	return NewHandlers(core.NewServer(cfg))
}

func enableViewerTokenAuth(cfg *config.Config) {
	cfg.Auth.Enabled = true
	cfg.Auth.Subscribe.Mode = "token"
	cfg.Auth.Subscribe.Token.Secret = "viewer-secret"
}

func postWatchToken(h *Handlers, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/watch/tokens", strings.NewReader(body))
	w := httptest.NewRecorder()
	h.handleWatchToken(w, req)
	return w
}

func TestHandleWatchTokenRejectsUnconfiguredAuth(t *testing.T) {
	cases := []struct {
		name      string
		configure func(*config.Config)
	}{
		{"auth disabled", func(cfg *config.Config) {}},
		{"callback only", func(cfg *config.Config) {
			cfg.Auth.Enabled = true
			cfg.Auth.Subscribe.Mode = "callback"
			cfg.Auth.Subscribe.Token.Secret = "viewer-secret"
		}},
		{"token mode without secret", func(cfg *config.Config) {
			cfg.Auth.Enabled = true
			cfg.Auth.Subscribe.Mode = "token"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newWatchTestHandlers(t, tc.configure)
			w := postWatchToken(h, `{"stream_key":"live/demo"}`)
			if w.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409: %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestHandleWatchTokenMintsVerifiableToken(t *testing.T) {
	h := newWatchTestHandlers(t, enableViewerTokenAuth)
	before := time.Now()
	w := postWatchToken(h, `{"stream_key":"live/demo","ttl_seconds":900}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
	}
	var resp watchTokenResponse
	if err := json.Unmarshal(decodeAPIData(t, w.Body.Bytes()), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.StreamKey != "live/demo" || resp.Action != "subscribe" || resp.ExpiresIn != 900 {
		t.Fatalf("unexpected response: %+v", resp)
	}
	expiresAt, err := time.Parse(time.RFC3339, resp.ExpiresAt)
	if err != nil {
		t.Fatalf("parse expires_at: %v", err)
	}
	if delta := expiresAt.Sub(before); delta < 899*time.Second || delta > 901*time.Second {
		t.Fatalf("expires_at off by %v", delta)
	}
	claims, err := authtoken.Verify("viewer-secret", resp.Token, "subscribe", "live/demo", time.Now())
	if err != nil {
		t.Fatalf("verify minted token: %v", err)
	}
	if claims.Exp != expiresAt.Unix() {
		t.Fatalf("claims.Exp = %d, want %d", claims.Exp, expiresAt.Unix())
	}
	if _, err := authtoken.Verify("wrong-secret", resp.Token, "subscribe", "live/demo", time.Now()); err == nil {
		t.Fatal("token verified with the wrong secret")
	}
}

func TestHandleWatchTokenDefaultTTLAndTokenCallbackMode(t *testing.T) {
	h := newWatchTestHandlers(t, func(cfg *config.Config) {
		enableViewerTokenAuth(cfg)
		cfg.Auth.Subscribe.Mode = "token+callback"
	})
	w := postWatchToken(h, `{"stream_key":"live/demo"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
	}
	var resp watchTokenResponse
	if err := json.Unmarshal(decodeAPIData(t, w.Body.Bytes()), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.ExpiresIn != watchTokenDefaultTTL {
		t.Fatalf("ExpiresIn = %d, want %d", resp.ExpiresIn, watchTokenDefaultTTL)
	}
	if _, err := authtoken.Verify("viewer-secret", resp.Token, "subscribe", "live/demo", time.Now()); err != nil {
		t.Fatalf("verify token: %v", err)
	}
}

func TestHandleWatchTokenValidatesRequest(t *testing.T) {
	h := newWatchTestHandlers(t, enableViewerTokenAuth)
	cases := []struct {
		name string
		body string
		code int
	}{
		{"invalid stream key", `{"stream_key":"live/../demo"}`, http.StatusBadRequest},
		{"empty stream key", `{"stream_key":""}`, http.StatusBadRequest},
		{"ttl too small", `{"stream_key":"live/demo","ttl_seconds":29}`, http.StatusBadRequest},
		{"ttl too large", `{"stream_key":"live/demo","ttl_seconds":86401}`, http.StatusBadRequest},
		{"invalid json", `{"stream_key":`, http.StatusBadRequest},
		{"trailing data", `{"stream_key":"live/demo"}{}`, http.StatusBadRequest},
		{"oversized body", `{"stream_key":"live/demo","padding":"` + strings.Repeat("a", watchTokenBodyLimit+64) + `"}`, http.StatusRequestEntityTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := postWatchToken(h, tc.body)
			if w.Code != tc.code {
				t.Fatalf("status = %d, want %d: %s", w.Code, tc.code, w.Body.String())
			}
		})
	}
}

var playerConfigPattern = regexp.MustCompile(`(?s)<script id="liveforge-player-config" type="application/json">(.*?)</script>`)

func extractPlayerConfig(t *testing.T, body string) playerPageConfig {
	t.Helper()
	match := playerConfigPattern.FindStringSubmatch(body)
	if match == nil {
		t.Fatal("player config script tag not found")
	}
	var cfg playerPageConfig
	if err := json.Unmarshal([]byte(match[1]), &cfg); err != nil {
		t.Fatalf("decode player config: %v (%s)", err, match[1])
	}
	return cfg
}

func serveWatchPage(h *Handlers, handler func(http.ResponseWriter, *http.Request), key string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/watch/page", nil)
	req.SetPathValue("key", key)
	w := httptest.NewRecorder()
	handler(w, req)
	return w
}

func TestWatchPageRendersPlayerConfig(t *testing.T) {
	h := newWatchTestHandlers(t, func(cfg *config.Config) {
		cfg.HTTP.Enabled = true
		cfg.HTTP.Listen = ":8080"
		cfg.WebRTC.Enabled = true
		cfg.WebRTC.Listen = ":8443"
		cfg.RTMP.Enabled = true
		cfg.RTMP.Listen = ":1935"
	})
	w := serveWatchPage(h, h.handleWatchPage, "live/demo")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("missing nosniff header")
	}
	if w.Header().Get("Referrer-Policy") == "" {
		t.Fatal("missing referrer policy")
	}
	body := w.Body.String()
	for _, want := range []string{"/sdk/hls.min.js", "/sdk/mpegts.min.js", "/sdk/liveforge-player.js", "LiveForgePlayer.create", `href="/embed/live/demo"`} {
		if !strings.Contains(body, want) {
			t.Errorf("watch page missing %q", want)
		}
	}
	cfg := extractPlayerConfig(t, body)
	if cfg.StreamKey != "live/demo" || cfg.Mode != "watch" {
		t.Fatalf("config stream/mode = %q/%q", cfg.StreamKey, cfg.Mode)
	}
	if cfg.AuthRequired {
		t.Fatal("authRequired should be false when auth is disabled")
	}
	if cfg.QoEEndpoint != "/api/v1/qoe" {
		t.Fatalf("qoeEndpoint = %q", cfg.QoEEndpoint)
	}
	if _, ok := cfg.Endpoints["http"]; !ok {
		t.Errorf("endpoints missing http: %+v", cfg.Endpoints)
	}
	if _, ok := cfg.Endpoints["webrtc"]; !ok {
		t.Errorf("endpoints missing webrtc: %+v", cfg.Endpoints)
	}
	if _, ok := cfg.Endpoints["rtmp"]; ok {
		t.Errorf("rtmp endpoint should not be exposed to the player: %+v", cfg.Endpoints)
	}
}

func TestWatchPageMarksAuthRequiredAndEscapesStreamKey(t *testing.T) {
	h := newWatchTestHandlers(t, enableViewerTokenAuth)
	key := "live/<b>&demo"
	w := serveWatchPage(h, h.handleWatchPage, key)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	body := w.Body.String()
	match := playerConfigPattern.FindStringSubmatch(body)
	if match == nil {
		t.Fatal("player config script tag not found")
	}
	if strings.Contains(match[1], "<b>") {
		t.Fatalf("stream key was not HTML-escaped inside the script tag: %s", match[1])
	}
	cfg := extractPlayerConfig(t, body)
	if cfg.StreamKey != key {
		t.Fatalf("streamKey = %q, want %q", cfg.StreamKey, key)
	}
	if !cfg.AuthRequired {
		t.Fatal("authRequired should be true for token subscribe auth")
	}
}

func TestEmbedPageIsMinimalAndNoIndex(t *testing.T) {
	h := newWatchTestHandlers(t, nil)
	w := serveWatchPage(h, h.handleEmbedPage, "live/demo")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, `content="noindex"`) {
		t.Fatal("embed page missing noindex robots meta")
	}
	if !strings.Contains(body, "liveforge-player.js") {
		t.Fatal("embed page missing player script")
	}
	cfg := extractPlayerConfig(t, body)
	if cfg.Mode != "embed" || cfg.StreamKey != "live/demo" {
		t.Fatalf("config = %+v", cfg)
	}
}

func TestPlayerPageRejectsInvalidStreamKey(t *testing.T) {
	h := newWatchTestHandlers(t, nil)
	for _, key := range []string{"../etc", "live//demo", "", "live demo"} {
		w := serveWatchPage(h, h.handleWatchPage, key)
		if w.Code != http.StatusBadRequest {
			t.Errorf("key %q: status = %d, want 400", key, w.Code)
		}
		w = serveWatchPage(h, h.handleEmbedPage, key)
		if w.Code != http.StatusBadRequest {
			t.Errorf("embed key %q: status = %d, want 400", key, w.Code)
		}
	}
}

func TestSDKHandlerServesAllowlistedAssets(t *testing.T) {
	handler := sdkHandler()
	cases := []struct {
		path string
		want int
	}{
		{"/sdk/liveforge-player.js", http.StatusOK},
		{"/sdk/liveforge.js", http.StatusOK},
		{"/sdk/hls.min.js", http.StatusOK},
		{"/sdk/mpegts.min.js", http.StatusOK},
		{"/sdk/unknown.js", http.StatusNotFound},
		{"/sdk/../console", http.StatusNotFound},
		{"/sdk/", http.StatusNotFound},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s: status = %d, want %d", tc.path, w.Code, tc.want)
		}
		if tc.want != http.StatusOK {
			continue
		}
		if ct := w.Header().Get("Content-Type"); ct != "text/javascript; charset=utf-8" {
			t.Errorf("%s: Content-Type = %q", tc.path, ct)
		}
		if w.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: missing nosniff", tc.path)
		}
		if w.Header().Get("Cache-Control") == "" {
			t.Errorf("%s: missing Cache-Control", tc.path)
		}
		if w.Body.Len() == 0 {
			t.Errorf("%s: empty body", tc.path)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/sdk/liveforge-player.js", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if !strings.Contains(w.Body.String(), "LiveForgePlayer") {
		t.Fatal("liveforge-player.js does not contain LiveForgePlayer")
	}
}

func TestPermissionForWatchAndQoERoutes(t *testing.T) {
	cases := []struct {
		method, path, want string
	}{
		{http.MethodPost, "/api/v1/watch/tokens", "streams:read"},
		{http.MethodGet, "/api/v1/qoe/summary", "server:read"},
	}
	for _, tc := range cases {
		if got := permissionForRequest(httptest.NewRequest(tc.method, tc.path, nil)); got != tc.want {
			t.Errorf("permissionForRequest(%s %s) = %q, want %q", tc.method, tc.path, got, tc.want)
		}
	}
}

func TestWatchEmbedAndQoERoutesWithAPIAuth(t *testing.T) {
	cfg := newTestConfig()
	enableViewerTokenAuth(cfg)
	cfg.API.Auth.Tokens = []config.APIAuthToken{{Name: "viewer", Token: "view-token", Role: "viewer"}}
	_, _, addr := newTestModule(t, cfg)

	do := func(method, path, body, bearer string) *http.Response {
		t.Helper()
		var reader *strings.Reader
		if body != "" {
			reader = strings.NewReader(body)
		} else {
			reader = strings.NewReader("")
		}
		req, err := http.NewRequest(method, addr+path, reader)
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp
	}

	if resp := do(http.MethodGet, "/api/v1/streams", "", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated streams status = %d, want 401", resp.StatusCode)
	}
	if resp := do(http.MethodGet, "/watch/live/demo", "", ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("watch page status = %d, want 200", resp.StatusCode)
	}
	if resp := do(http.MethodGet, "/embed/live/demo", "", ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("embed page status = %d, want 200", resp.StatusCode)
	}
	if resp := do(http.MethodGet, "/sdk/liveforge-player.js", "", ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("sdk asset status = %d, want 200", resp.StatusCode)
	}
	qoeBody := `{"stream_key":"live/demo","session_id":"sess-1","protocol":"hls","event":"start"}`
	if resp := do(http.MethodPost, "/api/v1/qoe", qoeBody, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("public qoe beacon status = %d, want 200", resp.StatusCode)
	}
	if resp := do(http.MethodGet, "/api/v1/qoe/summary", "", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("qoe summary without auth status = %d, want 401", resp.StatusCode)
	}
	if resp := do(http.MethodGet, "/api/v1/qoe/summary?stream_key=live/demo", "", "view-token"); resp.StatusCode != http.StatusOK {
		t.Fatalf("qoe summary with viewer status = %d, want 200", resp.StatusCode)
	}
	if resp := do(http.MethodPost, "/api/v1/watch/tokens", `{"stream_key":"live/demo"}`, ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("watch token without auth status = %d, want 401", resp.StatusCode)
	}
	if resp := do(http.MethodPost, "/api/v1/watch/tokens", `{"stream_key":"live/demo","ttl_seconds":60}`, "view-token"); resp.StatusCode != http.StatusOK {
		t.Fatalf("watch token with viewer status = %d, want 200", resp.StatusCode)
	}
}

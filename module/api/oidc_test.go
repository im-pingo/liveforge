package api

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
)

// fakeOIDCCode is an authorization code bound to the PKCE challenge, nonce,
// and redirect URI from the authorization request.
type fakeOIDCCode struct {
	challenge   string
	nonce       string
	redirectURI string
}

// fakeOIDCProvider is an in-process OpenID Connect provider for tests. It
// serves discovery, JWKS, and token endpoints and signs ID tokens with RS256.
type fakeOIDCProvider struct {
	t   *testing.T
	srv *httptest.Server

	mu               sync.Mutex
	keys             map[string]*rsa.PrivateKey
	keyOrder         []string
	currentKid       string
	clientID         string
	clientSecret     string
	issuerOverride   string
	discoveryStatus  int
	tokenStatus      int
	signKid          string
	signKey          *rsa.PrivateKey
	mutateClaims     func(map[string]any)
	codes            map[string]fakeOIDCCode
	tokenForms       []url.Values
	tokenAuthHeaders []string
	jwksCalls        int
}

func newFakeOIDCProvider(t *testing.T) *fakeOIDCProvider {
	t.Helper()
	p := &fakeOIDCProvider{
		t:          t,
		keys:       map[string]*rsa.PrivateKey{},
		clientID:   "liveforge-console",
		codes:      map[string]fakeOIDCCode{},
		currentKid: "key-1",
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	p.keys["key-1"] = key
	p.keyOrder = []string{"key-1"}
	p.srv = httptest.NewServer(http.HandlerFunc(p.serve))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *fakeOIDCProvider) serve(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		if p.discoveryStatus != 0 {
			http.Error(w, "discovery unavailable", p.discoveryStatus)
			return
		}
		issuer := p.srv.URL
		if p.issuerOverride != "" {
			issuer = p.issuerOverride
		}
		writeJSONBody(w, map[string]any{
			"issuer":                                issuer,
			"authorization_endpoint":                p.srv.URL + "/authorize",
			"token_endpoint":                        p.srv.URL + "/token",
			"jwks_uri":                              p.srv.URL + "/jwks",
			"response_types_supported":              []string{"code"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
			"token_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post"},
			"code_challenge_methods_supported":      []string{"S256"},
		})
	case "/jwks":
		p.jwksCalls++
		keys := make([]map[string]any, 0, len(p.keyOrder))
		for _, kid := range p.keyOrder {
			key := p.keys[kid]
			keys = append(keys, map[string]any{
				"kty": "RSA",
				"kid": kid,
				"use": "sig",
				"alg": "RS256",
				"n":   base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
				"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
			})
		}
		writeJSONBody(w, map[string]any{"keys": keys})
	case "/token":
		p.serveTokenLocked(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (p *fakeOIDCProvider) serveTokenLocked(w http.ResponseWriter, r *http.Request) {
	if p.tokenStatus != 0 {
		http.Error(w, `{"error":"invalid_client"}`, p.tokenStatus)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, `{"error":"invalid_request"}`, http.StatusBadRequest)
		return
	}
	p.tokenForms = append(p.tokenForms, r.PostForm)
	p.tokenAuthHeaders = append(p.tokenAuthHeaders, r.Header.Get("Authorization"))
	if p.clientSecret != "" {
		user, pass, ok := r.BasicAuth()
		if !ok || user != p.clientID || pass != p.clientSecret {
			http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
			return
		}
	}
	if r.PostForm.Get("grant_type") != "authorization_code" ||
		r.PostForm.Get("client_id") != p.clientID ||
		r.PostForm.Get("code_verifier") == "" {
		http.Error(w, `{"error":"invalid_request"}`, http.StatusBadRequest)
		return
	}
	code, ok := p.codes[r.PostForm.Get("code")]
	if !ok {
		http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
		return
	}
	delete(p.codes, r.PostForm.Get("code"))
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if base64.RawURLEncoding.EncodeToString(sum[:]) != code.challenge ||
		r.PostForm.Get("redirect_uri") != code.redirectURI {
		http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
		return
	}
	now := time.Now()
	claims := map[string]any{
		"iss":                p.srv.URL,
		"sub":                "user-123",
		"aud":                p.clientID,
		"exp":                now.Add(5 * time.Minute).Unix(),
		"iat":                now.Unix(),
		"nonce":              code.nonce,
		"preferred_username": "alice",
		"email":              "alice@example.com",
		"roles":              []string{"liveforge-admins"},
	}
	if p.mutateClaims != nil {
		p.mutateClaims(claims)
	}
	kid := p.currentKid
	if p.signKid != "" {
		kid = p.signKid
	}
	key := p.keys[kid]
	if p.signKey != nil {
		key = p.signKey
	}
	writeJSONBody(w, map[string]any{
		"access_token": "fake-access-token",
		"token_type":   "Bearer",
		"expires_in":   3600,
		"id_token":     signRS256JWT(p.t, key, kid, claims),
	})
}

func writeJSONBody(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

func signRS256JWT(t *testing.T, key *rsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	header, err := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": kid})
	if err != nil {
		t.Fatalf("marshal jwt header: %v", err)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal jwt claims: %v", err)
	}
	signingInput := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)
	sum := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// issueCode registers an authorization code for the parameters the client
// sent to the authorization endpoint.
func (p *fakeOIDCProvider) issueCode(authQuery url.Values) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		p.t.Fatalf("generate code: %v", err)
	}
	code := "code-" + base64.RawURLEncoding.EncodeToString(raw[:])
	p.codes[code] = fakeOIDCCode{
		challenge:   authQuery.Get("code_challenge"),
		nonce:       authQuery.Get("nonce"),
		redirectURI: authQuery.Get("redirect_uri"),
	}
	return code
}

// rotateKey adds a new signing key and makes it current.
func (p *fakeOIDCProvider) rotateKey(kid string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		p.t.Fatalf("generate rotated key: %v", err)
	}
	p.keys[kid] = key
	p.keyOrder = append(p.keyOrder, kid)
	p.currentKid = kid
}

func (p *fakeOIDCProvider) tokenForm(i int) url.Values {
	p.mu.Lock()
	defer p.mu.Unlock()
	if i < 0 {
		i = len(p.tokenForms) + i
	}
	if i < 0 || i >= len(p.tokenForms) {
		return nil
	}
	return p.tokenForms[i]
}

func (p *fakeOIDCProvider) jwksFetchCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.jwksCalls
}

func withOIDCConfig(cfg *config.Config, issuer, clientID string) {
	cfg.API.Auth.OIDC.Enabled = true
	cfg.API.Auth.OIDC.Issuer = issuer
	cfg.API.Auth.OIDC.ClientID = clientID
	cfg.API.Auth.OIDC.RoleMapping = map[string][]string{
		"admin":    {"liveforge-admins"},
		"operator": {"liveforge-ops"},
	}
}

// startOIDCLogin performs GET /console/oidc/login and returns the parsed
// authorization redirect and the state cookie.
func startOIDCLogin(t *testing.T, handler http.Handler, redirect string) (*url.URL, *http.Cookie) {
	t.Helper()
	path := "/console/oidc/login"
	if redirect != "" {
		path += "?redirect=" + url.QueryEscape(redirect)
	}
	req := httptest.NewRequest(http.MethodGet, path, nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusFound {
		t.Fatalf("oidc login status = %d body = %s", w.Code, w.Body.String())
	}
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse authorization redirect: %v", err)
	}
	cookie := responseCookie(w, "lf_oidc")
	if cookie == nil {
		t.Fatal("oidc login did not set the state cookie")
	}
	return loc, cookie
}

func oidcCallbackRequest(t *testing.T, handler http.Handler, query url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/console/oidc/callback?"+query.Encode(), nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w
}

func TestOIDCSSOLoginFlowIssuesSession(t *testing.T) {
	provider := newFakeOIDCProvider(t)
	provider.clientSecret = "shh-secret"
	_, audit, state, handler := newAuthAPITestServer(t, func(cfg *config.Config) {
		withConsoleLogin(cfg, false)
		withOIDCConfig(cfg, provider.srv.URL, provider.clientID)
		cfg.API.Auth.OIDC.ClientSecret = provider.clientSecret
	})

	loc, stateCookie := startOIDCLogin(t, handler, "/console/ai")
	if got, want := loc.Scheme+"://"+loc.Host+loc.Path, provider.srv.URL+"/authorize"; got != want {
		t.Fatalf("authorization endpoint = %q, want %q", got, want)
	}
	q := loc.Query()
	if q.Get("response_type") != "code" || q.Get("client_id") != provider.clientID ||
		q.Get("redirect_uri") != "http://example.com/console/oidc/callback" ||
		q.Get("scope") != "openid profile email" || q.Get("code_challenge_method") != "S256" ||
		q.Get("state") == "" || q.Get("nonce") == "" || q.Get("code_challenge") == "" {
		t.Fatalf("authorization query = %v", q)
	}
	if !stateCookie.HttpOnly || stateCookie.Path != "/console/oidc" || stateCookie.SameSite != http.SameSiteLaxMode ||
		stateCookie.MaxAge != 600 || stateCookie.Value == "" {
		t.Fatalf("state cookie = %#v", stateCookie)
	}

	code := provider.issueCode(q)
	cb := oidcCallbackRequest(t, handler, url.Values{"code": {code}, "state": {q.Get("state")}}, stateCookie)
	if cb.Code != http.StatusSeeOther {
		t.Fatalf("callback status = %d body = %s", cb.Code, cb.Body.String())
	}
	if got := cb.Header().Get("Location"); got != "/console/ai" {
		t.Fatalf("callback redirect = %q, want /console/ai", got)
	}
	session := responseCookie(cb, "lf_session")
	if session == nil {
		t.Fatal("callback did not set lf_session")
	}
	if !strings.HasPrefix(session.Value, "v2.") || !session.HttpOnly || session.SameSite != http.SameSiteStrictMode {
		t.Fatalf("session cookie = %#v", session)
	}
	if session.MaxAge != int((12*time.Hour)/time.Second) {
		t.Fatalf("session cookie max-age = %d", session.MaxAge)
	}
	info, ok := parseSessionTokenV2(state.sessionSecretValue(), session.Value, time.Now())
	if !ok || info.Name != "alice" || info.Role != "admin" || !info.MFA {
		t.Fatalf("session info = %#v ok=%v", info, ok)
	}
	cleared := responseCookie(cb, "lf_oidc")
	if cleared == nil || cleared.MaxAge >= 0 {
		t.Fatalf("state cookie was not cleared: %#v", cleared)
	}

	form := provider.tokenForm(-1)
	if form == nil {
		t.Fatal("token endpoint was not called")
	}
	if form.Get("grant_type") != "authorization_code" || form.Get("code") != code ||
		form.Get("client_id") != provider.clientID ||
		form.Get("redirect_uri") != q.Get("redirect_uri") || form.Get("code_verifier") == "" {
		t.Fatalf("token form = %v", form)
	}
	if len(provider.tokenAuthHeaders) == 0 || !strings.HasPrefix(provider.tokenAuthHeaders[0], "Basic ") {
		t.Fatalf("token client auth = %v", provider.tokenAuthHeaders)
	}

	entries := audit.Entries()
	if len(entries) == 0 {
		t.Fatal("expected an audit entry for the SSO login")
	}
	last := entries[len(entries)-1]
	if last.Action != "console:login" || last.Result != "success" || last.Principal != "alice" ||
		last.Role != "admin" || last.Resource != "/console/oidc/callback" || last.RequestID == "" {
		t.Fatalf("audit entry = %#v", last)
	}

	// The issued session cookie unlocks both the console and the management API.
	for _, path := range []string{"/console", "/api/v1/server/info"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(session)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s with sso session = %d body = %s", path, w.Code, w.Body.String())
		}
	}
}

func TestOIDCClaimsMapping(t *testing.T) {
	cases := []struct {
		name     string
		mutate   func(map[string]any)
		username string
		role     string
	}{
		{
			name:     "highest ranked mapped role wins",
			mutate:   func(c map[string]any) { c["roles"] = []string{"liveforge-ops", "liveforge-admins"} },
			username: "alice",
			role:     "admin",
		},
		{
			name:     "string role claim maps operator",
			mutate:   func(c map[string]any) { c["roles"] = "liveforge-ops" },
			username: "alice",
			role:     "operator",
		},
		{
			name:     "unmapped role falls back to default role",
			mutate:   func(c map[string]any) { c["roles"] = []string{"some-other-group"} },
			username: "alice",
			role:     "viewer",
		},
		{
			name:     "missing role claim falls back to default role",
			mutate:   func(c map[string]any) { delete(c, "roles") },
			username: "alice",
			role:     "viewer",
		},
		{
			name: "username claim falls back to email",
			mutate: func(c map[string]any) {
				delete(c, "preferred_username")
			},
			username: "alice@example.com",
			role:     "admin",
		},
		{
			name: "username claim falls back to subject",
			mutate: func(c map[string]any) {
				delete(c, "preferred_username")
				delete(c, "email")
			},
			username: "user-123",
			role:     "admin",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider := newFakeOIDCProvider(t)
			provider.mutateClaims = tc.mutate
			_, _, state, handler := newAuthAPITestServer(t, func(cfg *config.Config) {
				withOIDCConfig(cfg, provider.srv.URL, provider.clientID)
			})
			loc, cookie := startOIDCLogin(t, handler, "")
			q := loc.Query()
			code := provider.issueCode(q)
			cb := oidcCallbackRequest(t, handler, url.Values{"code": {code}, "state": {q.Get("state")}}, cookie)
			if cb.Code != http.StatusSeeOther {
				t.Fatalf("callback status = %d body = %s", cb.Code, cb.Body.String())
			}
			session := responseCookie(cb, "lf_session")
			if session == nil {
				t.Fatal("callback did not set lf_session")
			}
			info, ok := parseSessionTokenV2(state.sessionSecretValue(), session.Value, time.Now())
			if !ok || info.Name != tc.username || info.Role != tc.role {
				t.Fatalf("session info = %#v ok=%v, want name=%q role=%q", info, ok, tc.username, tc.role)
			}
		})
	}
}

func TestOIDCCallbackRejections(t *testing.T) {
	type rejectCase struct {
		name       string
		setup      func(p *fakeOIDCProvider, cfg *config.Config)
		callback   func(p *fakeOIDCProvider, q url.Values, cookie *http.Cookie) (url.Values, *http.Cookie)
		statusCode int
	}
	valid := func(p *fakeOIDCProvider, q url.Values, cookie *http.Cookie) (url.Values, *http.Cookie) {
		code := p.issueCode(q)
		return url.Values{"code": {code}, "state": {q.Get("state")}}, cookie
	}
	cases := []rejectCase{
		{
			name: "state mismatch",
			callback: func(p *fakeOIDCProvider, q url.Values, cookie *http.Cookie) (url.Values, *http.Cookie) {
				code := p.issueCode(q)
				return url.Values{"code": {code}, "state": {"forged-state"}}, cookie
			},
			statusCode: http.StatusBadRequest,
		},
		{
			name: "missing state cookie",
			callback: func(p *fakeOIDCProvider, q url.Values, cookie *http.Cookie) (url.Values, *http.Cookie) {
				code := p.issueCode(q)
				return url.Values{"code": {code}, "state": {q.Get("state")}}, nil
			},
			statusCode: http.StatusBadRequest,
		},
		{
			name: "tampered state cookie",
			callback: func(p *fakeOIDCProvider, q url.Values, cookie *http.Cookie) (url.Values, *http.Cookie) {
				code := p.issueCode(q)
				tampered := *cookie // #nosec G124 -- test tampering with a response cookie copy; attributes are unchanged.
				tampered.Value = cookie.Value + "00"
				return url.Values{"code": {code}, "state": {q.Get("state")}}, &tampered
			},
			statusCode: http.StatusBadRequest,
		},
		{
			name: "provider returned error",
			callback: func(p *fakeOIDCProvider, q url.Values, cookie *http.Cookie) (url.Values, *http.Cookie) {
				return url.Values{"error": {"access_denied"}, "state": {q.Get("state")}}, cookie
			},
			statusCode: http.StatusBadRequest,
		},
		{
			name: "missing code",
			callback: func(p *fakeOIDCProvider, q url.Values, cookie *http.Cookie) (url.Values, *http.Cookie) {
				return url.Values{"state": {q.Get("state")}}, cookie
			},
			statusCode: http.StatusBadRequest,
		},
		{
			name: "unknown signing key",
			setup: func(p *fakeOIDCProvider, cfg *config.Config) {
				key, err := rsa.GenerateKey(rand.Reader, 2048)
				if err != nil {
					t.Fatalf("generate rogue key: %v", err)
				}
				p.signKey = key
				p.signKid = "key-1" // known kid, invalid signature
			},
			callback:   valid,
			statusCode: http.StatusBadRequest,
		},
		{
			name: "unlisted signing key id",
			setup: func(p *fakeOIDCProvider, cfg *config.Config) {
				p.signKid = "missing-kid"
			},
			callback:   valid,
			statusCode: http.StatusBadRequest,
		},
		{
			name: "wrong nonce",
			setup: func(p *fakeOIDCProvider, cfg *config.Config) {
				p.mutateClaims = func(c map[string]any) { c["nonce"] = "other-nonce" }
			},
			callback:   valid,
			statusCode: http.StatusBadRequest,
		},
		{
			name: "wrong audience",
			setup: func(p *fakeOIDCProvider, cfg *config.Config) {
				p.mutateClaims = func(c map[string]any) { c["aud"] = "another-client" }
			},
			callback:   valid,
			statusCode: http.StatusBadRequest,
		},
		{
			name: "wrong issuer",
			setup: func(p *fakeOIDCProvider, cfg *config.Config) {
				p.mutateClaims = func(c map[string]any) { c["iss"] = "https://evil.example.com" }
			},
			callback:   valid,
			statusCode: http.StatusBadRequest,
		},
		{
			name: "expired id token",
			setup: func(p *fakeOIDCProvider, cfg *config.Config) {
				p.mutateClaims = func(c map[string]any) {
					c["exp"] = time.Now().Add(-10 * time.Minute).Unix()
					c["iat"] = time.Now().Add(-20 * time.Minute).Unix()
				}
			},
			callback:   valid,
			statusCode: http.StatusBadRequest,
		},
		{
			name: "missing subject",
			setup: func(p *fakeOIDCProvider, cfg *config.Config) {
				p.mutateClaims = func(c map[string]any) { delete(c, "sub") }
			},
			callback:   valid,
			statusCode: http.StatusBadRequest,
		},
		{
			name: "token endpoint rejects code",
			setup: func(p *fakeOIDCProvider, cfg *config.Config) {
				p.tokenStatus = http.StatusBadRequest
			},
			callback:   valid,
			statusCode: http.StatusBadRequest,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider := newFakeOIDCProvider(t)
			_, audit, _, handler := newAuthAPITestServer(t, func(cfg *config.Config) {
				withOIDCConfig(cfg, provider.srv.URL, provider.clientID)
				if tc.setup != nil {
					tc.setup(provider, cfg)
				}
			})
			loc, cookie := startOIDCLogin(t, handler, "")
			q := loc.Query()
			query, cbCookie := tc.callback(provider, q, cookie)
			cb := oidcCallbackRequest(t, handler, query, cbCookie)
			if cb.Code != tc.statusCode {
				t.Fatalf("callback status = %d, want %d, body = %s", cb.Code, tc.statusCode, cb.Body.String())
			}
			if session := responseCookie(cb, "lf_session"); session != nil {
				t.Fatalf("rejected callback must not set lf_session: %#v", session)
			}
			entries := audit.Entries()
			if len(entries) == 0 {
				t.Fatal("expected an audit entry for the rejected login")
			}
			last := entries[len(entries)-1]
			if last.Action != "console:login" || last.Result != "unauthorized" || last.Resource != "/console/oidc/callback" {
				t.Fatalf("audit entry = %#v", last)
			}
		})
	}
}

func TestOIDCKeyRotationRefetchesJWKS(t *testing.T) {
	provider := newFakeOIDCProvider(t)
	_, _, state, handler := newAuthAPITestServer(t, func(cfg *config.Config) {
		withOIDCConfig(cfg, provider.srv.URL, provider.clientID)
	})
	login := func() {
		loc, cookie := startOIDCLogin(t, handler, "")
		q := loc.Query()
		code := provider.issueCode(q)
		cb := oidcCallbackRequest(t, handler, url.Values{"code": {code}, "state": {q.Get("state")}}, cookie)
		if cb.Code != http.StatusSeeOther {
			t.Fatalf("callback status = %d body = %s", cb.Code, cb.Body.String())
		}
		session := responseCookie(cb, "lf_session")
		if session == nil {
			t.Fatal("callback did not set lf_session")
		}
		if _, ok := parseSessionTokenV2(state.sessionSecretValue(), session.Value, time.Now()); !ok {
			t.Fatal("issued session token is invalid")
		}
	}
	login()
	firstFetch := provider.jwksFetchCount()
	if firstFetch != 1 {
		t.Fatalf("jwks fetches after first login = %d, want 1", firstFetch)
	}
	login()
	if provider.jwksFetchCount() != 1 {
		t.Fatalf("jwks was refetched without a key change: %d", provider.jwksFetchCount())
	}
	provider.rotateKey("key-2")
	login()
	if provider.jwksFetchCount() != 2 {
		t.Fatalf("jwks fetches after rotation = %d, want 2", provider.jwksFetchCount())
	}
	provider.rotateKey("key-3")
	login()
	if provider.jwksFetchCount() != 3 {
		t.Fatalf("jwks fetches after second rotation = %d, want 3", provider.jwksFetchCount())
	}
}

func TestOIDCOnlyConsoleHidesPasswordLogin(t *testing.T) {
	provider := newFakeOIDCProvider(t)
	_, _, state, handler := newAuthAPITestServer(t, func(cfg *config.Config) {
		withOIDCConfig(cfg, provider.srv.URL, provider.clientID)
		cfg.API.Console.Username = ""
		cfg.API.Console.Password = ""
		cfg.API.Console.Role = ""
	})
	// Public client: no client secret configured.
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/console/login?redirect=/console/ai", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("login page status = %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "Sign in with SSO") ||
		!strings.Contains(body, `href="/console/oidc/login?redirect=%2Fconsole%2Fai"`) {
		t.Fatalf("oidc-only login page missing sso link: %s", body)
	}
	if strings.Contains(body, `name="password"`) || strings.Contains(body, `name="username"`) {
		t.Fatalf("oidc-only login page must hide the password form: %s", body)
	}
	// Empty credentials must never authenticate an OIDC-only console.
	post := consoleFormRequest(t, handler, url.Values{"username": {""}, "password": {""}})
	if post.Code != http.StatusUnauthorized || responseCookie(post, "lf_session") != nil {
		t.Fatalf("empty password login on oidc-only console = %d cookie=%v", post.Code, responseCookie(post, "lf_session"))
	}

	// The public client completes the code + PKCE flow without a secret.
	loc, cookie := startOIDCLogin(t, handler, "")
	q := loc.Query()
	code := provider.issueCode(q)
	cb := oidcCallbackRequest(t, handler, url.Values{"code": {code}, "state": {q.Get("state")}}, cookie)
	if cb.Code != http.StatusSeeOther {
		t.Fatalf("public client callback status = %d body = %s", cb.Code, cb.Body.String())
	}
	form := provider.tokenForm(-1)
	if form.Get("client_secret") != "" || form.Get("client_id") != provider.clientID {
		t.Fatalf("public client token form = %v", form)
	}
	if hdr := provider.tokenAuthHeaders[len(provider.tokenAuthHeaders)-1]; hdr != "" {
		t.Fatalf("public client sent an authorization header: %q", hdr)
	}
	session := responseCookie(cb, "lf_session")
	if session == nil {
		t.Fatal("public client callback did not set lf_session")
	}
	if _, ok := parseSessionTokenV2(state.sessionSecretValue(), session.Value, time.Now()); !ok {
		t.Fatal("public client session token is invalid")
	}
}

func TestOIDCDisabledReturnsNotFound(t *testing.T) {
	_, _, _, handler := newAuthAPITestServer(t, func(cfg *config.Config) {
		cfg.API.Auth.OIDC.Enabled = false
	})
	for _, path := range []string{"/console/oidc/login", "/console/oidc/callback?code=x&state=y"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusNotFound {
			t.Fatalf("GET %s with oidc disabled = %d, want 404", path, w.Code)
		}
	}
}

func TestOIDCDiscoveryFailuresRejectLogin(t *testing.T) {
	t.Run("issuer mismatch", func(t *testing.T) {
		provider := newFakeOIDCProvider(t)
		provider.issuerOverride = "https://other.example.com"
		_, audit, _, handler := newAuthAPITestServer(t, func(cfg *config.Config) {
			withOIDCConfig(cfg, provider.srv.URL, provider.clientID)
		})
		req := httptest.NewRequest(http.MethodGet, "/console/oidc/login", nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusBadGateway {
			t.Fatalf("login status with mismatched issuer = %d body = %s", w.Code, w.Body.String())
		}
		if responseCookie(w, "lf_oidc") != nil || w.Header().Get("Location") != "" {
			t.Fatal("failed discovery must not set a state cookie or redirect")
		}
		entries := audit.Entries()
		if len(entries) == 0 {
			t.Fatal("expected a failure audit entry")
		}
		last := entries[len(entries)-1]
		if last.Action != "console:login" || last.Result != "unauthorized" || last.Resource != "/console/oidc/login" {
			t.Fatalf("audit entry = %#v", last)
		}
	})
	t.Run("provider unreachable", func(t *testing.T) {
		provider := newFakeOIDCProvider(t)
		provider.discoveryStatus = http.StatusInternalServerError
		_, _, _, handler := newAuthAPITestServer(t, func(cfg *config.Config) {
			withOIDCConfig(cfg, provider.srv.URL, provider.clientID)
		})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/console/oidc/login", nil))
		if w.Code != http.StatusBadGateway {
			t.Fatalf("login status with failing discovery = %d body = %s", w.Code, w.Body.String())
		}
	})
	t.Run("discovery endpoint not https or loopback", func(t *testing.T) {
		// A discovery document that advertises an insecure token endpoint must
		// be rejected before any redirect is issued.
		var insecure *httptest.Server
		insecure = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/.well-known/openid-configuration" {
				writeJSONBody(w, map[string]any{ // #nosec G101 -- synthetic discovery document for an insecure-endpoint test.
					"issuer":                 insecure.URL,
					"authorization_endpoint": "https://idp.example.com/authorize",
					"token_endpoint":         "http://idp.example.com/token",
					"jwks_uri":               "https://idp.example.com/jwks",
				})
				return
			}
			http.NotFound(w, r)
		}))
		defer insecure.Close()
		_, _, _, insecureHandler := newAuthAPITestServer(t, func(cfg *config.Config) {
			withOIDCConfig(cfg, insecure.URL, "liveforge-console")
		})
		w := httptest.NewRecorder()
		insecureHandler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/console/oidc/login", nil))
		if w.Code != http.StatusBadGateway {
			t.Fatalf("login status with insecure discovery endpoint = %d body = %s", w.Code, w.Body.String())
		}
	})
}

func TestOIDCCallbackLoginRedirectIsSanitized(t *testing.T) {
	provider := newFakeOIDCProvider(t)
	_, _, _, handler := newAuthAPITestServer(t, func(cfg *config.Config) {
		withOIDCConfig(cfg, provider.srv.URL, provider.clientID)
	})
	loc, cookie := startOIDCLogin(t, handler, "https://evil.example.com/phish")
	q := loc.Query()
	code := provider.issueCode(q)
	cb := oidcCallbackRequest(t, handler, url.Values{"code": {code}, "state": {q.Get("state")}}, cookie)
	if cb.Code != http.StatusSeeOther {
		t.Fatalf("callback status = %d body = %s", cb.Code, cb.Body.String())
	}
	if got := cb.Header().Get("Location"); got != "/console" {
		t.Fatalf("external redirect not sanitized: %q", got)
	}
}

package api

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/im-pingo/liveforge/config"
)

const (
	oidcStateCookieName   = "lf_oidc"
	oidcLoginPath         = "/console/oidc/login"
	oidcCallbackPath      = "/console/oidc/callback"
	oidcStateCookiePath   = "/console/oidc"
	oidcStateTTL          = 10 * time.Minute
	oidcDefaultSessionTTL = 12 * time.Hour
	oidcHTTPTimeout       = 10 * time.Second
	oidcMaxBodyBytes      = 1 << 20
	oidcClockSkew         = 60 * time.Second
	oidcMetadataTTL       = 10 * time.Minute
)

// oidcDiscovery is the subset of the OpenID Provider Metadata used by the
// authorization code flow.
type oidcDiscovery struct {
	Issuer                 string   `json:"issuer"`
	AuthorizationEndpoint  string   `json:"authorization_endpoint"`
	TokenEndpoint          string   `json:"token_endpoint"`
	JWKSURI                string   `json:"jwks_uri"`
	TokenEndpointAuthModes []string `json:"token_endpoint_auth_methods_supported"`
}

type oidcJWK struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

type oidcJWKS struct {
	Keys []oidcJWK `json:"keys"`
}

type oidcCachedJWKS struct {
	keys      []oidcJWK
	fetchedAt time.Time
}

// oidcClient caches provider metadata and signing keys across logins.
type oidcClient struct {
	mu           sync.Mutex
	httpClient   *http.Client
	discovery    *oidcDiscovery
	discoveryIss string
	discoveryAt  time.Time
	jwks         map[string]oidcCachedJWKS
}

func newOIDCClient() *oidcClient {
	return &oidcClient{
		httpClient: &http.Client{
			Timeout: oidcHTTPTimeout,
			// Provider endpoints are validated before use; never follow
			// redirects to unvalidated URLs.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		jwks: map[string]oidcCachedJWKS{},
	}
}

func (h *Handlers) oidcProvider() *oidcClient {
	h.oidcOnce.Do(func() { h.oidc = newOIDCClient() })
	return h.oidc
}

// oidcPendingState is stored in the signed state cookie between the
// authorization redirect and the callback.
type oidcPendingState struct {
	State    string `json:"state"`
	Nonce    string `json:"nonce"`
	Verifier string `json:"verifier"`
	Redirect string `json:"redirect"`
}

func oidcStateKey(secret []byte) []byte {
	h := sha256.New()
	h.Write([]byte("liveforge-oidc-state:"))
	h.Write(secret)
	return h.Sum(nil)
}

func signOIDCState(secret []byte, pending oidcPendingState, now time.Time) (string, error) {
	data, err := json.Marshal(pending)
	if err != nil {
		return "", err
	}
	payload := "v1." + strconv.FormatInt(now.Add(oidcStateTTL).Unix(), 10) + "." +
		base64.RawURLEncoding.EncodeToString(data)
	mac := hmac.New(sha256.New, oidcStateKey(secret))
	mac.Write([]byte(payload))
	return payload + "." + hex.EncodeToString(mac.Sum(nil)), nil
}

func parseOIDCState(secret []byte, value string, now time.Time) (oidcPendingState, bool) {
	parts := strings.Split(value, ".")
	if len(parts) != 4 || parts[0] != "v1" {
		return oidcPendingState{}, false
	}
	payload := strings.Join(parts[:3], ".")
	mac := hmac.New(sha256.New, oidcStateKey(secret))
	mac.Write([]byte(payload))
	if !hmac.Equal([]byte(parts[3]), []byte(hex.EncodeToString(mac.Sum(nil)))) {
		return oidcPendingState{}, false
	}
	expiry, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || now.Unix() >= expiry {
		return oidcPendingState{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return oidcPendingState{}, false
	}
	var pending oidcPendingState
	if err := json.Unmarshal(raw, &pending); err != nil {
		return oidcPendingState{}, false
	}
	if pending.State == "" || pending.Nonce == "" || pending.Verifier == "" {
		return oidcPendingState{}, false
	}
	pending.Redirect = consoleLoginRedirect(pending.Redirect)
	return pending, true
}

func oidcStateCookie(value string, secure bool, maxAge int) *http.Cookie {
	return &http.Cookie{ // #nosec G124 -- Secure follows the console's TLS policy, including explicitly configured HTTP listeners.
		Name:     oidcStateCookieName,
		Value:    value,
		Path:     oidcStateCookiePath,
		HttpOnly: true,
		Secure:   secure,
		// Lax allows the cookie to accompany the top-level redirect back from
		// the identity provider.
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	}
}

func oidcRandomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func oidcScopes(scopes []string) []string {
	if len(scopes) == 0 {
		return []string{"openid", "profile", "email"}
	}
	out := make([]string, 0, len(scopes)+1)
	hasOpenID := false
	for _, scope := range scopes {
		scope = strings.TrimSpace(scope)
		if scope == "" {
			continue
		}
		if scope == "openid" {
			hasOpenID = true
		}
		out = append(out, scope)
	}
	if !hasOpenID {
		out = append([]string{"openid"}, out...)
	}
	return out
}

func (h *Handlers) oidcEnabled(cfg config.APIConfig) bool {
	return cfg.Auth.OIDC.Enabled && h.auth != nil && h.auth.enabled()
}

func (h *Handlers) oidcSecure(cfg config.APIConfig) bool {
	return h.server.HasTLS() && (cfg.TLS == nil || *cfg.TLS)
}

func oidcRedirectURL(r *http.Request, cfg config.OIDCConfig) string {
	if cfg.RedirectURL != "" {
		return cfg.RedirectURL
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host + oidcCallbackPath
}

func validOIDCEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	if strings.EqualFold(u.Scheme, "https") {
		return true
	}
	if strings.EqualFold(u.Scheme, "http") {
		return isLoopbackOIDCHost(u.Hostname())
	}
	return false
}

func isLoopbackOIDCHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func sameOIDCIssuer(a, b string) bool {
	a = strings.TrimRight(a, "/")
	b = strings.TrimRight(b, "/")
	return a != "" && a == b
}

// discover fetches and caches the provider metadata. The document must
// advertise exactly the configured issuer and https (or loopback) endpoints.
func (c *oidcClient) discover(ctx context.Context, cfg config.OIDCConfig) (*oidcDiscovery, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.discovery != nil && c.discoveryIss == cfg.Issuer && time.Since(c.discoveryAt) < oidcMetadataTTL {
		return c.discovery, nil
	}
	target := strings.TrimRight(cfg.Issuer, "/") + "/.well-known/openid-configuration"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, fmt.Errorf("build discovery request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch discovery: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("discovery status %d", resp.StatusCode)
	}
	var doc oidcDiscovery
	if err := json.NewDecoder(io.LimitReader(resp.Body, oidcMaxBodyBytes)).Decode(&doc); err != nil {
		return nil, fmt.Errorf("decode discovery: %w", err)
	}
	if !sameOIDCIssuer(doc.Issuer, cfg.Issuer) {
		return nil, errors.New("discovery issuer mismatch")
	}
	if !validOIDCEndpoint(doc.AuthorizationEndpoint) || !validOIDCEndpoint(doc.TokenEndpoint) || !validOIDCEndpoint(doc.JWKSURI) {
		return nil, errors.New("discovery advertises an insecure endpoint")
	}
	c.discovery = &doc
	c.discoveryIss = cfg.Issuer
	c.discoveryAt = time.Now()
	return c.discovery, nil
}

func (c *oidcClient) fetchJWKS(ctx context.Context, jwksURI string, force bool) ([]oidcJWK, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.jwks == nil {
		c.jwks = map[string]oidcCachedJWKS{}
	}
	if cached, ok := c.jwks[jwksURI]; ok && !force && time.Since(cached.fetchedAt) < oidcMetadataTTL {
		return cached.keys, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, jwksURI, nil)
	if err != nil {
		return nil, fmt.Errorf("build jwks request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch jwks: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("jwks status %d", resp.StatusCode)
	}
	var doc oidcJWKS
	if err := json.NewDecoder(io.LimitReader(resp.Body, oidcMaxBodyBytes)).Decode(&doc); err != nil {
		return nil, fmt.Errorf("decode jwks: %w", err)
	}
	c.jwks[jwksURI] = oidcCachedJWKS{keys: doc.Keys, fetchedAt: time.Now()}
	return doc.Keys, nil
}

type oidcTokenResponse struct {
	IDToken     string `json:"id_token"`
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int64  `json:"expires_in"`
}

func oidcTokenAuthMethod(disc *oidcDiscovery) string {
	if len(disc.TokenEndpointAuthModes) == 0 {
		return "client_secret_basic"
	}
	hasPost := false
	for _, method := range disc.TokenEndpointAuthModes {
		if method == "client_secret_basic" {
			return "client_secret_basic"
		}
		if method == "client_secret_post" {
			hasPost = true
		}
	}
	if hasPost {
		return "client_secret_post"
	}
	return "client_secret_basic"
}

// exchangeCode redeems the authorization code with the PKCE verifier. The
// client secret is sent with client_secret_basic unless the provider only
// advertises client_secret_post. Public clients send no secret.
func (c *oidcClient) exchangeCode(ctx context.Context, cfg config.OIDCConfig, disc *oidcDiscovery, code, verifier, redirectURI string) (oidcTokenResponse, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)
	form.Set("client_id", cfg.ClientID)
	form.Set("code_verifier", verifier)
	useBasic := false
	if cfg.ClientSecret != "" {
		if oidcTokenAuthMethod(disc) == "client_secret_post" {
			form.Set("client_secret", cfg.ClientSecret)
		} else {
			useBasic = true
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, disc.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return oidcTokenResponse{}, fmt.Errorf("build token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if useBasic {
		req.SetBasicAuth(url.QueryEscape(cfg.ClientID), url.QueryEscape(cfg.ClientSecret))
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return oidcTokenResponse{}, fmt.Errorf("token request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return oidcTokenResponse{}, fmt.Errorf("token endpoint status %d", resp.StatusCode)
	}
	var token oidcTokenResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, oidcMaxBodyBytes)).Decode(&token); err != nil {
		return oidcTokenResponse{}, fmt.Errorf("decode token response: %w", err)
	}
	if token.IDToken == "" {
		return oidcTokenResponse{}, errors.New("token response has no id_token")
	}
	return token, nil
}

func oidcJWTAlg(alg string) (crypto.Hash, bool) {
	switch alg {
	case "RS256", "PS256", "ES256":
		return crypto.SHA256, true
	case "RS384", "PS384", "ES384":
		return crypto.SHA384, true
	case "RS512", "PS512", "ES512":
		return crypto.SHA512, true
	case "EdDSA":
		return 0, true
	default:
		return 0, false
	}
}

func decodeJWKSegment(raw string) ([]byte, error) {
	if b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(raw, "=")); err == nil {
		return b, nil
	}
	return base64.URLEncoding.DecodeString(raw)
}

func oidcPublicKey(key oidcJWK) (any, bool) {
	switch key.Kty {
	case "RSA":
		nBytes, err := decodeJWKSegment(key.N)
		if err != nil || len(nBytes) == 0 {
			return nil, false
		}
		eBytes, err := decodeJWKSegment(key.E)
		if err != nil || len(eBytes) == 0 || len(eBytes) > 4 {
			return nil, false
		}
		e := 0
		for _, b := range eBytes {
			e = e<<8 | int(b)
		}
		if e < 3 {
			return nil, false
		}
		return &rsa.PublicKey{N: new(big.Int).SetBytes(nBytes), E: e}, true
	case "EC":
		var curve elliptic.Curve
		switch key.Crv {
		case "P-256":
			curve = elliptic.P256()
		case "P-384":
			curve = elliptic.P384()
		case "P-521":
			curve = elliptic.P521()
		default:
			return nil, false
		}
		xBytes, err := decodeJWKSegment(key.X)
		if err != nil || len(xBytes) == 0 {
			return nil, false
		}
		yBytes, err := decodeJWKSegment(key.Y)
		if err != nil || len(yBytes) == 0 {
			return nil, false
		}
		size := (curve.Params().BitSize + 7) / 8
		if len(xBytes) > size || len(yBytes) > size {
			return nil, false
		}
		point := make([]byte, 1+2*size)
		point[0] = 4
		copy(point[1+size-len(xBytes):1+size], xBytes)
		copy(point[1+2*size-len(yBytes):], yBytes)
		pub, err := ecdsa.ParseUncompressedPublicKey(curve, point)
		if err != nil {
			return nil, false
		}
		return pub, true
	case "OKP":
		if key.Crv != "Ed25519" {
			return nil, false
		}
		xBytes, err := decodeJWKSegment(key.X)
		if err != nil || len(xBytes) != ed25519.PublicKeySize {
			return nil, false
		}
		return ed25519.PublicKey(xBytes), true
	default:
		return nil, false
	}
}

func oidcVerifyWithKey(key oidcJWK, alg string, hash crypto.Hash, signingInput, sig []byte) bool {
	pub, ok := oidcPublicKey(key)
	if !ok {
		return false
	}
	switch pub := pub.(type) {
	case *rsa.PublicKey:
		if !strings.HasPrefix(alg, "RS") && !strings.HasPrefix(alg, "PS") {
			return false
		}
		digest := hash.New()
		digest.Write(signingInput)
		sum := digest.Sum(nil)
		if strings.HasPrefix(alg, "RS") {
			return rsa.VerifyPKCS1v15(pub, hash, sum, sig) == nil
		}
		return rsa.VerifyPSS(pub, hash, sum, sig, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash, Hash: hash}) == nil
	case *ecdsa.PublicKey:
		expected := map[string]string{"ES256": "P-256", "ES384": "P-384", "ES512": "P-521"}[alg]
		if expected == "" || pub.Curve.Params().Name != expected {
			return false
		}
		size := (pub.Curve.Params().BitSize + 7) / 8
		if len(sig) != 2*size {
			return false
		}
		digest := hash.New()
		digest.Write(signingInput)
		r := new(big.Int).SetBytes(sig[:size])
		s := new(big.Int).SetBytes(sig[size:])
		return ecdsa.Verify(pub, digest.Sum(nil), r, s)
	case ed25519.PublicKey:
		return alg == "EdDSA" && ed25519.Verify(pub, signingInput, sig)
	default:
		return false
	}
}

func oidcVerifyWithKeys(keys []oidcJWK, alg, kid string, hash crypto.Hash, signingInput, sig []byte) bool {
	for _, key := range keys {
		if key.Use != "" && key.Use != "sig" {
			continue
		}
		if kid != "" && key.Kid != kid {
			continue
		}
		if key.Alg != "" && key.Alg != alg {
			continue
		}
		if oidcVerifyWithKey(key, alg, hash, signingInput, sig) {
			return true
		}
	}
	return false
}

// verifyIDToken checks the ID token signature against the provider JWKS. A
// failed verification triggers one JWKS refresh so key rotation is picked up
// without a restart.
func (c *oidcClient) verifyIDToken(ctx context.Context, disc *oidcDiscovery, raw string) (map[string]any, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return nil, errors.New("id token is not a jwt")
	}
	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, errors.New("id token header is not base64url")
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err = json.Unmarshal(headerBytes, &header); err != nil {
		return nil, errors.New("id token header is not json")
	}
	hash, ok := oidcJWTAlg(header.Alg)
	if !ok {
		return nil, fmt.Errorf("unsupported id token alg %q", header.Alg)
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, errors.New("id token signature is not base64url")
	}
	signingInput := []byte(parts[0] + "." + parts[1])
	keys, err := c.fetchJWKS(ctx, disc.JWKSURI, false)
	if err != nil {
		return nil, err
	}
	if !oidcVerifyWithKeys(keys, header.Alg, header.Kid, hash, signingInput, sig) {
		keys, err = c.fetchJWKS(ctx, disc.JWKSURI, true)
		if err != nil {
			return nil, err
		}
		if !oidcVerifyWithKeys(keys, header.Alg, header.Kid, hash, signingInput, sig) {
			return nil, errors.New("id token signature verification failed")
		}
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("id token payload is not base64url")
	}
	dec := json.NewDecoder(bytes.NewReader(payloadBytes))
	dec.UseNumber()
	var claims map[string]any
	if err := dec.Decode(&claims); err != nil {
		return nil, errors.New("id token payload is not json")
	}
	return claims, nil
}

func oidcNumericClaim(v any) (int64, bool) {
	switch n := v.(type) {
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i, true
		}
		if f, err := n.Float64(); err == nil {
			return int64(f), true
		}
	case float64:
		return int64(n), true
	case int64:
		return n, true
	}
	return 0, false
}

func oidcAudienceContains(aud any, clientID string) bool {
	switch v := aud.(type) {
	case string:
		return v == clientID
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && s == clientID {
				return true
			}
		}
	}
	return false
}

func validateOIDCClaims(cfg config.OIDCConfig, claims map[string]any, nonce string, now time.Time) error {
	iss, _ := claims["iss"].(string)
	if iss == "" || !sameOIDCIssuer(iss, cfg.Issuer) {
		return errors.New("id token issuer mismatch")
	}
	if !oidcAudienceContains(claims["aud"], cfg.ClientID) {
		return errors.New("id token audience mismatch")
	}
	exp, ok := oidcNumericClaim(claims["exp"])
	if !ok {
		return errors.New("id token has no expiration")
	}
	if now.Unix() >= exp+int64(oidcClockSkew/time.Second) {
		return errors.New("id token expired")
	}
	if nbf, ok := oidcNumericClaim(claims["nbf"]); ok && nbf > now.Add(oidcClockSkew).Unix() {
		return errors.New("id token not yet valid")
	}
	if iat, ok := oidcNumericClaim(claims["iat"]); ok && iat > now.Add(oidcClockSkew).Unix() {
		return errors.New("id token issued in the future")
	}
	gotNonce, _ := claims["nonce"].(string)
	if nonce == "" || subtle.ConstantTimeCompare([]byte(gotNonce), []byte(nonce)) != 1 {
		return errors.New("id token nonce mismatch")
	}
	if sub, _ := claims["sub"].(string); strings.TrimSpace(sub) == "" {
		return errors.New("id token has no subject")
	}
	return nil
}

func oidcClaimPath(claims map[string]any, path string) any {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	var cur any = claims
	for _, part := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur, ok = m[part]
		if !ok {
			return nil
		}
	}
	return cur
}

func oidcClaimString(v any) string {
	switch s := v.(type) {
	case string:
		return strings.TrimSpace(s)
	case json.Number:
		return s.String()
	}
	return ""
}

func oidcClaimValues(v any) []string {
	switch val := v.(type) {
	case string:
		if s := strings.TrimSpace(val); s != "" {
			return []string{s}
		}
	case []any:
		out := make([]string, 0, len(val))
		for _, item := range val {
			if s := oidcClaimString(item); s != "" {
				out = append(out, s)
			}
		}
		return out
	case json.Number:
		return []string{val.String()}
	}
	return nil
}

// oidcPrincipalName resolves the console principal from the username claim,
// falling back to email and then subject.
func oidcPrincipalName(cfg config.OIDCConfig, claims map[string]any) (string, bool) {
	candidates := []string{
		oidcClaimString(oidcClaimPath(claims, cfg.UsernameClaim)),
		oidcClaimString(claims["email"]),
		oidcClaimString(claims["sub"]),
	}
	for _, candidate := range candidates {
		if candidate != "" && validSessionName(candidate) {
			return candidate, true
		}
	}
	return "", false
}

// oidcPrincipalRole maps the configured role claim values to an RBAC role.
// The highest-ranked matching role wins; unmatched principals get the
// configured default role (viewer when unset).
func oidcPrincipalRole(cfg config.OIDCConfig, claims map[string]any) string {
	fallback := strings.ToLower(strings.TrimSpace(cfg.DefaultRole))
	if _, ok := rolePermissions[fallback]; !ok {
		fallback = "viewer"
	}
	values := oidcClaimValues(oidcClaimPath(claims, cfg.RoleClaim))
	if len(values) == 0 {
		return fallback
	}
	best := ""
	for role, mapped := range cfg.RoleMapping {
		role = strings.ToLower(strings.TrimSpace(role))
		if _, ok := rolePermissions[role]; !ok || roleRank(role) <= roleRank(best) {
			continue
		}
		for _, want := range mapped {
			matched := false
			for _, value := range values {
				if value == want {
					matched = true
					break
				}
			}
			if matched {
				best = role
				break
			}
		}
	}
	if best == "" {
		return fallback
	}
	return best
}

func (h *Handlers) handleOIDCLogin(w http.ResponseWriter, r *http.Request) {
	cfg := h.server.Config().API
	if !h.oidcEnabled(cfg) {
		http.NotFound(w, r)
		return
	}
	recordFailure := func() {
		h.audit.Record(AuditEntry{
			RequestID:  newRequestID(),
			Principal:  "unknown",
			Action:     "console:login",
			Resource:   oidcLoginPath,
			Result:     "unauthorized",
			RemoteAddr: r.RemoteAddr,
		})
	}
	disc, err := h.oidcProvider().discover(r.Context(), cfg.Auth.OIDC)
	if err != nil {
		slog.Warn("oidc discovery failed", "error", err)
		recordFailure()
		http.Error(w, "single sign-on provider unavailable", http.StatusBadGateway)
		return
	}
	state, err := oidcRandomToken(16)
	if err != nil {
		recordFailure()
		http.Error(w, "single sign-on unavailable", http.StatusInternalServerError)
		return
	}
	nonce, err := oidcRandomToken(16)
	if err != nil {
		recordFailure()
		http.Error(w, "single sign-on unavailable", http.StatusInternalServerError)
		return
	}
	verifier, err := oidcRandomToken(32)
	if err != nil {
		recordFailure()
		http.Error(w, "single sign-on unavailable", http.StatusInternalServerError)
		return
	}
	pending := oidcPendingState{
		State:    state,
		Nonce:    nonce,
		Verifier: verifier,
		Redirect: consoleLoginRedirect(r.URL.Query().Get("redirect")),
	}
	value, err := signOIDCState(h.auth.sessionSecretValue(), pending, time.Now())
	if err != nil {
		recordFailure()
		http.Error(w, "single sign-on unavailable", http.StatusInternalServerError)
		return
	}
	authURL, err := url.Parse(disc.AuthorizationEndpoint)
	if err != nil {
		recordFailure()
		http.Error(w, "single sign-on provider unavailable", http.StatusBadGateway)
		return
	}
	q := authURL.Query()
	q.Set("response_type", "code")
	q.Set("client_id", cfg.Auth.OIDC.ClientID)
	q.Set("redirect_uri", oidcRedirectURL(r, cfg.Auth.OIDC))
	q.Set("scope", strings.Join(oidcScopes(cfg.Auth.OIDC.Scopes), " "))
	q.Set("state", state)
	q.Set("nonce", nonce)
	q.Set("code_challenge", pkceChallenge(verifier))
	q.Set("code_challenge_method", "S256")
	authURL.RawQuery = q.Encode()
	http.SetCookie(w, oidcStateCookie(value, h.oidcSecure(cfg), int(oidcStateTTL/time.Second)))
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, authURL.String(), http.StatusFound)
}

func (h *Handlers) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	cfg := h.server.Config().API
	if !h.oidcEnabled(cfg) {
		http.NotFound(w, r)
		return
	}
	secure := h.oidcSecure(cfg)
	now := time.Now()
	fail := func(status int, message string) {
		h.audit.Record(AuditEntry{
			RequestID:  newRequestID(),
			Principal:  "unknown",
			Action:     "console:login",
			Resource:   oidcCallbackPath,
			Result:     "unauthorized",
			RemoteAddr: r.RemoteAddr,
		})
		http.SetCookie(w, oidcStateCookie("", secure, -1))
		writeOIDCFailure(w, status, message)
	}
	cookie, err := r.Cookie(oidcStateCookieName)
	if err != nil || cookie.Value == "" {
		fail(http.StatusBadRequest, "The sign-in request could not be verified. Please try again.")
		return
	}
	pending, ok := parseOIDCState(h.auth.sessionSecretValue(), cookie.Value, now)
	if !ok {
		fail(http.StatusBadRequest, "The sign-in request expired. Please try again.")
		return
	}
	query := r.URL.Query()
	if query.Get("error") != "" {
		fail(http.StatusBadRequest, "The identity provider rejected the sign-in request.")
		return
	}
	if subtle.ConstantTimeCompare([]byte(query.Get("state")), []byte(pending.State)) != 1 {
		fail(http.StatusBadRequest, "The sign-in state did not match. Please try again.")
		return
	}
	code := query.Get("code")
	if code == "" {
		fail(http.StatusBadRequest, "The identity provider did not return an authorization code.")
		return
	}
	disc, err := h.oidcProvider().discover(r.Context(), cfg.Auth.OIDC)
	if err != nil {
		slog.Warn("oidc discovery failed", "error", err)
		fail(http.StatusBadGateway, "The identity provider is unavailable.")
		return
	}
	token, err := h.oidcProvider().exchangeCode(r.Context(), cfg.Auth.OIDC, disc, code, pending.Verifier, oidcRedirectURL(r, cfg.Auth.OIDC))
	if err != nil {
		slog.Warn("oidc token exchange failed", "error", err)
		fail(http.StatusBadRequest, "The identity provider rejected the sign-in request.")
		return
	}
	claims, err := h.oidcProvider().verifyIDToken(r.Context(), disc, token.IDToken)
	if err != nil {
		slog.Warn("oidc id token verification failed", "error", err)
		fail(http.StatusBadRequest, "The identity token could not be verified.")
		return
	}
	if err := validateOIDCClaims(cfg.Auth.OIDC, claims, pending.Nonce, now); err != nil {
		slog.Warn("oidc id token claims rejected", "error", err)
		fail(http.StatusBadRequest, "The identity token could not be verified.")
		return
	}
	name, ok := oidcPrincipalName(cfg.Auth.OIDC, claims)
	if !ok {
		fail(http.StatusBadRequest, "The identity provider did not return a valid username.")
		return
	}
	role := oidcPrincipalRole(cfg.Auth.OIDC, claims)
	ttl := cfg.Auth.OIDC.SessionTTL
	if ttl <= 0 {
		ttl = oidcDefaultSessionTTL
	}
	session := generateSessionTokenV2(h.auth.sessionSecretValue(), name, role, ttl, true, now)
	http.SetCookie(w, &http.Cookie{ // #nosec G124 -- Secure follows the console's TLS policy, including explicitly configured HTTP listeners.
		Name:     "lf_session",
		Value:    session,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(ttl / time.Second),
	})
	http.SetCookie(w, oidcStateCookie("", secure, -1))
	h.audit.Record(AuditEntry{
		RequestID:  newRequestID(),
		Principal:  name,
		Role:       role,
		Action:     "console:login",
		Resource:   oidcCallbackPath,
		Result:     "success",
		RemoteAddr: r.RemoteAddr,
	})
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, consoleLoginRedirect(pending.Redirect), http.StatusSeeOther)
}

func writeOIDCFailure(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(renderOIDCFailure(message))
}

func renderOIDCFailure(message string) []byte {
	block := []byte(`<div class="error">` + html.EscapeString(message) + `</div>`)
	return bytes.Replace(oidcFailHTML, []byte("<!--LF_ERROR-->"), block, 1)
}

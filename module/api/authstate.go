package api

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/im-pingo/liveforge/config"
)

const (
	authStateVersion    = 1
	authStateMaxBytes   = 4 << 20
	defaultAPIKeyMax    = 100
	defaultRecoveryCode = 8
	apiKeyTokenPrefix   = "lfk_"
	apiKeyIDBytes       = 8
	apiKeySecretBytes   = 32
	usagePersistPeriod  = time.Minute
)

var (
	errAuthDisabled   = errors.New("auth state storage is not configured")
	errAPIKeyNotFound = errors.New("api key not found")
	errAPIKeyRevoked  = errors.New("api key already revoked")
	errAPIKeyLimit    = errors.New("api key limit reached")
	errMFANotEnrolled = errors.New("mfa is not enrolled")
	errMFAEnrolled    = errors.New("mfa is already enrolled")
	errMFAPending     = errors.New("mfa enrollment has not started")
	errMFAInvalidCode = errors.New("invalid verification code")
)

// apiKeySpec is the caller-supplied definition of a new management API key.
type apiKeySpec struct {
	Name      string
	Role      string
	Scopes    []string
	Tenant    string
	ExpiresAt *time.Time
}

// apiKeyRecord is the persisted form of a management API key. Only the SHA-256
// hash of the secret is stored.
type apiKeyRecord struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Hash       string     `json:"hash"`
	Role       string     `json:"role"`
	Scopes     []string   `json:"scopes,omitempty"`
	Tenant     string     `json:"tenant,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	CreatedBy  string     `json:"created_by,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

func (r apiKeyRecord) active(now time.Time) bool {
	if r.RevokedAt != nil {
		return false
	}
	return r.ExpiresAt == nil || now.Before(*r.ExpiresAt)
}

// apiKeyView is the management representation of a key; the hash is omitted.
type apiKeyView struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	TokenPrefix string     `json:"token_prefix"`
	Role        string     `json:"role"`
	Scopes      []string   `json:"scopes,omitempty"`
	Tenant      string     `json:"tenant,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	CreatedBy   string     `json:"created_by,omitempty"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`
	LastUsedAt  *time.Time `json:"last_used_at,omitempty"`
	Active      bool       `json:"active"`
}

func (r apiKeyRecord) view(now time.Time) apiKeyView {
	return apiKeyView{
		ID:          r.ID,
		Name:        r.Name,
		TokenPrefix: apiKeyTokenPrefix + r.ID,
		Role:        r.Role,
		Scopes:      append([]string(nil), r.Scopes...),
		Tenant:      r.Tenant,
		CreatedAt:   r.CreatedAt,
		CreatedBy:   r.CreatedBy,
		ExpiresAt:   r.ExpiresAt,
		RevokedAt:   r.RevokedAt,
		LastUsedAt:  r.LastUsedAt,
		Active:      r.active(now),
	}
}

// mfaRecord is the persisted TOTP enrollment for the console principal.
type mfaRecord struct {
	Enabled        bool       `json:"enabled"`
	Secret         string     `json:"secret,omitempty"`
	LastStep       int64      `json:"last_step,omitempty"`
	RecoveryHashes []string   `json:"recovery_hashes,omitempty"`
	PendingSecret  string     `json:"pending_secret,omitempty"`
	ActivatedAt    *time.Time `json:"activated_at,omitempty"`
}

// authStateFile is the on-disk schema of the auth state document.
type authStateFile struct {
	Version       int            `json:"version"`
	SessionSecret string         `json:"session_secret"`
	APIKeys       []apiKeyRecord `json:"api_keys,omitempty"`
	MFA           mfaRecord      `json:"mfa,omitempty"`
}

// authState holds self-service API keys, MFA enrollment, and the console
// session signing secret. All mutations are persisted atomically to the
// configured state_path with mode 0600; without a path the state is memory-only
// and key or MFA mutations are refused.
type authState struct {
	mu            sync.Mutex
	path          string
	sessionSecret []byte
	keys          []apiKeyRecord
	mfa           mfaRecord
	lastUsageSave time.Time
}

// openAuthState loads or creates the auth state file.
func openAuthState(cfg config.APIAuthConfig) (*authState, error) {
	state := &authState{}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return nil, fmt.Errorf("generate session secret: %w", err)
	}
	state.sessionSecret = secret[:]
	if strings.TrimSpace(cfg.StatePath) == "" {
		return state, nil
	}
	if err := auditPersistenceSupported(); err != nil {
		return nil, fmt.Errorf("api.auth.state_path: %w", err)
	}
	path, err := config.ResolveUserPath(cfg.StatePath)
	if err != nil {
		return nil, fmt.Errorf("api.auth.state_path: %w", err)
	}
	state.path = path
	if err = os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create auth state directory: %w", err)
	}
	data, exists, err := readAuthStateFile(path)
	if err != nil {
		return nil, err
	}
	if exists {
		var file authStateFile
		if err := json.Unmarshal(data, &file); err != nil {
			return nil, fmt.Errorf("parse auth state %s: %w", path, err)
		}
		if file.Version != authStateVersion {
			return nil, fmt.Errorf("auth state %s has unsupported version %d", path, file.Version)
		}
		if file.SessionSecret != "" {
			decoded, decodeErr := hex.DecodeString(file.SessionSecret)
			if decodeErr != nil || len(decoded) != 32 {
				return nil, fmt.Errorf("auth state %s has an invalid session_secret", path)
			}
			state.sessionSecret = decoded
		}
		state.keys = file.APIKeys
		state.mfa = file.MFA
		if err := state.validateLocked(); err != nil {
			return nil, fmt.Errorf("auth state %s: %w", path, err)
		}
	}
	// Persist immediately so the generated session secret stays stable across
	// restarts even before the first key or MFA mutation.
	if err := state.saveLocked(); err != nil {
		return nil, err
	}
	return state, nil
}

func (a *authState) enabled() bool { return a != nil && a.path != "" }

func (a *authState) sessionSecretValue() []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]byte(nil), a.sessionSecret...)
}

func (a *authState) validateLocked() error {
	seen := make(map[string]struct{}, len(a.keys))
	for i := range a.keys {
		key := a.keys[i]
		if !validAPIKeyID(key.ID) {
			return fmt.Errorf("api key %d has an invalid id", i)
		}
		if _, exists := seen[key.ID]; exists {
			return fmt.Errorf("duplicate api key id")
		}
		seen[key.ID] = struct{}{}
		if len(key.Hash) != 64 {
			return fmt.Errorf("api key %d has an invalid hash", i)
		}
		if _, ok := rolePermissions[strings.ToLower(key.Role)]; !ok {
			return fmt.Errorf("api key %d has an invalid role", i)
		}
		if len(key.Tenant) > 64 {
			return fmt.Errorf("api key %d has an invalid tenant", i)
		}
	}
	if a.mfa.Enabled {
		if _, err := decodeTOTPSecret(a.mfa.Secret); err != nil {
			return fmt.Errorf("mfa secret: %w", err)
		}
	}
	if a.mfa.PendingSecret != "" {
		if _, err := decodeTOTPSecret(a.mfa.PendingSecret); err != nil {
			return fmt.Errorf("mfa pending secret: %w", err)
		}
	}
	for _, hash := range a.mfa.RecoveryHashes {
		if len(hash) != 64 {
			return fmt.Errorf("mfa recovery code hash is invalid")
		}
	}
	return nil
}

func (a *authState) saveLocked() error {
	if a.path == "" {
		return nil
	}
	document := authStateFile{
		Version:       authStateVersion,
		SessionSecret: hex.EncodeToString(a.sessionSecret),
		APIKeys:       a.keys,
		MFA:           a.mfa,
	}
	data, err := json.MarshalIndent(document, "", "  ") // #nosec G117 -- the state file persists the session signing secret across restarts.
	if err != nil {
		return fmt.Errorf("encode auth state: %w", err)
	}
	data = append(data, '\n')
	if err := writeAuthStateFile(a.path, data); err != nil {
		return fmt.Errorf("write auth state %s: %w", a.path, err)
	}
	return nil
}

func readAuthStateFile(path string) ([]byte, bool, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, false, fmt.Errorf("open auth state directory: %w", err)
	}
	defer root.Close()
	file, err := root.OpenFile(filepath.Base(path), os.O_RDONLY|auditOpenFlags(), 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("open auth state %s: %w", path, err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, false, fmt.Errorf("stat auth state %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, false, fmt.Errorf("auth state %s must be a regular file", path)
	}
	if info.Mode().Perm() != 0o600 {
		return nil, false, fmt.Errorf("auth state %s must have mode 0600", path)
	}
	data, err := io.ReadAll(io.LimitReader(file, authStateMaxBytes+1))
	if err != nil {
		return nil, false, fmt.Errorf("read auth state %s: %w", path, err)
	}
	if len(data) > authStateMaxBytes {
		return nil, false, fmt.Errorf("auth state %s exceeds %d bytes", path, authStateMaxBytes)
	}
	return data, true, nil
}

func writeAuthStateFile(path string, data []byte) error {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close()
	var nonce [8]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return err
	}
	tmp := ".auth-state-" + hex.EncodeToString(nonce[:]) + ".tmp"
	file, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = root.Remove(tmp)
		}
	}()
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := root.Rename(tmp, filepath.Base(path)); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func validAPIKeyID(id string) bool {
	if len(id) != apiKeyIDBytes*2 {
		return false
	}
	for _, r := range id {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func hashAPIKeySecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func parseAPIKeyToken(token string) (string, string, bool) {
	parts := strings.SplitN(strings.TrimSpace(token), "_", 3)
	if len(parts) != 3 || parts[0] != "lfk" || !validAPIKeyID(parts[1]) {
		return "", "", false
	}
	secret := parts[2]
	if len(secret) < 16 || len(secret) > 128 {
		return "", "", false
	}
	return parts[1], secret, true
}

func generateAPIKeyToken() (id, secret string, err error) {
	var idBytes [apiKeyIDBytes]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return "", "", fmt.Errorf("generate api key id: %w", err)
	}
	var secretBytes [apiKeySecretBytes]byte
	if _, err := rand.Read(secretBytes[:]); err != nil {
		return "", "", fmt.Errorf("generate api key secret: %w", err)
	}
	return hex.EncodeToString(idBytes[:]), base64.RawURLEncoding.EncodeToString(secretBytes[:]), nil
}

func normalizeAPIKeySpec(spec apiKeySpec) (apiKeySpec, error) {
	spec.Name = strings.TrimSpace(spec.Name)
	if spec.Name == "" {
		spec.Name = "api-key"
	}
	if len(spec.Name) > 64 {
		return spec, fmt.Errorf("api key name must be at most 64 bytes")
	}
	spec.Role = strings.ToLower(strings.TrimSpace(spec.Role))
	if _, ok := rolePermissions[spec.Role]; !ok {
		return spec, fmt.Errorf("api key role must be viewer, operator, or admin")
	}
	spec.Tenant = strings.TrimSpace(spec.Tenant)
	if len(spec.Tenant) > 64 {
		return spec, fmt.Errorf("api key tenant must be at most 64 bytes")
	}
	seen := make(map[string]struct{}, len(spec.Scopes))
	scopes := make([]string, 0, len(spec.Scopes))
	for _, raw := range spec.Scopes {
		scope := strings.TrimSpace(raw)
		if scope == "" {
			continue
		}
		if len(scope) > 64 {
			return spec, fmt.Errorf("api key scope %q is too long", scope)
		}
		if !validScopePattern(scope) {
			return spec, fmt.Errorf("api key scope %q must be resource:action or resource:*", scope)
		}
		if _, exists := seen[scope]; exists {
			continue
		}
		seen[scope] = struct{}{}
		scopes = append(scopes, scope)
	}
	spec.Scopes = scopes
	return spec, nil
}

func (a *authState) createAPIKey(spec apiKeySpec, createdBy string, maxKeys int, now time.Time) (string, apiKeyView, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.path == "" {
		return "", apiKeyView{}, errAuthDisabled
	}
	spec, err := normalizeAPIKeySpec(spec)
	if err != nil {
		return "", apiKeyView{}, err
	}
	if maxKeys <= 0 {
		maxKeys = defaultAPIKeyMax
	}
	active := 0
	for _, key := range a.keys {
		if key.active(now) {
			active++
		}
	}
	if active >= maxKeys {
		return "", apiKeyView{}, fmt.Errorf("%w: %d active keys", errAPIKeyLimit, maxKeys)
	}
	id, secret, err := generateAPIKeyToken()
	if err != nil {
		return "", apiKeyView{}, err
	}
	record := apiKeyRecord{
		ID:        id,
		Name:      spec.Name,
		Hash:      hashAPIKeySecret(secret),
		Role:      spec.Role,
		Scopes:    spec.Scopes,
		Tenant:    spec.Tenant,
		CreatedAt: now.UTC(),
		CreatedBy: strings.TrimSpace(createdBy),
		ExpiresAt: spec.ExpiresAt,
	}
	a.keys = append(a.keys, record)
	if err := a.saveLocked(); err != nil {
		a.keys = a.keys[:len(a.keys)-1]
		return "", apiKeyView{}, err
	}
	return apiKeyTokenPrefix + id + "_" + secret, record.view(now), nil
}

func (a *authState) verifyAPIKey(token string, now time.Time) (apiKeyRecord, bool) {
	id, secret, ok := parseAPIKeyToken(token)
	if !ok {
		return apiKeyRecord{}, false
	}
	hash := hashAPIKeySecret(secret)
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range a.keys {
		key := &a.keys[i]
		if key.ID != id || !key.active(now) {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(hash), []byte(key.Hash)) != 1 {
			return apiKeyRecord{}, false
		}
		key.LastUsedAt = &now
		if a.path != "" && now.Sub(a.lastUsageSave) >= usagePersistPeriod {
			if err := a.saveLocked(); err == nil {
				a.lastUsageSave = now
			}
		}
		return *key, true
	}
	return apiKeyRecord{}, false
}

// apiKey returns the stored record for id, including revoked and expired keys.
func (a *authState) apiKey(id string) (apiKeyRecord, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, key := range a.keys {
		if key.ID == id {
			return key, true
		}
	}
	return apiKeyRecord{}, false
}

func (a *authState) revokeAPIKey(id string, now time.Time) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.path == "" {
		return errAuthDisabled
	}
	for i := range a.keys {
		key := &a.keys[i]
		if key.ID != id {
			continue
		}
		if key.RevokedAt != nil {
			return errAPIKeyRevoked
		}
		revoked := now.UTC()
		key.RevokedAt = &revoked
		if err := a.saveLocked(); err != nil {
			key.RevokedAt = nil
			return err
		}
		return nil
	}
	return errAPIKeyNotFound
}

func (a *authState) listAPIKeys(now time.Time) []apiKeyView {
	a.mu.Lock()
	defer a.mu.Unlock()
	views := make([]apiKeyView, 0, len(a.keys))
	for _, key := range a.keys {
		views = append(views, key.view(now))
	}
	return views
}

func (a *authState) mfaStatus() (bool, time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.mfa.Enabled || a.mfa.ActivatedAt == nil {
		return a.mfa.Enabled, time.Time{}
	}
	return true, *a.mfa.ActivatedAt
}

// mfaSummary reports the enrollment, pending activation, and remaining
// recovery-code counts for status endpoints.
func (a *authState) mfaSummary() (enrolled bool, activatedAt time.Time, pending bool, recoveryRemaining int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.mfa.Enabled && a.mfa.ActivatedAt != nil {
		activatedAt = *a.mfa.ActivatedAt
	}
	return a.mfa.Enabled, activatedAt, a.mfa.PendingSecret != "", len(a.mfa.RecoveryHashes)
}

func (a *authState) beginMFAEnrollment(issuer, account string) (string, string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.path == "" {
		return "", "", errAuthDisabled
	}
	if a.mfa.Enabled {
		return "", "", errMFAEnrolled
	}
	secret, err := generateTOTPSecret()
	if err != nil {
		return "", "", err
	}
	a.mfa.PendingSecret = secret
	if err := a.saveLocked(); err != nil {
		a.mfa.PendingSecret = ""
		return "", "", err
	}
	label := strings.TrimSpace(issuer)
	if account = strings.TrimSpace(account); account != "" {
		label += ":" + account
	}
	uri := "otpauth://totp/" + url.PathEscape(label) +
		"?secret=" + url.QueryEscape(secret) +
		"&issuer=" + url.QueryEscape(strings.TrimSpace(issuer)) +
		"&algorithm=SHA1&digits=6&period=30"
	return secret, uri, nil
}

// activateMFAAndReturnCodes verifies the pending enrollment secret with code
// and returns freshly generated single-use recovery codes. The activation code
// cannot be replayed at login.
func (a *authState) activateMFAAndReturnCodes(code string, count int, now time.Time) ([]string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.path == "" {
		return nil, errAuthDisabled
	}
	if a.mfa.Enabled {
		return nil, errMFAEnrolled
	}
	if a.mfa.PendingSecret == "" {
		return nil, errMFAPending
	}
	step, ok := validateTOTPCode(a.mfa.PendingSecret, code, now, 0)
	if !ok {
		return nil, errMFAInvalidCode
	}
	if count <= 0 {
		count = defaultRecoveryCode
	}
	codes, err := generateRecoveryCodes(count)
	if err != nil {
		return nil, err
	}
	hashes := make([]string, 0, len(codes))
	for _, recovery := range codes {
		hashes = append(hashes, hashRecoveryCode(recovery))
	}
	activated := now.UTC()
	previous := a.mfa
	a.mfa = mfaRecord{
		Enabled:        true,
		Secret:         previous.PendingSecret,
		LastStep:       step,
		RecoveryHashes: hashes,
		ActivatedAt:    &activated,
	}
	if err := a.saveLocked(); err != nil {
		a.mfa = previous
		return nil, err
	}
	return codes, nil
}

func (a *authState) activateMFA(code string, count int, now time.Time) error {
	_, err := a.activateMFAAndReturnCodes(code, count, now)
	return err
}

// verifyMFACode accepts a TOTP code or a single-use recovery code. TOTP steps
// are tracked so a code cannot be replayed.
func (a *authState) verifyMFACode(code string, now time.Time) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.mfa.Enabled {
		return errMFANotEnrolled
	}
	if step, ok := validateTOTPCode(a.mfa.Secret, code, now, a.mfa.LastStep); ok {
		previous := a.mfa.LastStep
		a.mfa.LastStep = step
		if err := a.saveLocked(); err != nil {
			a.mfa.LastStep = previous
			return err
		}
		return nil
	}
	hash := hashRecoveryCode(code)
	for i, stored := range a.mfa.RecoveryHashes {
		if subtle.ConstantTimeCompare([]byte(hash), []byte(stored)) != 1 {
			continue
		}
		hashes := append([]string(nil), a.mfa.RecoveryHashes[:i]...)
		hashes = append(hashes, a.mfa.RecoveryHashes[i+1:]...)
		previous := a.mfa.RecoveryHashes
		a.mfa.RecoveryHashes = hashes
		if err := a.saveLocked(); err != nil {
			a.mfa.RecoveryHashes = previous
			return err
		}
		return nil
	}
	return errMFAInvalidCode
}

func (a *authState) disableMFA(code string, now time.Time) error {
	if err := a.verifyMFACode(code, now); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	previous := a.mfa
	a.mfa = mfaRecord{}
	if err := a.saveLocked(); err != nil {
		a.mfa = previous
		return err
	}
	return nil
}

// sessionInfo is the verified payload of a console session cookie.
type sessionInfo struct {
	Name   string
	Role   string
	MFA    bool
	Expiry time.Time
}

// generateSessionTokenV2 signs a console session carrying the SSO identity and
// the MFA-satisfied flag.
func generateSessionTokenV2(key []byte, name, role string, ttl time.Duration, mfa bool, now time.Time) string {
	flag := "0"
	if mfa {
		flag = "1"
	}
	expiry := now.Add(ttl).Unix()
	payload := "v2." + strconv.FormatInt(expiry, 10) + "." + flag + "." + role + "." +
		base64.RawURLEncoding.EncodeToString([]byte(name))
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(payload))
	return payload + "." + hex.EncodeToString(mac.Sum(nil))
}

func parseSessionTokenV2(key []byte, token string, now time.Time) (sessionInfo, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 6 || parts[0] != "v2" {
		return sessionInfo{}, false
	}
	payload := strings.Join(parts[:5], ".")
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(payload))
	if !hmac.Equal([]byte(parts[5]), []byte(hex.EncodeToString(mac.Sum(nil)))) {
		return sessionInfo{}, false
	}
	expiry, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || now.Unix() >= expiry {
		return sessionInfo{}, false
	}
	if parts[2] != "0" && parts[2] != "1" {
		return sessionInfo{}, false
	}
	role := parts[3]
	if _, ok := rolePermissions[role]; !ok {
		return sessionInfo{}, false
	}
	nameBytes, err := base64.RawURLEncoding.DecodeString(parts[4])
	if err != nil {
		return sessionInfo{}, false
	}
	name := string(nameBytes)
	if !validSessionName(name) {
		return sessionInfo{}, false
	}
	return sessionInfo{
		Name:   name,
		Role:   role,
		MFA:    parts[2] == "1",
		Expiry: time.Unix(expiry, 0),
	}, true
}

func validSessionName(name string) bool {
	if name == "" || len(name) > 128 || strings.TrimSpace(name) != name {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

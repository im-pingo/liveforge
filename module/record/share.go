package record

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/im-pingo/liveforge/config"
)

const (
	// shareRegistryName is the local JSON file that persists replay share
	// links under the recording root. Files with this prefix are record module
	// bookkeeping and are never listed as recordings.
	shareRegistryName    = ".liveforge-shares.json"
	shareRegistryVersion = 1
	shareRetention       = 30 * 24 * time.Hour
	shareIDBytes         = 16
	shareIDMaxLen        = 64
)

var (
	ErrShareDisabled     = errors.New("replay sharing is disabled")
	ErrInvalidShareTTL   = errors.New("invalid replay share ttl")
	ErrShareNotFound     = errors.New("replay share not found")
	ErrShareTokenInvalid = errors.New("replay share link is invalid")
	ErrShareExpired      = errors.New("replay share link has expired")
	ErrShareRevoked      = errors.New("replay share link has been revoked")
)

// ShareState is the externally visible lifecycle state of a replay share.
type ShareState string

const (
	ShareActive  ShareState = "active"
	ShareExpired ShareState = "expired"
	ShareRevoked ShareState = "revoked"
)

// ReplaySharePolicy is the effective share link policy derived from
// record.share configuration. Zero TTL values fall back to the documented
// defaults so the API can report the bounds it enforces.
type ReplaySharePolicy struct {
	Enabled    bool
	DefaultTTL time.Duration
	MaxTTL     time.Duration
}

// ReplayShare is the management representation of one replay share link.
// Token is populated when replay sharing has a signing secret configured.
type ReplayShare struct {
	ID          string     `json:"id"`
	RecordingID string     `json:"recording_id"`
	Token       string     `json:"token,omitempty"`
	State       ShareState `json:"state"`
	CreatedAt   time.Time  `json:"created_at"`
	ExpiresAt   time.Time  `json:"expires_at"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`
	CreatedBy   string     `json:"created_by,omitempty"`
}

// ShareLink is the persisted share registry entry. The public token is
// derived from the entry ID and an HMAC over the link identity, so rotating
// record.share.secret invalidates every previously issued link.
type ShareLink struct {
	ID          string     `json:"id"`
	RecordingID string     `json:"recording_id"`
	CreatedAt   time.Time  `json:"created_at"`
	ExpiresAt   time.Time  `json:"expires_at"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`
	CreatedBy   string     `json:"created_by,omitempty"`
}

// ReplayShareProvider exposes replay library share links without coupling the
// API layer to the record module's storage.
type ReplayShareProvider interface {
	ReplaySharePolicy() ReplaySharePolicy
	ShareReplay(ctx context.Context, recordingID string, ttl time.Duration, createdBy string) (ReplayShare, error)
	ListReplayShares(ctx context.Context) ([]ReplayShare, error)
	RevokeReplayShare(ctx context.Context, id string) (ReplayShare, error)
	ResolveReplayShare(token string) (ReplayShare, error)
}

type shareRegistryFile struct {
	Version int         `json:"version"`
	Links   []ShareLink `json:"links"`
}

// ShareStore is the process-local registry of replay share links backed by a
// JSON file. All mutations persist the complete registry atomically before
// they become visible in memory.
type ShareStore struct {
	path  string
	mu    sync.Mutex
	links map[string]ShareLink
	now   func() time.Time
}

// NewShareStore loads the share registry at path. A missing or unreadable
// registry starts empty so a damaged bookkeeping file never blocks recording
// startup; expired and revoked entries past the retention window are dropped.
func NewShareStore(path string) *ShareStore {
	store := &ShareStore{path: path, links: make(map[string]ShareLink), now: time.Now}
	store.load()
	return store
}

func (s *ShareStore) load() {
	data, err := os.ReadFile(s.path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("failed to read replay share registry", "module", "record", "path", s.path, "error", err)
		}
		return
	}
	var file shareRegistryFile
	if err := json.Unmarshal(data, &file); err != nil {
		slog.Warn("failed to parse replay share registry", "module", "record", "path", s.path, "error", err)
		return
	}
	now := s.now().UTC()
	links := make(map[string]ShareLink, len(file.Links))
	for _, link := range file.Links {
		if !validShareID(link.ID) || link.RecordingID == "" || link.ExpiresAt.IsZero() {
			continue
		}
		if shareRetired(link, now) {
			continue
		}
		links[link.ID] = link
	}
	s.links = links
}

func shareRetired(link ShareLink, now time.Time) bool {
	terminal := link.ExpiresAt
	if link.RevokedAt != nil {
		terminal = *link.RevokedAt
	}
	return terminal.Add(shareRetention).Before(now)
}

func (s *ShareStore) get(id string) (ShareLink, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	link, ok := s.links[id]
	return link, ok
}

func (s *ShareStore) list() []ShareLink {
	s.mu.Lock()
	defer s.mu.Unlock()
	links := make([]ShareLink, 0, len(s.links))
	for _, link := range s.links {
		links = append(links, link)
	}
	sort.Slice(links, func(i, j int) bool {
		if links[i].CreatedAt.Equal(links[j].CreatedAt) {
			return links[i].ID < links[j].ID
		}
		return links[i].CreatedAt.After(links[j].CreatedAt)
	})
	return links
}

func (s *ShareStore) add(link ShareLink) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.links[link.ID]; exists {
		return fmt.Errorf("replay share id collision")
	}
	now := s.now().UTC()
	next := make(map[string]ShareLink, len(s.links)+1)
	for id, existing := range s.links {
		if shareRetired(existing, now) {
			continue
		}
		next[id] = existing
	}
	next[link.ID] = link
	if err := s.persist(next); err != nil {
		return err
	}
	s.links = next
	return nil
}

func (s *ShareStore) revoke(id string, now time.Time) (ShareLink, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	link, ok := s.links[id]
	if !ok {
		return ShareLink{}, ErrShareNotFound
	}
	if link.RevokedAt != nil {
		return link, nil
	}
	revokedAt := now.UTC()
	link.RevokedAt = &revokedAt
	next := make(map[string]ShareLink, len(s.links))
	for existingID, existing := range s.links {
		next[existingID] = existing
	}
	next[id] = link
	if err := s.persist(next); err != nil {
		return ShareLink{}, err
	}
	s.links = next
	return link, nil
}

func (s *ShareStore) removeRecording(recordingID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := make(map[string]ShareLink, len(s.links))
	changed := false
	for id, link := range s.links {
		if link.RecordingID == recordingID {
			changed = true
			continue
		}
		next[id] = link
	}
	if !changed {
		return nil
	}
	if err := s.persist(next); err != nil {
		return err
	}
	s.links = next
	return nil
}

func (s *ShareStore) persist(links map[string]ShareLink) error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create replay share registry directory: %w", err)
	}
	file := shareRegistryFile{Version: shareRegistryVersion, Links: make([]ShareLink, 0, len(links))}
	for _, link := range links {
		file.Links = append(file.Links, link)
	}
	sort.Slice(file.Links, func(i, j int) bool { return file.Links[i].ID < file.Links[j].ID })
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return fmt.Errorf("encode replay share registry: %w", err)
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(dir, shareRegistryName+".tmp-*")
	if err != nil {
		return fmt.Errorf("write replay share registry: %w", err)
	}
	tmpName := tmp.Name()
	discard := func(cause error) error {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return cause
	}
	if err := tmp.Chmod(0o600); err != nil {
		return discard(fmt.Errorf("write replay share registry: %w", err))
	}
	if _, err := tmp.Write(data); err != nil {
		return discard(fmt.Errorf("write replay share registry: %w", err))
	}
	if err := tmp.Sync(); err != nil {
		return discard(fmt.Errorf("write replay share registry: %w", err))
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("write replay share registry: %w", err)
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("write replay share registry: %w", err)
	}
	return nil
}

// isInternalRecordPath reports whether a storage-relative path belongs to
// record module bookkeeping (the replay share registry or S3 staging
// leftovers) rather than a recording artifact.
func isInternalRecordPath(rel string) bool {
	rel = strings.TrimPrefix(filepath.ToSlash(rel), "./")
	if strings.HasPrefix(rel, s3RecordStagingDir+"/") {
		return true
	}
	return strings.HasPrefix(path.Base(rel), shareRegistryName)
}

func validShareID(id string) bool {
	if len(id) == 0 || len(id) > shareIDMaxLen {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

func newShareID() (string, error) {
	buf := make([]byte, shareIDBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate replay share id: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func shareSignature(secret, id, recordingID string, expiresAt time.Time) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(id))
	mac.Write([]byte{':'})
	mac.Write([]byte(recordingID))
	mac.Write([]byte{':'})
	mac.Write([]byte(strconv.FormatInt(expiresAt.Unix(), 10)))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func shareToken(secret string, link ShareLink) string {
	return link.ID + "." + shareSignature(secret, link.ID, link.RecordingID, link.ExpiresAt)
}

func parseShareToken(token string) (string, string, bool) {
	token = strings.TrimSpace(token)
	if len(token) == 0 || len(token) > shareIDMaxLen+1+64 {
		return "", "", false
	}
	id, signature, found := strings.Cut(token, ".")
	if !found || !validShareID(id) || signature == "" || strings.Contains(signature, ".") {
		return "", "", false
	}
	return id, signature, true
}

func shareState(link ShareLink, now time.Time) ShareState {
	switch {
	case link.RevokedAt != nil:
		return ShareRevoked
	case !now.Before(link.ExpiresAt):
		return ShareExpired
	default:
		return ShareActive
	}
}

func shareView(link ShareLink, secret string, now time.Time) ReplayShare {
	view := ReplayShare{
		ID:          link.ID,
		RecordingID: link.RecordingID,
		State:       shareState(link, now),
		CreatedAt:   link.CreatedAt,
		ExpiresAt:   link.ExpiresAt,
		RevokedAt:   link.RevokedAt,
		CreatedBy:   link.CreatedBy,
	}
	if secret != "" {
		view.Token = shareToken(secret, link)
	}
	return view
}

func effectiveReplaySharePolicy(cfg config.RecordShareConfig) ReplaySharePolicy {
	policy := ReplaySharePolicy{
		Enabled:    cfg.Enabled && strings.TrimSpace(cfg.Secret) != "",
		DefaultTTL: cfg.DefaultTTL,
		MaxTTL:     cfg.MaxTTL,
	}
	if policy.DefaultTTL <= 0 {
		policy.DefaultTTL = config.DefaultRecordShareTTL
	}
	if policy.MaxTTL <= 0 {
		policy.MaxTTL = config.DefaultRecordShareMaxTTL
	}
	if policy.DefaultTTL > policy.MaxTTL {
		policy.DefaultTTL = policy.MaxTTL
	}
	return policy
}

// ReplaySharePolicy returns the active share link policy.
func (m *Module) ReplaySharePolicy() ReplaySharePolicy {
	return effectiveReplaySharePolicy(m.Policy().Share)
}

func (m *Module) shareSecret() string {
	return strings.TrimSpace(m.Policy().Share.Secret)
}

// ShareReplay mints a signed, expiring share link for a completed recording.
func (m *Module) ShareReplay(ctx context.Context, recordingID string, ttl time.Duration, createdBy string) (ReplayShare, error) {
	if err := ctx.Err(); err != nil {
		return ReplayShare{}, err
	}
	policy := m.ReplaySharePolicy()
	if !policy.Enabled {
		return ReplayShare{}, ErrShareDisabled
	}
	if ttl == 0 {
		ttl = policy.DefaultTTL
	}
	if ttl < config.MinRecordShareTTL || ttl > policy.MaxTTL {
		return ReplayShare{}, fmt.Errorf("%w: ttl_seconds must be between %d and %d", ErrInvalidShareTTL, int(config.MinRecordShareTTL.Seconds()), int(policy.MaxTTL.Seconds()))
	}
	if m.shares == nil {
		return ReplayShare{}, ErrShareDisabled
	}
	info, err := m.Recording(ctx, recordingID)
	if err != nil {
		return ReplayShare{}, err
	}
	if info.State != RecordingCompleted {
		return ReplayShare{}, ErrRecordingNotReady
	}
	id, err := newShareID()
	if err != nil {
		return ReplayShare{}, err
	}
	now := time.Now().UTC()
	link := ShareLink{
		ID:          id,
		RecordingID: info.ID,
		CreatedAt:   now,
		ExpiresAt:   now.Add(ttl),
		CreatedBy:   strings.TrimSpace(createdBy),
	}
	if err := m.shares.add(link); err != nil {
		return ReplayShare{}, err
	}
	return shareView(link, m.shareSecret(), now), nil
}

// ListReplayShares returns every retained share link, newest first.
func (m *Module) ListReplayShares(ctx context.Context) ([]ReplayShare, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.shares == nil {
		return []ReplayShare{}, nil
	}
	secret := m.shareSecret()
	now := time.Now().UTC()
	links := m.shares.list()
	views := make([]ReplayShare, 0, len(links))
	for _, link := range links {
		views = append(views, shareView(link, secret, now))
	}
	return views, nil
}

// RevokeReplayShare permanently disables a share link. Revocation remains
// available while sharing is disabled so outstanding links can be withdrawn.
func (m *Module) RevokeReplayShare(ctx context.Context, id string) (ReplayShare, error) {
	if err := ctx.Err(); err != nil {
		return ReplayShare{}, err
	}
	id = strings.TrimSpace(id)
	if !validShareID(id) || m.shares == nil {
		return ReplayShare{}, ErrShareNotFound
	}
	now := time.Now().UTC()
	link, err := m.shares.revoke(id, now)
	if err != nil {
		return ReplayShare{}, err
	}
	return shareView(link, m.shareSecret(), now), nil
}

// ResolveReplayShare validates a public share token and returns its link.
func (m *Module) ResolveReplayShare(token string) (ReplayShare, error) {
	policy := m.ReplaySharePolicy()
	if !policy.Enabled || m.shares == nil {
		return ReplayShare{}, ErrShareDisabled
	}
	id, signature, ok := parseShareToken(token)
	if !ok {
		return ReplayShare{}, ErrShareTokenInvalid
	}
	link, found := m.shares.get(id)
	if !found {
		return ReplayShare{}, ErrShareTokenInvalid
	}
	secret := m.shareSecret()
	expected := shareSignature(secret, link.ID, link.RecordingID, link.ExpiresAt)
	if !hmac.Equal([]byte(signature), []byte(expected)) {
		return ReplayShare{}, ErrShareTokenInvalid
	}
	now := time.Now().UTC()
	switch shareState(link, now) {
	case ShareRevoked:
		return ReplayShare{}, ErrShareRevoked
	case ShareExpired:
		return ReplayShare{}, ErrShareExpired
	}
	return shareView(link, secret, now), nil
}

var _ ReplayShareProvider = (*Module)(nil)

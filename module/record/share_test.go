package record

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func newShareTestModule(t *testing.T, share config.RecordShareConfig) (*Module, *core.Server, string) {
	t.Helper()
	root := t.TempDir()
	cfg := &config.Config{Record: config.RecordConfig{
		Enabled: true,
		Format:  "mp4",
		Path:    filepath.Join(root, "{stream_key}", "{date}_{time}.mp4"),
		Share:   share,
	}}
	server := core.NewServer(cfg)
	m := NewModule()
	if err := m.Init(server); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m, server, root
}

func createCompletedTestRecording(t *testing.T, m *Module, id string) RecordingInfo {
	t.Helper()
	runtime := m.runtime.Load()
	object, err := runtime.storage.Create(context.Background(), id, RecordingInfo{StreamKey: "live/demo", Format: "mp4"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := object.Write([]byte("media-bytes")); err != nil {
		t.Fatal(err)
	}
	info, err := object.Complete(context.Background(), RecordingInfo{DurationSec: 5})
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func TestShareStorePersistsAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", shareRegistryName)
	store := NewShareStore(path)
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	link := ShareLink{ID: "share-one", RecordingID: "live/demo/a.mp4", CreatedAt: now, ExpiresAt: now.Add(time.Hour), CreatedBy: "admin"}
	if err := store.add(link); err != nil {
		t.Fatal(err)
	}
	if err := store.add(link); err == nil {
		t.Fatal("expected duplicate share id collision")
	}
	reloaded := NewShareStore(path)
	got, ok := reloaded.get(link.ID)
	if !ok || got.RecordingID != link.RecordingID || !got.ExpiresAt.Equal(link.ExpiresAt) || got.CreatedBy != "admin" {
		t.Fatalf("reloaded link = %+v ok=%v", got, ok)
	}
	revoked, err := reloaded.revoke(link.ID, now.Add(time.Minute))
	if err != nil || revoked.RevokedAt == nil {
		t.Fatalf("revoke: link=%+v err=%v", revoked, err)
	}
	if _, err := reloaded.revoke("missing", now); !errors.Is(err, ErrShareNotFound) {
		t.Fatalf("missing revoke err = %v", err)
	}
	reloadedAgain := NewShareStore(path)
	if got, ok := reloadedAgain.get(link.ID); !ok || got.RevokedAt == nil {
		t.Fatalf("revocation did not persist: %+v ok=%v", got, ok)
	}
	if err := reloadedAgain.removeRecording(link.RecordingID); err != nil {
		t.Fatal(err)
	}
	if _, ok := NewShareStore(path).get(link.ID); ok {
		t.Fatal("removed share link still present")
	}
}

func TestShareStorePrunesRetiredEntriesAndIgnoresCorruptFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, shareRegistryName)
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if store := NewShareStore(path); len(store.list()) != 0 {
		t.Fatalf("corrupt registry should load empty, got %d", len(store.list()))
	}

	store := NewShareStore(path)
	now := time.Now().UTC()
	expired := ShareLink{ID: "expired-old", RecordingID: "a.mp4", CreatedAt: now.Add(-60 * 24 * time.Hour), ExpiresAt: now.Add(-40 * 24 * time.Hour)}
	retained := ShareLink{ID: "expired-recent", RecordingID: "b.mp4", CreatedAt: now.Add(-2 * 24 * time.Hour), ExpiresAt: now.Add(-time.Hour)}
	store.links = map[string]ShareLink{expired.ID: expired, retained.ID: retained}
	if err := store.persist(store.links); err != nil {
		t.Fatal(err)
	}
	reloaded := NewShareStore(path)
	if _, ok := reloaded.get(expired.ID); ok {
		t.Fatal("retired link past retention should be dropped")
	}
	if _, ok := reloaded.get(retained.ID); !ok {
		t.Fatal("recently expired link should be retained")
	}
}

func TestModuleShareReplayLifecycle(t *testing.T) {
	m, _, _ := newShareTestModule(t, config.RecordShareConfig{Enabled: true, Secret: "share-secret", DefaultTTL: time.Hour, MaxTTL: 24 * time.Hour})
	recording := createCompletedTestRecording(t, m, "live/demo/a.mp4")

	share, err := m.ShareReplay(context.Background(), recording.ID, 0, "operator-1")
	if err != nil {
		t.Fatal(err)
	}
	if share.State != ShareActive || share.RecordingID != recording.ID || share.CreatedBy != "operator-1" || share.Token == "" {
		t.Fatalf("share = %+v", share)
	}
	if got := share.ExpiresAt.Sub(share.CreatedAt); got != time.Hour {
		t.Fatalf("default ttl applied = %s", got)
	}
	if !strings.HasPrefix(share.Token, share.ID+".") {
		t.Fatalf("token %q does not carry share id", share.Token)
	}

	resolved, err := m.ResolveReplayShare(share.Token)
	if err != nil || resolved.RecordingID != recording.ID || resolved.ID != share.ID {
		t.Fatalf("resolved = %+v err=%v", resolved, err)
	}

	custom, err := m.ShareReplay(context.Background(), recording.ID, 2*time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := custom.ExpiresAt.Sub(custom.CreatedAt); got != 2*time.Hour {
		t.Fatalf("custom ttl = %s", got)
	}

	shares, err := m.ListReplayShares(context.Background())
	if err != nil || len(shares) != 2 {
		t.Fatalf("shares = %+v err=%v", shares, err)
	}
	if shares[0].CreatedAt.Before(shares[1].CreatedAt) {
		t.Fatalf("shares not sorted newest first: %+v", shares)
	}

	revoked, err := m.RevokeReplayShare(context.Background(), share.ID)
	if err != nil || revoked.State != ShareRevoked || revoked.RevokedAt == nil {
		t.Fatalf("revoked = %+v err=%v", revoked, err)
	}
	if _, err := m.ResolveReplayShare(share.Token); !errors.Is(err, ErrShareRevoked) {
		t.Fatalf("revoked resolve err = %v", err)
	}
	if _, err := m.RevokeReplayShare(context.Background(), "missing-id"); !errors.Is(err, ErrShareNotFound) {
		t.Fatalf("revoke missing err = %v", err)
	}
	if _, err := m.ResolveReplayShare(custom.Token + "x"); !errors.Is(err, ErrShareTokenInvalid) {
		t.Fatalf("tampered resolve err = %v", err)
	}
	if _, err := m.ResolveReplayShare("no-dot-token"); !errors.Is(err, ErrShareTokenInvalid) {
		t.Fatalf("malformed resolve err = %v", err)
	}
}

func TestModuleShareReplayExpiredAndSecretRotation(t *testing.T) {
	m, server, _ := newShareTestModule(t, config.RecordShareConfig{Enabled: true, Secret: "first-secret", MaxTTL: 24 * time.Hour})
	recording := createCompletedTestRecording(t, m, "live/demo/a.mp4")
	now := time.Now().UTC()
	expired := ShareLink{ID: "expired-link", RecordingID: recording.ID, CreatedAt: now.Add(-2 * time.Hour), ExpiresAt: now.Add(-time.Hour)}
	if err := m.shares.add(expired); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ResolveReplayShare(shareToken("first-secret", expired)); !errors.Is(err, ErrShareExpired) {
		t.Fatalf("expired resolve err = %v", err)
	}

	share, err := m.ShareReplay(context.Background(), recording.ID, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	next := *server.Config()
	next.Record.Share.Secret = "second-secret"
	server.UpdateConfig(&next)
	if err := m.OnReload(server); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ResolveReplayShare(share.Token); !errors.Is(err, ErrShareTokenInvalid) {
		t.Fatalf("token signed with rotated secret err = %v", err)
	}
}

func TestModuleShareReplayValidation(t *testing.T) {
	disabled, _, _ := newShareTestModule(t, config.RecordShareConfig{})
	recording := createCompletedTestRecording(t, disabled, "live/demo/a.mp4")
	if _, err := disabled.ShareReplay(context.Background(), recording.ID, 0, ""); !errors.Is(err, ErrShareDisabled) {
		t.Fatalf("disabled share err = %v", err)
	}
	if _, err := disabled.ResolveReplayShare("anything.here"); !errors.Is(err, ErrShareDisabled) {
		t.Fatalf("disabled resolve err = %v", err)
	}

	m, _, _ := newShareTestModule(t, config.RecordShareConfig{Enabled: true, Secret: "secret", DefaultTTL: time.Minute, MaxTTL: time.Hour})
	completed := createCompletedTestRecording(t, m, "live/demo/a.mp4")
	if _, err := m.ShareReplay(context.Background(), completed.ID, 10*time.Second, ""); !errors.Is(err, ErrInvalidShareTTL) {
		t.Fatalf("short ttl err = %v", err)
	}
	if _, err := m.ShareReplay(context.Background(), completed.ID, 2*time.Hour, ""); !errors.Is(err, ErrInvalidShareTTL) {
		t.Fatalf("long ttl err = %v", err)
	}
	if _, err := m.ShareReplay(context.Background(), "live/demo/missing.mp4", 0, ""); !errors.Is(err, ErrRecordingNotFound) {
		t.Fatalf("missing recording err = %v", err)
	}
	runtime := m.runtime.Load()
	active, err := runtime.storage.Create(context.Background(), "live/demo/active.mp4", RecordingInfo{StreamKey: "live/demo", Format: "mp4"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := active.Write([]byte("partial")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ShareReplay(context.Background(), "live/demo/active.mp4.partial", 0, ""); !errors.Is(err, ErrRecordingNotReady) {
		t.Fatalf("active recording err = %v", err)
	}
	if _, err := active.Fail(context.Background(), errors.New("boom")); err != nil {
		t.Fatal(err)
	}
	failed, err := m.ListRecordings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range failed {
		if item.State == RecordingFailed {
			if _, err := m.ShareReplay(context.Background(), item.ID, 0, ""); !errors.Is(err, ErrRecordingNotReady) {
				t.Fatalf("failed recording err = %v", err)
			}
		}
	}
}

func TestModuleDeleteRecordingRemovesShares(t *testing.T) {
	m, _, _ := newShareTestModule(t, config.RecordShareConfig{Enabled: true, Secret: "secret"})
	recording := createCompletedTestRecording(t, m, "live/demo/a.mp4")
	share, err := m.ShareReplay(context.Background(), recording.ID, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.DeleteRecording(context.Background(), recording.ID); err != nil {
		t.Fatal(err)
	}
	shares, err := m.ListReplayShares(context.Background())
	if err != nil || len(shares) != 0 {
		t.Fatalf("shares after delete = %+v err=%v", shares, err)
	}
	if _, err := m.ResolveReplayShare(share.Token); !errors.Is(err, ErrShareTokenInvalid) {
		t.Fatalf("resolve after delete err = %v", err)
	}
}

func TestRecordStorageSkipsInternalBookkeepingPaths(t *testing.T) {
	root := t.TempDir()
	storage, err := NewLocalStorage(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = storage.Close() })
	object, err := storage.Create(context.Background(), "live/demo/a.mp4", RecordingInfo{StreamKey: "live/demo", Format: "mp4"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := object.Write([]byte("media")); err != nil {
		t.Fatal(err)
	}
	if _, err := object.Complete(context.Background(), RecordingInfo{}); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{shareRegistryName, shareRegistryName + ".tmp-123", filepath.Join(s3RecordStagingDir, "leftover.mp4")} {
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("bookkeeping"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	items, err := storage.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ID != "live/demo/a.mp4" {
		t.Fatalf("items = %+v", items)
	}
	for _, rel := range []string{shareRegistryName, filepath.Join(s3RecordStagingDir, "leftover.mp4")} {
		if _, err := storage.Stat(context.Background(), rel); !errors.Is(err, ErrInvalidRecordingID) {
			t.Fatalf("stat %s err = %v", rel, err)
		}
		if err := storage.Delete(context.Background(), rel); !errors.Is(err, ErrInvalidRecordingID) {
			t.Fatalf("delete %s err = %v", rel, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, shareRegistryName)); err != nil {
		t.Fatalf("registry file must survive delete attempts: %v", err)
	}
}

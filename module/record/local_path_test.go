package record

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeCompletedTestRecording(t *testing.T, storage *LocalStorage, id string) {
	t.Helper()
	object, err := storage.Create(context.Background(), id, RecordingInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := object.Write([]byte("media")); err != nil {
		t.Fatal(err)
	}
	if _, err := object.Complete(context.Background(), RecordingInfo{}); err != nil {
		t.Fatal(err)
	}
}

func TestLocalStorageLocalPathCompletedRecording(t *testing.T) {
	storage, err := NewLocalStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeCompletedTestRecording(t, storage, "live/cam/record.flv")

	got, err := storage.LocalPath("live/cam/record.flv")
	if err != nil {
		t.Fatalf("LocalPath = %v", err)
	}
	want := filepath.Join(storage.Root(), "live", "cam", "record.flv")
	if got != want {
		t.Errorf("LocalPath = %q, want %q", got, want)
	}
	if !filepath.IsAbs(got) {
		t.Errorf("LocalPath = %q, want absolute path", got)
	}
	data, err := os.ReadFile(got)
	if err != nil || string(data) != "media" {
		t.Fatalf("read LocalPath = %q, %v", data, err)
	}
}

func TestLocalStorageLocalPathRejectsUnfinishedAndInvalid(t *testing.T) {
	storage, err := NewLocalStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeCompletedTestRecording(t, storage, "live/cam/record.flv")
	partialPath := filepath.Join(storage.Root(), "live", "cam", "active.flv.partial")
	if err := os.MkdirAll(filepath.Dir(partialPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(partialPath, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	failedPath := filepath.Join(storage.Root(), "live", "cam", "broken.flv.failed")
	if err := os.WriteFile(failedPath, []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storage.Root(), "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		id   string
		want error
	}{
		{"active partial", "live/cam/active.flv.partial", ErrRecordingNotReady},
		{"failed recording", "live/cam/broken.flv.failed", ErrRecordingNotReady},
		{"not found", "live/cam/missing.flv", ErrRecordingNotFound},
		{"empty id", "", ErrInvalidRecordingID},
		{"traversal", "../escape.flv", ErrInvalidRecordingID},
		{"absolute path", "/etc/passwd.mp4", ErrInvalidRecordingID},
		{"non-media file", "notes.txt", ErrInvalidRecordingID},
		{"metadata sidecar", "live/cam/record.flv.liveforge.json", ErrInvalidRecordingID},
		{"backslash", `live\cam\record.flv`, ErrInvalidRecordingID},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := storage.LocalPath(tt.id)
			if !errors.Is(err, tt.want) {
				t.Errorf("LocalPath(%q) error = %v, want %v", tt.id, err, tt.want)
			}
			if got != "" {
				t.Errorf("LocalPath(%q) = %q, want empty", tt.id, got)
			}
		})
	}
}

func TestModuleLocalRecordingPath(t *testing.T) {
	var uninitialized Module
	if _, err := uninitialized.LocalRecordingPath("live/cam/record.flv"); err == nil || !strings.Contains(err.Error(), "not initialized") {
		t.Errorf("uninitialized LocalRecordingPath error = %v, want not initialized", err)
	}

	storage, err := NewLocalStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeCompletedTestRecording(t, storage, "live/cam/record.flv")
	local := &Module{}
	local.runtime.Store(&recordRuntime{storage: storage})

	got, err := local.LocalRecordingPath("live/cam/record.flv")
	if err != nil {
		t.Fatalf("LocalRecordingPath = %v", err)
	}
	if want := filepath.Join(storage.Root(), "live", "cam", "record.flv"); got != want {
		t.Errorf("LocalRecordingPath = %q, want %q", got, want)
	}
	if _, err := local.LocalRecordingPath("live/cam/missing.flv"); !errors.Is(err, ErrRecordingNotFound) {
		t.Errorf("missing recording error = %v, want %v", err, ErrRecordingNotFound)
	}

	staging, err := NewLocalStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s3Storage, err := NewS3Storage(staging, newFakeObjects())
	if err != nil {
		t.Fatal(err)
	}
	remote := &Module{}
	remote.runtime.Store(&recordRuntime{storage: s3Storage})
	if _, err := remote.LocalRecordingPath("live/cam/record.flv"); !errors.Is(err, ErrRecordingNotLocal) {
		t.Errorf("s3 LocalRecordingPath error = %v, want %v", err, ErrRecordingNotLocal)
	}
}

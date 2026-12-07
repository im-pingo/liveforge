package record

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLocalStorageTreatsPartialRecordingAsActive(t *testing.T) {
	root := t.TempDir()
	storage, err := NewLocalStorage(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "live"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "live", "cam.mp4.partial"), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}

	info, err := storage.Stat(context.Background(), "live/cam.mp4.partial")
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.State != RecordingActive {
		t.Fatalf("partial recording state = %v, want active", info.State)
	}
	if _, _, err := storage.Open(context.Background(), "live/cam.mp4.partial"); !errors.Is(err, ErrRecordingNotReady) {
		t.Fatalf("Open partial recording error = %v, want ErrRecordingNotReady", err)
	}
}

func TestLocalStorageOpenRejectsNonMediaFiles(t *testing.T) {
	root := t.TempDir()
	storage, err := NewLocalStorage(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "live"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"notes.txt", "cam.mp4.liveforge.json"} {
		if err := os.WriteFile(filepath.Join(root, "live", name), []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := storage.Open(context.Background(), "live/"+name); err == nil {
			t.Fatalf("Open accepted non-media file %q", name)
		}
	}
}

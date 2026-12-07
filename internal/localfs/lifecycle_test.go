package localfs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

func TestRootAndDirFileLifecycle(t *testing.T) {
	root, err := OpenRoot(filepath.Join(t.TempDir(), "media"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if !filepath.IsAbs(root.Path()) {
		t.Fatalf("root path is not absolute: %q", root.Path())
	}

	dir, err := root.OpenDir("live/channel", true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dir.Close() })
	if dir.Path() != filepath.Join(root.Path(), "live", "channel") {
		t.Fatalf("directory path = %q", dir.Path())
	}

	pending, err := dir.CreatePending("segment.partial", 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pending.Close(); _ = pending.File.Close() })
	if pending.Name() != filepath.Join(dir.Path(), "segment.partial") || pending.RelPath() != "live/channel/segment.partial" {
		t.Fatalf("pending identity = %q, %q", pending.Name(), pending.RelPath())
	}
	if _, err = pending.File.Write([]byte("media")); err != nil {
		t.Fatal(err)
	}
	if err = pending.File.Close(); err != nil {
		t.Fatal(err)
	}
	if err = pending.PublishAs("segment.ts"); err != nil {
		t.Fatal(err)
	}
	if pending.RelPath() != "live/channel/segment.ts" {
		t.Fatalf("published path = %q", pending.RelPath())
	}
	if _, err = pending.StatSibling("segment.ts"); err != nil {
		t.Fatal(err)
	}
	if err = pending.WriteSiblingAtomic("metadata.json", []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = root.WriteFileAtomic("live/channel/index.m3u8", []byte("#EXTM3U"), 0600); err != nil {
		t.Fatal(err)
	}

	file, info, err := dir.Open("segment.ts")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	if info.Size() != 5 {
		t.Fatalf("segment size = %d", info.Size())
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = dir.Stat("segment.ts"); err != nil {
		t.Fatal(err)
	}
	if _, err = root.Stat("live/channel/segment.ts"); err != nil {
		t.Fatal(err)
	}
	if data, readErr := root.ReadFile("live/channel/segment.ts"); readErr != nil || string(data) != "media" {
		t.Fatalf("published media = %q, %v", data, readErr)
	}
	rootFile, _, err := root.Open("live/channel/segment.ts")
	if err != nil {
		t.Fatal(err)
	}
	if err = rootFile.Close(); err != nil {
		t.Fatal(err)
	}

	name, err := dir.MoveToUnique("segment.ts", func(attempt int) string {
		if attempt == 0 {
			return "index.m3u8"
		}
		return "segment-2.ts"
	})
	if err != nil || name != "segment-2.ts" {
		t.Fatalf("collision-safe move = %q, %v", name, err)
	}
	if _, err = root.Stat("live/channel/segment.ts"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old media remains: %v", err)
	}

	sibling, err := pending.CreateSiblingPending("next.partial", 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sibling.Close(); _ = sibling.File.Close() })
	if _, err = sibling.File.Write([]byte("next")); err != nil {
		t.Fatal(err)
	}
	if err = sibling.File.Close(); err != nil {
		t.Fatal(err)
	}
	if moved, preserveErr := sibling.PreserveAs(func(int) string { return "next.failed" }); preserveErr != nil || moved != "live/channel/next.failed" {
		t.Fatalf("preserve = %q, %v", moved, preserveErr)
	}

	entries, err := dir.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 4 {
		t.Fatalf("directory entries = %#v", entries)
	}
	all, err := dir.ListAll(context.Background())
	if err != nil || len(all) != len(entries) {
		t.Fatalf("all entries = %#v, %v", all, err)
	}
	recursive, err := root.List(context.Background(), "")
	if err != nil || len(recursive) != len(entries) {
		t.Fatalf("recursive entries = %#v, %v", recursive, err)
	}
	paths := make([]string, 0, len(recursive))
	for _, entry := range recursive {
		paths = append(paths, entry.RelPath)
	}
	for _, want := range []string{"live/channel/index.m3u8", "live/channel/metadata.json", "live/channel/next.failed", "live/channel/segment-2.ts"} {
		if !slices.Contains(paths, want) {
			t.Errorf("recursive listing missing %q: %v", want, paths)
		}
	}
	var stat unix.Statfs_t
	if err := root.Fstatfs(&stat); err != nil {
		t.Fatal(err)
	}
	if err := dir.Remove("segment-2.ts"); err != nil {
		t.Fatal(err)
	}
	if err := root.Remove("live/channel/next.failed"); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Stat("live/channel/next.failed"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removed object remains: %v", err)
	}
}

func TestPinnedDirRejectsReplacedPath(t *testing.T) {
	root, err := OpenRoot(filepath.Join(t.TempDir(), "media"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	dir, err := root.OpenDir("live/channel", true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dir.Close() })
	outside := t.TempDir()
	original := filepath.Join(root.Path(), "live", "channel")
	moved := filepath.Join(root.Path(), "live", "moved")
	if err = os.Rename(original, moved); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(outside, original); err != nil {
		t.Fatal(err)
	}

	pending, err := dir.CreatePending("pinned.partial", 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pending.Close(); _ = pending.File.Close() })
	if _, err = pending.File.Write([]byte("pinned")); err != nil {
		t.Fatal(err)
	}
	if err = pending.File.Close(); err != nil {
		t.Fatal(err)
	}
	if err = pending.PublishAs("pinned.ts"); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(outside, filepath.Join(moved, "redirect")); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(outside, "pinned.ts")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("write escaped through replacement symlink: %v", err)
	}
	if data, readErr := os.ReadFile(filepath.Join(moved, "pinned.ts")); readErr != nil || string(data) != "pinned" {
		t.Fatalf("pinned directory media = %q, %v", data, readErr)
	}
	if _, err = root.ReadFile("live/channel/pinned.ts"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("root followed replacement symlink: %v", err)
	}
	file, _, err := dir.Open("pinned.ts")
	if err != nil {
		t.Fatal(err)
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err = dir.Open("redirect"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("pinned directory followed child symlink: %v", err)
	}
	if err = dir.Remove("redirect"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("pinned directory removed child symlink: %v", err)
	}
	regular, err := dir.List(context.Background())
	if err != nil || len(regular) != 1 || regular[0].RelPath != "live/channel/pinned.ts" {
		t.Fatalf("regular listing = %#v, %v", regular, err)
	}
	all, err := dir.ListAll(context.Background())
	if err != nil || len(all) != 2 {
		t.Fatalf("all listing = %#v, %v", all, err)
	}
	foundLink := false
	for _, entry := range all {
		if entry.RelPath == "live/channel/redirect" && entry.Mode&os.ModeSymlink != 0 {
			foundLink = true
		}
	}
	if !foundLink {
		t.Fatalf("all listing omitted child symlink: %#v", all)
	}
	entries, err := root.List(context.Background(), "")
	if err != nil || len(entries) != 1 || entries[0].RelPath != "live/moved/pinned.ts" {
		t.Fatalf("root listing followed replacement symlink: %#v, %v", entries, err)
	}
}

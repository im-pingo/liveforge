package capture

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func newServiceTestModule(t *testing.T) (*Module, *Store) {
	t.Helper()
	store, err := NewStore(t.TempDir(), 4, time.Hour, nil)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	m := &Module{store: store}
	return m, store
}

func TestCaptureContentReturnsReadyArtifactBytes(t *testing.T) {
	m, store := newServiceTestModule(t)
	artifact := mustCreate(t, store, KindSnapshot)
	want := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 0xFF, 0xD9}
	writeTestArtifact(t, store, artifact, want)

	data, got, err := m.CaptureContent(context.Background(), artifact.ID, int64(len(want)))
	if err != nil {
		t.Fatalf("CaptureContent: %v", err)
	}
	if string(data) != string(want) {
		t.Fatalf("data = %v, want %v", data, want)
	}
	if got.ID != artifact.ID || got.Kind != string(KindSnapshot) || got.StreamKey != "live/test" {
		t.Fatalf("artifact = %+v", got)
	}
	if got.SizeBytes != int64(len(want)) || got.ContentType != "image/jpeg" {
		t.Fatalf("artifact size/type = %+v", got)
	}
}

func TestCaptureContentRejectsOversizedArtifact(t *testing.T) {
	m, store := newServiceTestModule(t)
	artifact := mustCreate(t, store, KindSnapshot)
	writeTestArtifact(t, store, artifact, make([]byte, 64))

	if _, _, err := m.CaptureContent(context.Background(), artifact.ID, 32); err == nil {
		t.Fatal("expected an error when the artifact exceeds the byte limit")
	} else if !strings.Contains(err.Error(), "byte") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestCaptureContentRequiresReadyArtifactAndPositiveLimit(t *testing.T) {
	m, store := newServiceTestModule(t)
	running := mustCreate(t, store, KindClip)

	if _, _, err := m.CaptureContent(context.Background(), running.ID, 1024); err == nil {
		t.Fatal("expected an error for a running artifact")
	}
	if _, _, err := m.CaptureContent(context.Background(), "cap_missing", 1024); err == nil {
		t.Fatal("expected an error for a missing artifact")
	}

	mustCreate(t, store, KindSnapshot)
	ready := store.order[0]
	if _, _, err := m.CaptureContent(context.Background(), ready, 0); err == nil {
		t.Fatal("expected an error for a non-positive byte limit")
	}
}

func TestCaptureContentDisabledWithoutStore(t *testing.T) {
	m := NewModule()
	if _, _, err := m.CaptureContent(context.Background(), "cap_any", 1024); err == nil {
		t.Fatal("expected an error without a store")
	}
	if _, ok := m.CaptureArtifact("cap_any"); ok {
		t.Fatal("expected no artifact without a store")
	}
}

func TestCaptureArtifactReturnsRetainedArtifact(t *testing.T) {
	m, store := newServiceTestModule(t)
	artifact := mustCreate(t, store, KindSnapshot)
	writeTestArtifact(t, store, artifact, []byte{0xFF, 0xD8, 0xFF, 0xD9})

	got, ok := m.CaptureArtifact(artifact.ID)
	if !ok {
		t.Fatal("CaptureArtifact did not find the ready artifact")
	}
	if got.ID != artifact.ID || got.State != string(StateReady) || got.ContentPath != apiPrefix+"/"+artifact.ID+"/content" {
		t.Fatalf("artifact = %+v", got)
	}
	if _, ok := m.CaptureArtifact("cap_missing"); ok {
		t.Fatal("CaptureArtifact found a missing artifact")
	}
}

func TestCaptureArtifactReadyEmitsCaptureEvent(t *testing.T) {
	s := core.NewServer(config.Defaults())
	m := NewModule()
	if err := m.Init(s); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	if m.store == nil {
		t.Skip("capture storage unavailable in this environment")
	}

	got := make(chan *core.EventContext, 1)
	s.GetEventBus().Register(core.HookRegistration{
		Event:    core.EventCapture,
		Mode:     core.HookSync,
		Priority: 10,
		Consumer: "capture-test",
		Handler: func(ctx *core.EventContext) error {
			got <- ctx
			return nil
		},
	})

	artifact := mustCreate(t, m.store, KindSnapshot)
	writeTestArtifact(t, m.store, artifact, []byte{0xFF, 0xD8, 0xFF, 0xD9})

	select {
	case ctx := <-got:
		if ctx.StreamKey != "live/test" {
			t.Fatalf("stream key = %q", ctx.StreamKey)
		}
		if ctx.Extra["capture_id"] != artifact.ID || ctx.Extra["kind"] != string(KindSnapshot) {
			t.Fatalf("capture event extra = %+v", ctx.Extra)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("capture ready event was not emitted")
	}
}

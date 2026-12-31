package capture

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/core"
)

func TestStoreSetAIGCAttachesStateToArtifact(t *testing.T) {
	store, err := NewStore(t.TempDir(), 4, time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := store.create(KindSnapshot, "live/aigc")
	if err != nil {
		t.Fatal(err)
	}
	if artifact.AIGC != nil {
		t.Fatal("new artifact should not carry AIGC state")
	}
	state := &core.AIGCState{Declared: &core.AIGCMetadata{Label: "AI generated"}}
	store.setAIGC(artifact.ID, state)
	got, ok := store.get(artifact.ID)
	if !ok || got.AIGC == nil || got.AIGC.Declared == nil || got.AIGC.Declared.Label != "AI generated" {
		t.Fatalf("artifact aigc = %+v", got.AIGC)
	}
	store.setAIGC("missing", state)
}

func TestStoreSetAIGCExportsGB45438Document(t *testing.T) {
	store, err := NewStore(t.TempDir(), 4, time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := store.create(KindSnapshot, "live/aigc")
	if err != nil {
		t.Fatal(err)
	}
	state := &core.AIGCState{
		Declared: &core.AIGCMetadata{
			Label: "AI generated",
			GB45438: core.AIGCGB45438Override{
				ContentProducer:   "Acme Studio",
				ProduceID:         "p-9",
				ReservedCode1:     "r1",
				ContentPropagator: "Acme Live",
				PropagateID:       "live-7",
				ReservedCode2:     "r2",
			},
		},
		Format: core.AIGCFormatGB45438,
	}
	store.setAIGC(artifact.ID, state)
	got, ok := store.get(artifact.ID)
	want := core.AIGCGB45438Document{AIGC: core.AIGCGB45438Metadata{
		Label:             "AI generated",
		ContentProducer:   "Acme Studio",
		ProduceID:         "p-9",
		ReservedCode1:     "r1",
		ContentPropagator: "Acme Live",
		PropagateID:       "live-7",
		ReservedCode2:     "r2",
	}}
	if !ok || got.GB45438 == nil || *got.GB45438 != want {
		t.Fatalf("artifact GB45438 = %+v, want %+v", got.GB45438, want)
	}

	liveforge, err := store.create(KindSnapshot, "live/aigc")
	if err != nil {
		t.Fatal(err)
	}
	store.setAIGC(liveforge.ID, &core.AIGCState{Declared: &core.AIGCMetadata{Label: "x"}, Format: core.AIGCFormatLiveForge})
	got, _ = store.get(liveforge.ID)
	if got.GB45438 != nil {
		t.Fatalf("liveforge artifact exported GB45438 = %+v", got.GB45438)
	}
}

func TestCaptureArtifactCopiesGB45438Document(t *testing.T) {
	doc := &core.AIGCGB45438Document{AIGC: core.AIGCGB45438Metadata{Label: "AI generated", ContentProducer: "Acme"}}
	out := captureArtifact(Artifact{
		ID:        "a1",
		Kind:      KindSnapshot,
		StreamKey: "live/a",
		State:     StateReady,
		AIGC:      &core.AIGCState{Format: core.AIGCFormatGB45438},
		GB45438:   doc,
	})
	if out.GB45438 != doc {
		t.Fatalf("capture artifact GB45438 = %+v, want %+v", out.GB45438, doc)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"AIGC":{"AIGC":{"Label":"AI generated","ContentProducer":"Acme"`) {
		t.Fatalf("capture artifact JSON = %s", raw)
	}
}

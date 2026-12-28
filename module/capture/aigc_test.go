package capture

import (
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

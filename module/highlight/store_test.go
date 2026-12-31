package highlight

import (
	"testing"
	"time"
)

func TestStoreLifecycleAndOrder(t *testing.T) {
	st := newStore(4, time.Hour)
	base := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	st.now = func() time.Time { return base }

	first, err := st.create(Highlight{StreamKey: "live/a", Trigger: triggerAnalysis})
	if err != nil {
		t.Fatal(err)
	}
	if first.ID == "" || len(first.ID) != len(highlightIDPrefix)+highlightIDBytes*2 || first.State != StatePending || !first.CreatedAt.Equal(base) {
		t.Fatalf("created = %+v", first)
	}
	second, _ := st.create(Highlight{StreamKey: "live/b", Trigger: triggerModeration})
	third, _ := st.create(Highlight{StreamKey: "live/a", Trigger: triggerAlarm})

	updated, ok := st.update(first.ID, func(h *Highlight) {
		h.State = StateReady
		h.CaptureID = "cap_1"
	})
	if !ok || updated.State != StateReady || updated.CaptureID != "cap_1" {
		t.Fatalf("updated = %+v ok=%v", updated, ok)
	}
	if _, ok := st.update("missing", func(*Highlight) {}); ok {
		t.Fatal("update of missing id should report false")
	}

	all := st.list("", "", 10)
	if len(all) != 3 || all[0].ID != third.ID || all[1].ID != second.ID || all[2].ID != first.ID {
		t.Fatalf("list = %+v", all)
	}
	if got := st.list("live/a", "", 10); len(got) != 2 || got[0].ID != third.ID || got[1].ID != first.ID {
		t.Fatalf("stream filter = %+v", got)
	}
	if got := st.list("", StateReady, 10); len(got) != 1 || got[0].ID != first.ID {
		t.Fatalf("state filter = %+v", got)
	}
	if got := st.list("", "", 1); len(got) != 1 || got[0].ID != third.ID {
		t.Fatalf("limit = %+v", got)
	}
	if got := st.list("", "", 0); got == nil || len(got) != 0 {
		t.Fatalf("zero limit = %#v", got)
	}
	if st.count() != 3 {
		t.Fatalf("count = %d", st.count())
	}
	if _, ok := st.get(second.ID); !ok {
		t.Fatal("get should find second")
	}
}

// completeHighlight marks a record ready at the store's current time.
func completeHighlight(t *testing.T, st *store, id string) {
	t.Helper()
	completed := st.now().UTC()
	if _, ok := st.update(id, func(h *Highlight) {
		h.State = StateReady
		h.CompletedAt = &completed
	}); !ok {
		t.Fatalf("complete %s: record not found", id)
	}
}

func TestStoreTrimAndRetention(t *testing.T) {
	st := newStore(2, time.Hour)
	base := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	now := base
	st.now = func() time.Time { return now }

	first, _ := st.create(Highlight{StreamKey: "live/a"})
	completeHighlight(t, st, first.ID)
	second, _ := st.create(Highlight{StreamKey: "live/a"})
	completeHighlight(t, st, second.ID)
	third, _ := st.create(Highlight{StreamKey: "live/a"})
	completeHighlight(t, st, third.ID)
	if st.count() != 2 {
		t.Fatalf("count after trim = %d", st.count())
	}
	if _, ok := st.get(first.ID); ok {
		t.Fatal("oldest record should be evicted")
	}
	if got := st.list("", "", 10); len(got) != 2 || got[0].ID != third.ID || got[1].ID != second.ID {
		t.Fatalf("after trim = %+v", got)
	}

	now = base.Add(2 * time.Hour)
	if st.count() != 0 {
		t.Fatalf("count after retention = %d", st.count())
	}
	if got := st.list("", "", 10); len(got) != 0 {
		t.Fatalf("after retention = %+v", got)
	}

	st.setRetention(0)
	fresh, _ := st.create(Highlight{StreamKey: "live/b"})
	completeHighlight(t, st, fresh.ID)
	now = now.Add(1000 * time.Hour)
	if got := st.list("", "", 10); len(got) != 1 || got[0].ID != fresh.ID {
		t.Fatalf("zero retention should keep records = %+v", got)
	}
}

func TestStoreKeepsPendingRecords(t *testing.T) {
	st := newStore(1, time.Hour)
	base := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	now := base
	st.now = func() time.Time { return now }

	running, _ := st.create(Highlight{StreamKey: "live/a"})
	queued, _ := st.create(Highlight{StreamKey: "live/a"})
	if st.count() != 2 {
		t.Fatalf("pending records must not be trimmed: count = %d", st.count())
	}

	// Pending records survive retention so a running job can record its
	// outcome; retention then counts from completion.
	now = base.Add(2 * time.Hour)
	if _, ok := st.get(running.ID); !ok {
		t.Fatal("pending record expired")
	}
	completeHighlight(t, st, running.ID)
	now = now.Add(30 * time.Minute)
	if item, ok := st.get(running.ID); !ok || item.State != StateReady {
		t.Fatalf("completed record should be retained from completion: %+v %v", item, ok)
	}

	// Creating a new record evicts the oldest terminal record, never a
	// pending one.
	newest, _ := st.create(Highlight{StreamKey: "live/a"})
	if _, ok := st.get(running.ID); ok {
		t.Fatal("terminal record should be evicted first")
	}
	for _, id := range []string{queued.ID, newest.ID} {
		if _, ok := st.get(id); !ok {
			t.Fatalf("pending record %s evicted", id)
		}
	}

	now = now.Add(2 * time.Hour)
	completeHighlight(t, st, queued.ID)
	now = now.Add(2 * time.Hour)
	if _, ok := st.get(queued.ID); ok {
		t.Fatal("completed record should expire after retention")
	}
}

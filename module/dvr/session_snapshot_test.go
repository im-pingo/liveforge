package dvr

import (
	"sync"
	"testing"

	"github.com/im-pingo/liveforge/core"
)

func TestDVRSessionSnapshotAccessIsSynchronized(t *testing.T) {
	session := &Session{}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 1000; i++ {
			session.setStartupSnapshot(core.StreamStartupSnapshot{Generation: uint64(i)})
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 1000; i++ {
			_ = session.startupSnapshot()
		}
	}()
	wg.Wait()
	if got := session.startupSnapshot().Generation; got != 999 {
		t.Fatalf("snapshot generation = %d, want the last stored value", got)
	}
}

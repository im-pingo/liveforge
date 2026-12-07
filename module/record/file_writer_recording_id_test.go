package record

import (
	"fmt"
	"sync"
	"testing"
)

func TestFileWriterRecordingIDIsRaceFree(t *testing.T) {
	writer := &FileWriter{}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 1000; i++ {
			writer.recordingID.Store(fmt.Sprintf("live/cam-%d.mp4", i))
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 1000; i++ {
			_ = writer.RecordingID()
		}
	}()
	wg.Wait()
	if got := writer.RecordingID(); got != "live/cam-999.mp4" {
		t.Fatalf("RecordingID = %q, want the last stored ID", got)
	}
}

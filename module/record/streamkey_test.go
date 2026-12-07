package record

import (
	"testing"

	"github.com/im-pingo/liveforge/config"
)

func TestNewFileWriterRejectsAliasingStreamKeys(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, key := range []string{"live/./cam", "live/x/../cam", "live//cam"} {
		if _, err := NewFileWriter(key, config.RecordConfig{}); err == nil {
			t.Fatalf("NewFileWriter accepted aliasing stream key %q", key)
		}
	}
	if _, err := NewFileWriter("live/cam", config.RecordConfig{}); err != nil {
		t.Fatalf("NewFileWriter rejected a valid stream key: %v", err)
	}
}

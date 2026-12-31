package core

import (
	"sync"
	"testing"

	"github.com/im-pingo/liveforge/config"
)

type usageRecorderModule struct {
	name string

	mu      sync.Mutex
	capture int64
	analyze int64
	voice   int64
	keys    []string
}

func (m *usageRecorderModule) Name() string              { return m.name }
func (m *usageRecorderModule) Init(*Server) error        { return nil }
func (m *usageRecorderModule) Hooks() []HookRegistration { return nil }
func (m *usageRecorderModule) Close() error              { return nil }

func (m *usageRecorderModule) RecordCaptureBytes(streamKey string, bytes int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.capture += bytes
	m.keys = append(m.keys, streamKey)
}

func (m *usageRecorderModule) RecordAnalyzeBytes(streamKey string, bytes int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.analyze += bytes
	m.keys = append(m.keys, streamKey)
}

func (m *usageRecorderModule) RecordVoiceSeconds(streamKey string, seconds int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.voice += seconds
	m.keys = append(m.keys, streamKey)
}

type plainUsageModule struct{ name string }

func (m *plainUsageModule) Name() string              { return m.name }
func (m *plainUsageModule) Init(*Server) error        { return nil }
func (m *plainUsageModule) Hooks() []HookRegistration { return nil }
func (m *plainUsageModule) Close() error              { return nil }

func TestServerRecordsUsageToEveryRecorder(t *testing.T) {
	s := NewServer(config.Defaults())
	first := &usageRecorderModule{name: "first"}
	second := &usageRecorderModule{name: "second"}
	s.RegisterModule(first)
	s.RegisterModule(&plainUsageModule{name: "plain"})
	s.RegisterModule(second)

	s.RecordCaptureBytes("live/a", 1024)
	s.RecordAnalyzeBytes("live/a", 2048)
	s.RecordVoiceSeconds("live/a", 15)

	for _, recorder := range []*usageRecorderModule{first, second} {
		if recorder.capture != 1024 || recorder.analyze != 2048 || recorder.voice != 15 {
			t.Fatalf("%s recorded capture=%d analyze=%d voice=%d", recorder.name, recorder.capture, recorder.analyze, recorder.voice)
		}
		if len(recorder.keys) != 3 || recorder.keys[0] != "live/a" {
			t.Fatalf("%s recorded keys = %v", recorder.name, recorder.keys)
		}
	}
}

func TestServerRecordUsageIgnoresNonPositiveValues(t *testing.T) {
	s := NewServer(config.Defaults())
	recorder := &usageRecorderModule{name: "recorder"}
	s.RegisterModule(recorder)

	s.RecordCaptureBytes("live/a", 0)
	s.RecordCaptureBytes("live/a", -1)
	s.RecordAnalyzeBytes("live/a", 0)
	s.RecordVoiceSeconds("live/a", -5)
	if recorder.capture != 0 || recorder.analyze != 0 || recorder.voice != 0 || len(recorder.keys) != 0 {
		t.Fatalf("non-positive usage was delivered: capture=%d analyze=%d voice=%d keys=%v", recorder.capture, recorder.analyze, recorder.voice, recorder.keys)
	}

	var nilServer *Server
	nilServer.RecordCaptureBytes("live/a", 10) // must not panic
}

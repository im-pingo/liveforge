package transcript

import (
	"testing"

	"github.com/im-pingo/liveforge/core"
)

func TestTranscriptEventCarriesSegments(t *testing.T) {
	cfg := testConfig()
	m := newPrivacyTestModule(t, cfg, &stubPrivacy{allow: true})

	var captured []map[string]any
	m.server.GetEventBus().Register(core.HookRegistration{
		Event: core.EventTranscript,
		Mode:  core.HookSync,
		Handler: func(ctx *core.EventContext) error {
			captured = append(captured, ctx.Extra)
			return nil
		},
	})

	accepted, err := m.AppendTranscript("live/test", []core.TranscriptSegment{
		{StartMS: 1000, EndMS: 2000, Text: "hello", Language: "en", Speaker: "spk-a"},
	})
	if err != nil {
		t.Fatalf("AppendTranscript: %v", err)
	}
	if accepted != 1 {
		t.Fatalf("accepted = %d, want 1", accepted)
	}
	if len(captured) != 1 {
		t.Fatalf("transcript events = %d, want 1", len(captured))
	}
	extra := captured[0]
	if count, ok := extra["segments"].(int); !ok || count != 1 {
		t.Fatalf("segments count = %v", extra["segments"])
	}
	segments, ok := extra["transcript_segments"].([]core.TranscriptSegment)
	if !ok || len(segments) != 1 {
		t.Fatalf("transcript_segments = %v", extra["transcript_segments"])
	}
	if segments[0].Text != "hello" || segments[0].Language != "en" || segments[0].Speaker != "spk-a" || segments[0].StartMS != 1000 || segments[0].EndMS != 2000 {
		t.Fatalf("event segment = %+v", segments[0])
	}
	if segments[0].Source != "voiceai" {
		t.Fatalf("event segment source = %q", segments[0].Source)
	}
	// The event payload must not alias the store's internal slice.
	segments[0].Text = "mutated"
	got, err := m.Transcript("live/test", 0, 0, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Segments) != 1 || got.Segments[0].Text != "hello" {
		t.Fatalf("stored transcript mutated: %+v", got.Segments)
	}
}

func TestTranscriptEventFromAnalysisCarriesSegments(t *testing.T) {
	cfg := testConfig()
	m := newPrivacyTestModule(t, cfg, &stubPrivacy{allow: true})

	var captured map[string]any
	m.server.GetEventBus().Register(core.HookRegistration{
		Event: core.EventTranscript,
		Mode:  core.HookSync,
		Handler: func(ctx *core.EventContext) error {
			captured = ctx.Extra
			return nil
		},
	})

	ctx := analysisContext("live/test",
		core.AnalysisEvent{Type: "transcript", Text: "first", StartMS: 0, EndMS: 1000, Confidence: 0.8},
		core.AnalysisEvent{Type: "transcript", Text: "second", StartMS: 1000, EndMS: 2000},
		core.AnalysisEvent{Type: "scene", Text: "ignored", StartMS: 0, EndMS: 1000},
	)
	if err := m.onAnalysisResult(ctx); err != nil {
		t.Fatal(err)
	}
	if captured == nil {
		t.Fatal("no transcript event emitted")
	}
	if count, ok := captured["segments"].(int); !ok || count != 2 {
		t.Fatalf("segments count = %v", captured["segments"])
	}
	segments, ok := captured["transcript_segments"].([]core.TranscriptSegment)
	if !ok || len(segments) != 2 || segments[0].Text != "first" || segments[1].Text != "second" {
		t.Fatalf("transcript_segments = %v", captured["transcript_segments"])
	}
}

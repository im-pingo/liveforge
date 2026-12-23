package moderation

import (
	"bytes"
	"sync/atomic"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

type actionTestPublisher struct {
	id     string
	info   *avframe.MediaInfo
	closed atomic.Bool
}

func (p *actionTestPublisher) ID() string { return p.id }
func (p *actionTestPublisher) MediaInfo() *avframe.MediaInfo {
	return p.info
}
func (p *actionTestPublisher) Close() error { p.closed.Store(true); return nil }

func actionMediaInfo() *avframe.MediaInfo {
	return &avframe.MediaInfo{VideoCodec: avframe.CodecH264, AudioCodec: avframe.CodecG711A}
}

func newActionServer(t *testing.T, delayMS int) *core.Server {
	t.Helper()
	cfg := config.Defaults()
	cfg.Stream.DelayMS = delayMS
	cfg.Stream.RingBufferSize = 512
	cfg.Stream.GOPCache = false
	return core.NewServer(cfg)
}

func newSlateActionServer(t *testing.T) *core.Server {
	t.Helper()
	cfg := config.Defaults()
	cfg.Stream.RingBufferSize = 512
	cfg.Stream.GOPCache = true
	cfg.Stream.GOPCacheNum = 4
	return core.NewServer(cfg)
}

func startActionStream(t *testing.T, server *core.Server, key, pubID string) (*core.Stream, *actionTestPublisher) {
	t.Helper()
	stream, err := server.StreamHub().GetOrCreate(key)
	if err != nil {
		t.Fatal(err)
	}
	pub := &actionTestPublisher{id: pubID, info: actionMediaInfo()}
	if err := stream.SetPublisher(pub); err != nil {
		t.Fatal(err)
	}
	if !stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0, []byte("sps"))) {
		t.Fatal("sequence header rejected")
	}
	if !stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 0, 0, []byte("key"))) {
		t.Fatal("keyframe rejected")
	}
	return stream, pub
}

func writeActionVideo(stream *core.Stream, frameType avframe.FrameType, dts int64) {
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, frameType, dts, dts, []byte("v")))
}

func writeActionAudio(stream *core.Stream, dts int64) {
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecG711A, avframe.FrameTypeInterframe, dts, dts, []byte{0x11, 0x22}))
}

func readViewerFrames(stream *core.Stream) []*avframe.AVFrame {
	snapshot := stream.ViewerSnapshot()
	reader := stream.ViewerReaderAt(snapshot.GenerationStartCursor)
	defer reader.Close()
	var frames []*avframe.AVFrame
	for {
		result := reader.TryReadResult()
		if !result.OK {
			break
		}
		frames = append(frames, result.Value)
	}
	return frames
}

func TestModerationMuteActionReplacesViewerAudio(t *testing.T) {
	server := newActionServer(t, 1000)
	stream, _ := startActionStream(t, server, "live/test", "pub-1")
	for dts := int64(100); dts <= 4000; dts += 100 {
		writeActionVideo(stream, avframe.FrameTypeInterframe, dts)
		writeActionAudio(stream, dts)
	}

	cfg := moderationTestConfig()
	cfg.Cooldown = 0
	cfg.Rules = []config.ModerationRule{{Type: "moderation", Label: "nsfw", MinScore: 0.8, Action: "mute"}}
	m := newTestModule(server, cfg)

	startup := stream.StartupSnapshot()
	runAnalysis(t, m, &core.EventContext{
		StreamKey:           "live/test",
		PublisherID:         "pub-1",
		PublisherGeneration: startup.Generation,
		Extra: map[string]any{"events": []core.AnalysisEvent{{
			Type: "moderation", Labels: []string{"nsfw"}, Confidence: 0.95,
			StartMS: 2000, EndMS: 2100,
		}}},
	})

	if got := stream.OutputDirectiveCount(); got != 1 {
		t.Fatalf("output directives = %d, want 1", got)
	}
	hits := m.hits.list("", "", 0)
	if len(hits) != 1 || !hits[0].Applied || hits[0].Action != "mute" || hits[0].WindowStartMS != 2000 || hits[0].WindowEndMS != 2100 {
		t.Fatalf("hit = %+v", hits)
	}
	if status := m.status(); status.Mutes != 1 {
		t.Fatalf("mutes = %d, want 1", status.Mutes)
	}

	frames := readViewerFrames(stream)
	seenMuted := 0
	for _, frame := range frames {
		if frame.MediaType != avframe.MediaTypeAudio || frame.DTS < 2000 || frame.DTS >= 2100 {
			continue
		}
		seenMuted++
		if !bytes.Equal(frame.Payload, []byte{0xD5, 0xD5}) {
			t.Fatalf("audio at %d not muted: %x", frame.DTS, frame.Payload)
		}
	}
	if seenMuted == 0 {
		t.Fatal("viewer output did not contain the muted window")
	}
	for _, frame := range frames {
		if frame.MediaType == avframe.MediaTypeAudio && frame.DTS < 2000 && bytes.Equal(frame.Payload, []byte{0xD5, 0xD5}) {
			t.Fatalf("audio at %d muted outside the directive window", frame.DTS)
		}
	}
}

func TestModerationCutActionDropsUntilNextKeyframe(t *testing.T) {
	server := newActionServer(t, 1000)
	stream, _ := startActionStream(t, server, "live/test", "pub-1")
	for dts := int64(100); dts <= 4000; dts += 100 {
		frameType := avframe.FrameTypeInterframe
		if dts == 2100 {
			frameType = avframe.FrameTypeKeyframe
		}
		writeActionVideo(stream, frameType, dts)
	}

	cfg := moderationTestConfig()
	cfg.Cooldown = 0
	cfg.Rules = []config.ModerationRule{{Type: "moderation", Action: "cut"}}
	m := newTestModule(server, cfg)

	startup := stream.StartupSnapshot()
	runAnalysis(t, m, &core.EventContext{
		StreamKey:           "live/test",
		PublisherID:         "pub-1",
		PublisherGeneration: startup.Generation,
		Extra: map[string]any{"events": []core.AnalysisEvent{{
			Type: "moderation", Confidence: 0.9, StartMS: 2000, EndMS: 2050,
		}}},
	})

	if status := m.status(); status.Cuts != 1 {
		t.Fatalf("cuts = %d, want 1", status.Cuts)
	}
	frames := readViewerFrames(stream)
	videoDTS := make(map[int64]bool)
	for _, frame := range frames {
		if frame.MediaType.IsVideo() {
			videoDTS[frame.DTS] = true
		}
	}
	if videoDTS[2000] {
		t.Fatal("video frame at the cut window start was delivered")
	}
	if !videoDTS[2100] {
		t.Fatal("resuming keyframe at 2100 was not delivered")
	}
	if !videoDTS[1900] || !videoDTS[2200] {
		t.Fatal("frames outside the cut window were dropped")
	}
}

func TestModerationCutActionFallsBackToRuleDuration(t *testing.T) {
	server := newActionServer(t, 1000)
	stream, _ := startActionStream(t, server, "live/test", "pub-1")
	for dts := int64(100); dts <= 4000; dts += 100 {
		writeActionVideo(stream, avframe.FrameTypeInterframe, dts)
	}

	cfg := moderationTestConfig()
	cfg.Cooldown = 0
	cfg.Rules = []config.ModerationRule{{Type: "moderation", Action: "cut", Duration: 500 * time.Millisecond}}
	m := newTestModule(server, cfg)

	startup := stream.StartupSnapshot()
	runAnalysis(t, m, &core.EventContext{
		StreamKey:           "live/test",
		PublisherID:         "pub-1",
		PublisherGeneration: startup.Generation,
		Extra:               map[string]any{"events": []core.AnalysisEvent{{Type: "moderation", Confidence: 0.9}}},
	})

	hits := m.hits.list("", "", 0)
	if len(hits) != 1 || !hits[0].Applied || hits[0].WindowEndMS-hits[0].WindowStartMS != 500 {
		t.Fatalf("hit = %+v", hits)
	}
}

func TestModerationDirectiveSkipsReplacementPublisher(t *testing.T) {
	server := newActionServer(t, 1000)
	stream, _ := startActionStream(t, server, "live/test", "pub-2")
	for dts := int64(100); dts <= 1000; dts += 100 {
		writeActionVideo(stream, avframe.FrameTypeInterframe, dts)
	}

	cfg := moderationTestConfig()
	cfg.Cooldown = 0
	cfg.Rules = []config.ModerationRule{{Type: "moderation", Action: "mute"}}
	m := newTestModule(server, cfg)

	runAnalysis(t, m, &core.EventContext{
		StreamKey:           "live/test",
		PublisherID:         "pub-1",
		PublisherGeneration: 1,
		Extra:               map[string]any{"events": []core.AnalysisEvent{{Type: "moderation", Confidence: 0.9}}},
	})

	if got := stream.OutputDirectiveCount(); got != 0 {
		t.Fatalf("directive applied to a replacement publisher: %d", got)
	}
	if hits := m.hits.list("", "", 0); len(hits) != 1 || hits[0].Applied {
		t.Fatalf("hit = %+v", hits)
	}
}

func TestModerationSlateActionSwitchesToBackupStream(t *testing.T) {
	server := newSlateActionServer(t)
	target, original := startActionStream(t, server, "live/main", "pub-1")
	for dts := int64(100); dts <= 500; dts += 100 {
		writeActionVideo(target, avframe.FrameTypeInterframe, dts)
	}
	source, _ := startActionStream(t, server, "live/slate", "slate-pub")
	for dts := int64(100); dts <= 3000; dts += 100 {
		writeActionVideo(source, avframe.FrameTypeInterframe, dts)
	}

	cfg := moderationTestConfig()
	cfg.Cooldown = 0
	cfg.SlateStream = "live/slate"
	cfg.SlateDuration = 150 * time.Millisecond
	cfg.Rules = []config.ModerationRule{{Type: "moderation", Action: "slate"}}
	m := newTestModule(server, cfg)

	startup := target.StartupSnapshot()
	runAnalysis(t, m, &core.EventContext{
		StreamKey:           "live/main",
		PublisherID:         "pub-1",
		PublisherGeneration: startup.Generation,
		Extra:               map[string]any{"events": []core.AnalysisEvent{{Type: "moderation", Confidence: 0.9}}},
	})

	if !original.closed.Load() {
		t.Fatal("original publisher was not closed by the slate action")
	}
	pub := target.Publisher()
	if pub == nil {
		t.Fatal("slate publisher was not attached")
	}
	if pub.ID() == "pub-1" || pub.ID() == "" {
		t.Fatalf("unexpected slate publisher ID %q", pub.ID())
	}
	hits := m.hits.list("", "", 0)
	if len(hits) != 1 || !hits[0].Applied || hits[0].Action != "slate" || hits[0].SlateStream != "live/slate" {
		t.Fatalf("hit = %+v", hits)
	}
	if status := m.status(); status.Slates != 1 {
		t.Fatalf("slates = %d, want 1", status.Slates)
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		snapshot := target.ViewerSnapshot()
		if snapshot.Ready && snapshot.Generation == startup.Generation+1 {
			reader := target.ViewerReaderAt(snapshot.GenerationStartCursor)
			lastDTS := int64(-1)
			for {
				result := reader.TryReadResult()
				if !result.OK {
					break
				}
				if result.Value.MediaType.IsVideo() && result.Value.FrameType != avframe.FrameTypeSequenceHeader {
					lastDTS = result.Value.DTS
				}
			}
			reader.Close()
			if lastDTS > 500 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("slate publisher did not write rebased frames")
		}
		time.Sleep(10 * time.Millisecond)
	}

	deadline = time.Now().Add(2 * time.Second)
	for target.Publisher() != nil {
		if time.Now().After(deadline) {
			t.Fatal("slate publisher did not end after slate_duration")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestModerationSlateActionRequiresReadyBackup(t *testing.T) {
	server := newActionServer(t, 0)
	target, original := startActionStream(t, server, "live/main", "pub-1")

	cfg := moderationTestConfig()
	cfg.Cooldown = 0
	cfg.SlateStream = "live/missing"
	cfg.Rules = []config.ModerationRule{{Type: "moderation", Action: "slate"}}
	m := newTestModule(server, cfg)

	startup := target.StartupSnapshot()
	runAnalysis(t, m, &core.EventContext{
		StreamKey:           "live/main",
		PublisherID:         "pub-1",
		PublisherGeneration: startup.Generation,
		Extra:               map[string]any{"events": []core.AnalysisEvent{{Type: "moderation", Confidence: 0.9}}},
	})

	if original.closed.Load() {
		t.Fatal("publisher was kicked even though the slate source was unavailable")
	}
	if target.Publisher() != original {
		t.Fatal("target publisher changed without a slate source")
	}
	if hits := m.hits.list("", "", 0); len(hits) != 1 || hits[0].Applied {
		t.Fatalf("hit = %+v", hits)
	}
	if status := m.status(); status.Slates != 0 || status.Kicks != 0 {
		t.Fatalf("status = %+v", status)
	}
}

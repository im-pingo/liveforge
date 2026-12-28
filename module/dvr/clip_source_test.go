package dvr

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

//nolint:gosec // G115: the fixed SPS and PPS lengths fit the record's 16-bit length fields.
func clipTestAVCConfig() []byte {
	sps := []byte{0x67, 0x42, 0x00, 0x1E, 0x95, 0xA8, 0x14, 0x01}
	pps := []byte{0x68, 0xCE, 0x3C, 0x80}
	record := []byte{0x01, sps[1], sps[2], sps[3], 0xFF, 0xE1,
		byte(len(sps) >> 8), byte(len(sps))}
	record = append(record, sps...)
	record = append(record, 0x01, byte(len(pps)>>8), byte(len(pps)))
	return append(record, pps...)
}

func TestDVRClipSegmentsExposesRetainedSegments(t *testing.T) {
	dir := t.TempDir()
	bus := core.NewEventBus()
	hub := core.NewStreamHub(config.StreamConfig{RingBufferSize: 256}, config.LimitsConfig{}, bus)
	stream, err := hub.GetOrCreate("live/dvr-clip")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DVRConfig{
		Enabled:         true,
		Path:            filepath.Join(dir, "{stream_key}"),
		Window:          2 * time.Hour,
		SegmentDuration: 100 * time.Millisecond,
		CleanupInterval: 30 * time.Second,
	}
	session, err := NewSession("live/dvr-clip", stream, cfg, nil, 0)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}

	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		session.Run()
	}()

	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264,
		avframe.FrameTypeSequenceHeader, 0, 0, clipTestAVCConfig()))
	for i := 0; i < 4; i++ {
		dts := int64(i * 200)
		stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264,
			avframe.FrameTypeKeyframe, dts, dts, []byte{0x00, 0x00, 0x00, 0x02, 0x65, 0x88}))
		stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264,
			avframe.FrameTypeInterframe, dts+40, dts+40, []byte{0x00, 0x00, 0x00, 0x02, 0x41, 0x9A}))
	}
	deadline := time.Now().Add(2 * time.Second)
	for session.Index().Len() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	session.Stop()
	<-runDone

	module := NewModule()
	module.sessions["live/dvr-clip"] = session

	segments, found := module.DVRClipSegments("live/dvr-clip")
	if !found {
		t.Fatal("DVRClipSegments did not find the session")
	}
	if len(segments) < 2 {
		t.Fatalf("segments = %d, want at least 2", len(segments))
	}
	for _, seg := range segments {
		if seg.Path == "" || seg.StartDTS < 0 || seg.DurationMS <= 0 || seg.Size <= 0 {
			t.Fatalf("unexpected segment: %+v", seg)
		}
		if seg.StartTime.Location() != time.UTC {
			t.Fatalf("segment start time is not UTC: %v", seg.StartTime)
		}
		if _, err := os.Stat(seg.Path); err != nil {
			t.Fatalf("segment file missing: %v", err)
		}
	}

	if missing, ok := module.DVRClipSegments("live/unknown"); ok || len(missing) != 0 {
		t.Fatalf("DVRClipSegments(unknown) = %v, %v; want nil, false", missing, ok)
	}
}

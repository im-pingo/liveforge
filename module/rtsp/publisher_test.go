package rtsp

import (
	"testing"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
	pkgrtp "github.com/im-pingo/liveforge/pkg/rtp"
	pionrtp "github.com/pion/rtp/v2"
)

func TestRTSPPublisherInterface(t *testing.T) {
	// Verify compile-time interface compliance
	var _ core.Publisher = (*RTSPPublisher)(nil)
}

func TestRTSPPublisherReceiverReportUsesSourceAndExtendedSequence(t *testing.T) {
	info := &avframe.MediaInfo{VideoCodec: avframe.CodecH264, AudioCodec: avframe.CodecG711A, SampleRate: 8000}
	stream := core.NewStream("live/rr", config.StreamConfig{RingBufferSize: 16}, config.LimitsConfig{}, core.NewEventBus())
	pub, err := NewRTSPPublisher("rr", info, stream, PTMap{96: avframe.CodecH264, 8: avframe.CodecG711A})
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.SetPublisher(pub); err != nil {
		t.Fatal(err)
	}
	for _, pkt := range []*pionrtp.Packet{
		{Header: pionrtp.Header{PayloadType: 96, SSRC: 0x12345678, SequenceNumber: 65535, Timestamp: 90000, Marker: true}, Payload: []byte{0x65, 0xaa}},
		{Header: pionrtp.Header{PayloadType: 8, SSRC: 0x87654321, SequenceNumber: 20, Timestamp: 8000}, Payload: []byte{0x12}},
		{Header: pionrtp.Header{PayloadType: 96, SSRC: 0x12345678, SequenceNumber: 0, Timestamp: 99000, Marker: true}, Payload: []byte{0x41, 0xbb}},
	} {
		if err := pub.FeedRTP(pkt); err != nil {
			t.Fatal(err)
		}
	}
	reports := pub.receptionReports(avframe.CodecH264)
	if len(reports) != 1 || reports[0].SSRC != 0x12345678 || reports[0].HighestSeq != 65536 {
		t.Fatalf("video reception reports = %+v", reports)
	}
	reports = pub.receptionReports(avframe.CodecG711A)
	if len(reports) != 1 || reports[0].SSRC != 0x87654321 || reports[0].HighestSeq != 20 {
		t.Fatalf("audio reception reports = %+v", reports)
	}
}

func TestRTSPPublisherIDAndMediaInfo(t *testing.T) {
	info := &avframe.MediaInfo{VideoCodec: avframe.CodecH264}
	// Pass nil stream — just testing metadata methods
	pub := &RTSPPublisher{
		id:            "test-pub",
		mediaInfo:     info,
		depacketizers: make(map[uint8]pkgrtp.Depacketizer),
	}
	if pub.ID() != "test-pub" {
		t.Errorf("ID = %q", pub.ID())
	}
	if pub.MediaInfo().VideoCodec != avframe.CodecH264 {
		t.Errorf("VideoCodec = %v", pub.MediaInfo().VideoCodec)
	}
}

func TestRTSPPublisherClose(t *testing.T) {
	pub := &RTSPPublisher{
		depacketizers: make(map[uint8]pkgrtp.Depacketizer),
	}
	if err := pub.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// A kicked publisher must reject later packets so its ingress loop can stop.
	pkt := &pionrtp.Packet{Header: pionrtp.Header{PayloadType: 96}}
	if err := pub.FeedRTP(pkt); err == nil {
		t.Fatal("FeedRTP after close succeeded, want stale publisher error")
	}
}

func TestRTSPPublisherUnknownPT(t *testing.T) {
	pub := &RTSPPublisher{
		depacketizers: make(map[uint8]pkgrtp.Depacketizer),
	}
	// Unknown payload type should be silently skipped
	pkt := &pionrtp.Packet{Header: pionrtp.Header{PayloadType: 200}, Payload: []byte{0x01}}
	if err := pub.FeedRTP(pkt); err != nil {
		t.Fatalf("FeedRTP unknown PT: %v", err)
	}
}

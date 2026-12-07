package rtsp

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
	pionrtp "github.com/pion/rtp/v2"
)

func TestRTSPPublisherIndependentAudioVideoClocks(t *testing.T) {
	stream := core.NewStream("live/track-clocks", config.StreamConfig{RingBufferSize: 16}, config.LimitsConfig{}, core.NewEventBus())
	pub, err := NewRTSPPublisher("track-clocks", &avframe.MediaInfo{VideoCodec: avframe.CodecH264, AudioCodec: avframe.CodecOpus}, stream, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	if err := stream.SetPublisher(pub); err != nil {
		t.Fatal(err)
	}
	reader := stream.RingBuffer().NewReader()
	for _, tc := range []struct {
		pt   uint8
		ts   uint32
		want int64
	}{
		{96, 900000, 0}, {111, 5000, 0}, {96, 903000, 33}, {111, 5960, 20},
	} {
		pkt := rtspVideoPacket(1, tc.ts, true, 0x65, 1)
		pkt.PayloadType = tc.pt
		if tc.want != 0 {
			pkt.SequenceNumber = 2
		}
		if err := pub.FeedRTP(pkt); err != nil {
			t.Fatal(err)
		}
		frame, ok := reader.TryRead()
		if !ok || frame.DTS != tc.want || frame.PTS != tc.want {
			t.Fatalf("PT %d clock: frame=%v want DTS/PTS=%d", tc.pt, frame, tc.want)
		}
	}
	// Audio Marker indicates a talkspurt, not the end of each audio sample.
	pkt := rtspVideoPacket(3, 6920, false, 0xf8, 0xff, 0xfe)
	pkt.PayloadType = 111
	if err := pub.FeedRTP(pkt); err != nil {
		t.Fatal(err)
	}
	if frame, ok := reader.TryRead(); !ok || frame.MediaType != avframe.MediaTypeAudio || frame.DTS != 40 {
		t.Fatalf("unmarked audio sample was not delivered at 40ms: %v", frame)
	}
}

// rtspAACPacket builds an RFC 3640 AAC-hbr RTP packet with one AU header per
// access unit, the layout ffmpeg emits unless -muxdelay 0 is set.
func rtspAACPacket(seq uint16, ts uint32, aus ...[]byte) *pionrtp.Packet {
	headerBits := 16 * len(aus)
	if headerBits <= 0 || headerBits > math.MaxUint16 {
		panic("rtspAACPacket: invalid AU count")
	}
	headers := make([]byte, 2*len(aus))
	payload := make([]byte, 2, 2+len(headers))
	binary.BigEndian.PutUint16(payload, uint16(headerBits))
	for i, au := range aus {
		sizeBits := len(au) << 3
		if len(au) == 0 || sizeBits > math.MaxUint16 {
			panic("rtspAACPacket: invalid AU size")
		}
		binary.BigEndian.PutUint16(headers[2*i:], uint16(sizeBits))
	}
	payload = append(payload, headers...)
	for _, au := range aus {
		payload = append(payload, au...)
	}
	return &pionrtp.Packet{
		Header:  pionrtp.Header{Version: 2, PayloadType: 101, SequenceNumber: seq, Timestamp: ts, SSRC: 7, Marker: true},
		Payload: payload,
	}
}

func TestRTSPPublisherSplitsMultiAUAACPackets(t *testing.T) {
	info := &avframe.MediaInfo{VideoCodec: avframe.CodecH264, AudioCodec: avframe.CodecAAC, SampleRate: 48000}
	stream := core.NewStream("live/aac-multi-au", config.StreamConfig{RingBufferSize: 32}, config.LimitsConfig{}, core.NewEventBus())
	pub, err := NewRTSPPublisher("aac-multi-au", info, stream, PTMap{101: avframe.CodecAAC})
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	if err := stream.SetPublisher(pub); err != nil {
		t.Fatal(err)
	}
	reader := stream.RingBuffer().NewReader()

	aus := [][]byte{
		{0x21, 0x10, 0x05},
		bytes.Repeat([]byte{0xaa}, 400),
		{0x01},
		bytes.Repeat([]byte{0x5c}, 300),
		{0xf8, 0x00},
		bytes.Repeat([]byte{0x33}, 255),
		{0x00, 0x11, 0x22, 0x33},
	}
	const base = uint32(48000)
	if err := pub.FeedRTP(rtspAACPacket(1, base, aus...)); err != nil {
		t.Fatal(err)
	}
	// 7 AUs of 1024 samples at 48 kHz: 0, 21.3, 42.7, ... ms.
	for i, au := range aus {
		frame, ok := reader.TryRead()
		if !ok {
			t.Fatalf("AU %d was not published", i)
		}
		want := int64(i*1024) * 1000 / 48000
		if frame.DTS != want || frame.PTS != want {
			t.Fatalf("AU %d DTS/PTS: got %d/%d, want %d", i, frame.DTS, frame.PTS, want)
		}
		if !bytes.Equal(frame.Payload, au) {
			t.Fatalf("AU %d payload corrupted", i)
		}
	}

	// The next packet continues where the last AU left off.
	next := base + 7*1024
	if err := pub.FeedRTP(rtspAACPacket(2, next, []byte{9, 9, 9})); err != nil {
		t.Fatal(err)
	}
	frame, ok := reader.TryRead()
	if !ok {
		t.Fatal("follow-up AU was not published")
	}
	if want := int64(next-base) * 1000 / 48000; frame.DTS != want {
		t.Fatalf("follow-up DTS: got %d, want %d", frame.DTS, want)
	}
}

func TestRTSPPublisherAbsorbsTimestampRewind(t *testing.T) {
	info := &avframe.MediaInfo{VideoCodec: avframe.CodecH264, AudioCodec: avframe.CodecAAC, SampleRate: 48000}
	stream := core.NewStream("live/aac-rewind", config.StreamConfig{RingBufferSize: 16}, config.LimitsConfig{}, core.NewEventBus())
	pub, err := NewRTSPPublisher("aac-rewind", info, stream, PTMap{101: avframe.CodecAAC})
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	if err := stream.SetPublisher(pub); err != nil {
		t.Fatal(err)
	}
	reader := stream.RingBuffer().NewReader()

	feed := func(seq uint16, ts uint32) int64 {
		t.Helper()
		if err := pub.FeedRTP(rtspAACPacket(seq, ts, []byte{0x21, 0x10, 0x05})); err != nil {
			t.Fatal(err)
		}
		frame, ok := reader.TryRead()
		if !ok {
			t.Fatalf("timestamp %d was not published", ts)
		}
		return frame.DTS
	}
	if got := feed(1, 58000); got != 0 {
		t.Fatalf("first DTS = %d, want 0", got)
	}
	if got := feed(2, 50000); got != 0 {
		t.Fatalf("rewound packet DTS = %d, want clock held at 0", got)
	}
	if got := feed(3, 51024); got != 21 {
		t.Fatalf("post-rewind DTS = %d, want 21", got)
	}
}

package rtp

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"

	"github.com/im-pingo/liveforge/pkg/avframe"
	pionrtp "github.com/pion/rtp/v2"
)

// aacHBRPacket builds an RFC 3640 AAC-hbr packet carrying one AU header per
// access unit, matching what ffmpeg emits without -muxdelay 0.
func aacHBRPacket(t *testing.T, timestamp uint32, aus ...[]byte) *pionrtp.Packet {
	t.Helper()
	headerBits := 16 * len(aus)
	if headerBits <= 0 || headerBits > math.MaxUint16 {
		t.Fatalf("invalid test AU count %d", len(aus))
		return nil
	}
	headers := make([]byte, 2*len(aus))
	payload := make([]byte, 2, 2+len(headers))
	binary.BigEndian.PutUint16(payload, uint16(headerBits))
	for i, au := range aus {
		sizeBits := len(au) << 3
		if len(au) == 0 || sizeBits > math.MaxUint16 {
			t.Fatalf("invalid test AU %d size %d", i, len(au))
			return nil
		}
		binary.BigEndian.PutUint16(headers[2*i:], uint16(sizeBits))
	}
	payload = append(payload, headers...)
	for _, au := range aus {
		payload = append(payload, au...)
	}
	return &pionrtp.Packet{
		Header:  pionrtp.Header{Version: 2, Timestamp: timestamp, Marker: true},
		Payload: payload,
	}
}

func TestAACPacketize(t *testing.T) {
	frameData := make([]byte, 400)
	for i := range frameData {
		frameData[i] = byte(i % 256)
	}

	frame := &avframe.AVFrame{
		MediaType: avframe.MediaTypeAudio,
		Codec:     avframe.CodecAAC,
		Payload:   frameData,
	}

	p := &AACPacketizer{}
	pkts, err := p.Packetize(frame, DefaultMTU)
	if err != nil {
		t.Fatalf("Packetize: %v", err)
	}
	if len(pkts) != 1 {
		t.Fatalf("expected 1 packet, got %d", len(pkts))
	}

	pkt := pkts[0]
	if !pkt.Header.Marker {
		t.Error("expected Marker=true")
	}

	// AU-headers-length should be 0x00 0x10 (16 bits).
	if pkt.Payload[0] != 0x00 || pkt.Payload[1] != 0x10 {
		t.Errorf("AU-headers-length: got [0x%02x 0x%02x], want [0x00 0x10]", pkt.Payload[0], pkt.Payload[1])
	}

	// Total payload: 2 (AU-headers-length) + 2 (AU-header) + 400 (data) = 404
	expectedSize := 4 + len(frameData)
	if len(pkt.Payload) != expectedSize {
		t.Errorf("payload size: got %d, want %d", len(pkt.Payload), expectedSize)
	}
}

func TestAACDepacketizeRoundTrip(t *testing.T) {
	frameData := make([]byte, 400)
	for i := range frameData {
		frameData[i] = byte(i % 256)
	}

	frame := &avframe.AVFrame{
		MediaType: avframe.MediaTypeAudio,
		Codec:     avframe.CodecAAC,
		Payload:   frameData,
	}

	p := &AACPacketizer{}
	pkts, err := p.Packetize(frame, DefaultMTU)
	if err != nil {
		t.Fatalf("Packetize: %v", err)
	}

	d := &AACDepacketizer{}
	result, err := d.Depacketize(pkts[0])
	if err != nil {
		t.Fatalf("Depacketize: %v", err)
	}

	if !bytes.Equal(result.Payload, frameData) {
		t.Error("round-trip payload mismatch")
	}
	if result.Codec != avframe.CodecAAC {
		t.Errorf("codec: got %v, want CodecAAC", result.Codec)
	}
}

func TestAACDepacketizeRejectsInvalidAU(t *testing.T) {
	for _, payload := range [][]byte{
		{0, 16, 0, 0},        // zero-sized AU
		{0, 16, 0, 16, 0xaa}, // size declares two bytes, payload has one
		{0, 0, 0xaa},         // no AU header
	} {
		if frame, err := (&AACDepacketizer{}).Depacketize(&pionrtp.Packet{Payload: payload}); err == nil || frame != nil {
			t.Fatalf("accepted invalid AAC AU %x: frame=%v error=%v", payload, frame, err)
		}
	}
}

func TestAACPacketizeRejectsOversizedAU(t *testing.T) {
	frame := &avframe.AVFrame{MediaType: avframe.MediaTypeAudio, Codec: avframe.CodecAAC, Payload: make([]byte, 8192)}
	if packets, err := (&AACPacketizer{}).Packetize(frame, DefaultMTU); err == nil || len(packets) != 0 {
		t.Fatalf("accepted oversized AAC AU: packets=%d error=%v", len(packets), err)
	}
}

func TestAACDepacketizeFramesSplitsAccessUnits(t *testing.T) {
	d := &AACDepacketizer{}
	if _, ok := interface{}(d).(MultiFrameDepacketizer); !ok {
		t.Fatal("AACDepacketizer must implement MultiFrameDepacketizer")
	}
	timed, ok := interface{}(d).(FrameTimedDepacketizer)
	if !ok {
		t.Fatal("AACDepacketizer must implement FrameTimedDepacketizer")
	}

	aus := [][]byte{
		{0x21, 0x10, 0x05},
		bytes.Repeat([]byte{0xaa}, 400),
		{0x01},
		bytes.Repeat([]byte{0x5c}, 1024),
		{0xf8, 0x00},
		bytes.Repeat([]byte{0x33}, 255),
		{0x00, 0x11, 0x22, 0x33},
	}
	pkt := aacHBRPacket(t, 9000, aus...)

	frames, err := d.DepacketizeFrames(pkt)
	if err != nil {
		t.Fatalf("DepacketizeFrames: %v", err)
	}
	if len(frames) != len(aus) {
		t.Fatalf("frames: got %d, want %d", len(frames), len(aus))
	}
	for i, frame := range frames {
		if frame.MediaType != avframe.MediaTypeAudio || frame.Codec != avframe.CodecAAC {
			t.Fatalf("frame %d: media type %v codec %v", i, frame.MediaType, frame.Codec)
		}
		if !bytes.Equal(frame.Payload, aus[i]) {
			t.Fatalf("frame %d payload mismatch: got %d bytes, want %d", i, len(frame.Payload), len(aus[i]))
		}
		if got, want := timed.FrameRTPOffset(i), uint32(i*1024); got != want {
			t.Errorf("frame %d RTP offset: got %d, want %d", i, got, want)
		}
		if got, want := FrameTimestamp(d, pkt, i), pkt.Timestamp+uint32(i*1024); got != want {
			t.Errorf("frame %d RTP timestamp: got %d, want %d", i, got, want)
		}
	}

	// Single-AU packets keep the same offset and still depacketize directly.
	single := aacHBRPacket(t, 9000, aus[1])
	frames, err = d.DepacketizeFrames(single)
	if err != nil || len(frames) != 1 || !bytes.Equal(frames[0].Payload, aus[1]) {
		t.Fatalf("single-AU DepacketizeFrames: frames=%d err=%v", len(frames), err)
	}
	if _, err := d.Depacketize(single); err != nil {
		t.Fatalf("single-AU Depacketize: %v", err)
	}
}

func TestAACDepacketizeFramesRejectsMalformedPackets(t *testing.T) {
	tests := map[string][]byte{
		"zero AU headers length":     {0x00, 0x00},
		"partial AU header":          {0x00, 0x08, 0x00, 0x18},
		"truncated AU header table":  {0x00, 0x20, 0x00, 0x18},
		"zero-sized AU":              {0x00, 0x10, 0x00, 0x00},
		"AU overruns payload":        {0x00, 0x10, 0x00, 0x18, 0xaa},
		"trailing bytes after AUs":   {0x00, 0x10, 0x00, 0x08, 0xaa, 0xbb},
		"second AU overruns payload": {0x00, 0x20, 0x00, 0x08, 0x00, 0x20, 0xaa, 0xbb},
		"multi-AU trailing bytes":    {0x00, 0x20, 0x00, 0x08, 0x00, 0x08, 0xaa, 0xbb, 0xcc},
	}
	for name, payload := range tests {
		t.Run(name, func(t *testing.T) {
			frames, err := (&AACDepacketizer{}).DepacketizeFrames(&pionrtp.Packet{Payload: payload})
			if err == nil || frames != nil {
				t.Fatalf("accepted malformed AAC packet: frames=%d error=%v", len(frames), err)
			}
			if frame, err := (&AACDepacketizer{}).Depacketize(&pionrtp.Packet{Payload: payload}); err == nil || frame != nil {
				t.Fatalf("Depacketize accepted malformed AAC packet: frame=%v error=%v", frame, err)
			}
		})
	}
}

func TestAACDepacketizeRejectsMultipleAccessUnits(t *testing.T) {
	pkt := aacHBRPacket(t, 0, []byte{0x21, 0x10, 0x05}, []byte{0x21, 0x10, 0x06})
	frame, err := (&AACDepacketizer{}).Depacketize(pkt)
	if err == nil || frame != nil {
		t.Fatalf("Depacketize silently accepted a multi-AU packet: frame=%v error=%v", frame, err)
	}
}

package rtp

import (
	"encoding/binary"
	"fmt"

	"github.com/im-pingo/liveforge/pkg/avframe"
	pionrtp "github.com/pion/rtp/v2"
)

// AACPacketizer packetizes AAC frames into RTP packets using RFC 3640 AAC-hbr mode.
type AACPacketizer struct{}

// Packetize splits an AAC AVFrame into RTP packets.
//
// RFC 3640 AAC-hbr mode layout:
//
//	[AU-headers-length (2 bytes, value in bits)]
//	[AU-header (2 bytes: 13-bit AU-size | 3-bit AU-Index)]
//	[AAC frame data]
//
// For a single AAC frame the AU-headers-length is 16 (one 16-bit AU-header).
func (p *AACPacketizer) Packetize(frame *avframe.AVFrame, mtu int) ([]*pionrtp.Packet, error) {
	if len(frame.Payload) == 0 {
		return nil, fmt.Errorf("empty AAC frame")
	}

	frameSize := len(frame.Payload)
	if frameSize > 8191 {
		return nil, fmt.Errorf("AAC frame exceeds 13-bit AU size: %d", frameSize)
	}

	// AU-headers-length: number of bits in the AU-headers section.
	// One AU-header is 16 bits, so AU-headers-length = 16 = 0x0010.
	auHeadersLength := uint16(16)

	// AU-header: 13-bit AU-size + 3-bit AU-Index (0 for single frame).
	auHeader := uint16(frameSize << 3)

	payload := make([]byte, 4+frameSize)
	binary.BigEndian.PutUint16(payload[0:2], auHeadersLength)
	binary.BigEndian.PutUint16(payload[2:4], auHeader)
	copy(payload[4:], frame.Payload)

	pkt := &pionrtp.Packet{
		Header: pionrtp.Header{
			Marker: true,
		},
		Payload: payload,
	}

	return []*pionrtp.Packet{pkt}, nil
}

// AACDepacketizer reassembles RTP packets into AAC AVFrames.
type AACDepacketizer struct{}

// aacAUSamples is the number of samples one AAC access unit carries. AAC
// framing is fixed at 1024 samples per raw data block regardless of the RTP
// clock rate, so each access unit advances the RTP timestamp by 1024 ticks.
const aacAUSamples = 1024

// aacMaxAUsPerPacket is the largest AU count a 16-bit AU-headers-length field
// can describe with 16-bit AU headers.
const aacMaxAUsPerPacket = 0xFFFF / 16

// DepacketizeFrames splits an RFC 3640 AAC-hbr packet into one frame per
// access unit. Senders such as ffmpeg aggregate several access units per RTP
// packet unless configured with -muxdelay 0; each one becomes its own frame,
// and FrameRTPOffset reports the RTP-clock offset of every frame.
func (d *AACDepacketizer) DepacketizeFrames(pkt *pionrtp.Packet) ([]*avframe.AVFrame, error) {
	payload := pkt.Payload
	if len(payload) < 4 {
		return nil, fmt.Errorf("AAC RTP payload too short: %d bytes", len(payload))
	}

	auHeadersLengthBits := binary.BigEndian.Uint16(payload[0:2])
	if auHeadersLengthBits == 0 || auHeadersLengthBits%16 != 0 {
		return nil, fmt.Errorf("invalid AAC AU headers length: %d bits", auHeadersLengthBits)
	}
	auCount := int(auHeadersLengthBits) / 16
	headersEnd := 2 + int(auHeadersLengthBits)/8
	if headersEnd > len(payload) {
		return nil, fmt.Errorf("AAC AU headers truncated: need %d bytes, payload %d", headersEnd, len(payload))
	}

	frames := make([]*avframe.AVFrame, 0, auCount)
	offset := headersEnd
	for i := 0; i < auCount; i++ {
		auSize := int(binary.BigEndian.Uint16(payload[2+2*i:4+2*i]) >> 3)
		if auSize == 0 {
			return nil, fmt.Errorf("AAC AU %d has zero size", i)
		}
		if offset+auSize > len(payload) {
			return nil, fmt.Errorf("AAC AU %d truncated: declared %d bytes, %d available", i, auSize, len(payload)-offset)
		}
		data := make([]byte, auSize)
		copy(data, payload[offset:offset+auSize])
		frames = append(frames, &avframe.AVFrame{
			MediaType: avframe.MediaTypeAudio,
			Codec:     avframe.CodecAAC,
			Payload:   data,
		})
		offset += auSize
	}
	if offset != len(payload) {
		return nil, fmt.Errorf("AAC packet has %d trailing bytes after %d AU(s)", len(payload)-offset, auCount)
	}

	return frames, nil
}

// FrameRTPOffset implements FrameTimedDepacketizer.
// Indices outside the access units a packet can carry report offset 0.
func (d *AACDepacketizer) FrameRTPOffset(index int) uint32 {
	if index <= 0 || index > aacMaxAUsPerPacket {
		return 0
	}
	return uint32(index) * aacAUSamples
}

// Depacketize extracts a single AAC access unit from an RTP packet. Packets
// carrying several access units must be consumed through DepacketizeFrames so
// none of them is dropped silently.
func (d *AACDepacketizer) Depacketize(pkt *pionrtp.Packet) (*avframe.AVFrame, error) {
	frames, err := d.DepacketizeFrames(pkt)
	if err != nil {
		return nil, err
	}
	if len(frames) != 1 {
		return nil, fmt.Errorf("AAC packet carries %d access units; use DepacketizeFrames", len(frames))
	}
	return frames[0], nil
}

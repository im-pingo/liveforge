package voiceai

import (
	"encoding/binary"

	"github.com/im-pingo/liveforge/pkg/avframe"
)

// G.711 μ-law and A-law conversion in pure Go. The voice bridge forwards
// PCM16 little-endian to the backend and encodes returned PCM into the codec
// negotiated for the call.

func encodeMuLaw(sample int16) byte {
	const (
		bias = 0x84
		clip = 32635
	)
	sign := byte(0)
	value := int(sample)
	if value < 0 {
		value = -value
		sign = 0x80
	}
	if value > clip {
		value = clip
	}
	value += bias
	exponent := 7
	for mask := 0x4000; exponent > 0 && value&mask == 0; mask >>= 1 {
		exponent--
	}
	mantissa := byte((value >> (exponent + 3)) & 0x0F)
	return ^(sign | byte(exponent<<4) | mantissa) //nolint:gosec // exponent is bounded to 0-7
}

func decodeMuLaw(encoded byte) int16 {
	value := ^encoded
	sign := value & 0x80
	exponent := (value >> 4) & 0x07
	mantissa := value & 0x0F
	sample := ((int(mantissa) << 3) + 0x84) << exponent
	sample -= 0x84
	if sign != 0 {
		return int16(-sample) //nolint:gosec // sample is bounded by the clipping constant
	}
	return int16(sample) //nolint:gosec // sample is bounded by the clipping constant
}

func encodeALaw(sample int16) byte {
	const (
		bias = 0x55
		clip = 32635
	)
	sign := byte(0x00)
	value := int(sample)
	if value >= 0 {
		sign = 0x80
	} else {
		value = -value - 1
	}
	if value > clip {
		value = clip
	}
	if value < 256 {
		return (sign | byte(value>>4)) ^ bias
	}
	exponent := 7
	for mask := 0x4000; exponent > 0 && value&mask == 0; mask >>= 1 {
		exponent--
	}
	mantissa := byte((value >> (exponent + 3)) & 0x0F)
	return (sign | byte(exponent<<4) | mantissa) ^ bias //nolint:gosec // exponent is bounded to 0-7
}

func decodeALaw(encoded byte) int16 {
	value := encoded ^ 0x55
	sign := value & 0x80
	exponent := (value >> 4) & 0x07
	mantissa := value & 0x0F
	var sample int
	if exponent == 0 {
		sample = (int(mantissa) << 4) + 8
	} else {
		sample = ((int(mantissa) << 4) + 0x108) << (exponent - 1)
	}
	if sign != 0 {
		return int16(sample)
	}
	return int16(-sample)
}

// decodeToPCM converts encoded G.711 payload to little-endian PCM16.
func decodeToPCM(codec avframe.CodecType, payload []byte) ([]byte, bool) {
	var decode func(byte) int16
	switch codec {
	case avframe.CodecG711U:
		decode = decodeMuLaw
	case avframe.CodecG711A:
		decode = decodeALaw
	default:
		return nil, false
	}
	pcm := make([]byte, len(payload)*2)
	for i, encoded := range payload {
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(decode(encoded))) //nolint:gosec // PCM16 samples are reinterpreted as raw bytes
	}
	return pcm, true
}

// encodeFromPCM converts little-endian PCM16 to the negotiated G.711 codec.
func encodeFromPCM(codec avframe.CodecType, pcm []byte) ([]byte, bool) {
	if len(pcm) < 2 || len(pcm)%2 != 0 {
		return nil, false
	}
	samples, ok := pcmBytesToSamples(pcm)
	if !ok {
		return nil, false
	}
	return encodeSamples(codec, samples)
}

// encodeSamples converts PCM16 samples to the negotiated G.711 codec.
func encodeSamples(codec avframe.CodecType, samples []int16) ([]byte, bool) {
	if len(samples) == 0 {
		return nil, false
	}
	var encode func(int16) byte
	switch codec {
	case avframe.CodecG711U:
		encode = encodeMuLaw
	case avframe.CodecG711A:
		encode = encodeALaw
	default:
		return nil, false
	}
	out := make([]byte, len(samples))
	for i, sample := range samples {
		out[i] = encode(sample)
	}
	return out, true
}

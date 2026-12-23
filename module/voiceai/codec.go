package voiceai

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/im-pingo/liveforge/pkg/avframe"
)

// ErrCodecUnsupported reports a call codec that this build cannot convert to
// and from the PCM16 stream the voice backend consumes.
var ErrCodecUnsupported = errors.New("voiceai: unsupported call codec")

// errInvalidPCM reports a backend audio chunk that is not whole PCM16 samples.
var errInvalidPCM = errors.New("voiceai: backend audio is not PCM16")

// callDecoder converts call audio payloads into PCM16 little-endian mono at
// the bridge sample rate. For G.711 this is a direct sample conversion when
// the bridge runs at 8 kHz; wider bridge rates resample the decoded samples.
// G.722 and Opus are decoded at their native rate and resampled.
type callDecoder interface {
	Decode(payload []byte) ([]byte, error)
	Close()
}

// callEncoder converts PCM16 little-endian mono at the bridge sample rate into
// payloads for the negotiated call codec. Framed codecs buffer input until a
// whole frame is available and may return several payloads for one chunk.
type callEncoder interface {
	Encode(pcm []byte) ([][]byte, error)
	Close()
}

// g711CallDecoder decodes G.711 with the pure-Go helpers used by the bridge
// before general codec support existed.
type g711CallDecoder struct {
	codec     avframe.CodecType
	resampler *pcmResampler
}

func (d *g711CallDecoder) Decode(payload []byte) ([]byte, error) {
	if len(payload) == 0 {
		return nil, nil
	}
	pcm, ok := decodeToPCM(d.codec, payload)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrCodecUnsupported, d.codec)
	}
	if d.resampler == nil {
		return pcm, nil
	}
	samples, _ := pcmBytesToSamples(pcm)
	return pcmSamplesToBytes(d.resampler.process(samples)), nil
}

func (d *g711CallDecoder) Close() {}

type g711CallEncoder struct {
	codec     avframe.CodecType
	resampler *pcmResampler
}

func (e *g711CallEncoder) Encode(pcm []byte) ([][]byte, error) {
	if len(pcm) == 0 {
		return nil, nil
	}
	samples, ok := pcmBytesToSamples(pcm)
	if !ok {
		return nil, errInvalidPCM
	}
	if e.resampler != nil {
		samples = e.resampler.process(samples)
	}
	if len(samples) == 0 {
		return nil, nil
	}
	payload, ok := encodeSamples(e.codec, samples)
	if !ok {
		return nil, errInvalidPCM
	}
	return [][]byte{payload}, nil
}

func (e *g711CallEncoder) Close() {}

// newG711Decoder returns a pure-Go decoder for G.711 codecs. sampleRate is
// the bridge PCM rate; call audio is always 8 kHz G.711.
func newG711Decoder(codec avframe.CodecType, sampleRate int) (callDecoder, bool) {
	switch codec {
	case avframe.CodecG711U, avframe.CodecG711A:
		decoder := &g711CallDecoder{codec: codec}
		if rate := normalizeSampleRate(sampleRate); rate != voiceSampleRate {
			decoder.resampler = newPCMResampler(voiceSampleRate, rate)
		}
		return decoder, true
	default:
		return nil, false
	}
}

// newG711Encoder returns a pure-Go encoder for G.711 codecs.
func newG711Encoder(codec avframe.CodecType, sampleRate int) (callEncoder, bool) {
	switch codec {
	case avframe.CodecG711U, avframe.CodecG711A:
		encoder := &g711CallEncoder{codec: codec}
		if rate := normalizeSampleRate(sampleRate); rate != voiceSampleRate {
			encoder.resampler = newPCMResampler(rate, voiceSampleRate)
		}
		return encoder, true
	default:
		return nil, false
	}
}

// normalizeSampleRate maps unset or unsupported rates to the 8 kHz default.
func normalizeSampleRate(sampleRate int) int {
	switch sampleRate {
	case 8000, 16000, 24000:
		return sampleRate
	default:
		return voiceSampleRate
	}
}

// pcmBytesToSamples converts little-endian PCM16 bytes to samples.
func pcmBytesToSamples(pcm []byte) ([]int16, bool) {
	if len(pcm)%2 != 0 {
		return nil, false
	}
	samples := make([]int16, len(pcm)/2)
	for i := range samples {
		samples[i] = int16(binary.LittleEndian.Uint16(pcm[i*2:])) //nolint:gosec // raw PCM bytes are reinterpreted as PCM16
	}
	return samples, true
}

// pcmSamplesToBytes converts PCM16 samples to little-endian bytes.
func pcmSamplesToBytes(samples []int16) []byte {
	pcm := make([]byte, len(samples)*2)
	for i, sample := range samples {
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(sample)) //nolint:gosec // PCM16 samples are reinterpreted as raw bytes
	}
	return pcm
}

package analyze

import (
	"encoding/binary"
	"errors"
	"math"

	"github.com/im-pingo/liveforge/pkg/avframe"
)

// errAudioCodecUnsupported reports a stream audio codec this build cannot
// convert to 16 kHz mono PCM.
var errAudioCodecUnsupported = errors.New("audio codec cannot be converted to pcm16k")

// audioTranscoder converts encoded audio frames into 16 kHz mono PCM16LE.
type audioTranscoder interface {
	transcode(payload []byte) ([]byte, error)
	close()
}

// audioCodecToPCM16KSupported reports whether codec can be decoded to 16 kHz
// mono PCM by this build.
func audioCodecToPCM16KSupported(codec avframe.CodecType) bool {
	switch codec {
	case avframe.CodecG711A, avframe.CodecG711U:
		return true
	default:
		return compressedAudioSupported(codec)
	}
}

func newAudioTranscoder(codec avframe.CodecType, info trackInfo) (audioTranscoder, error) {
	switch codec {
	case avframe.CodecG711A, avframe.CodecG711U:
		return &g711Transcoder{codec: codec, resampler: newPCMResampler(8000, pcm16kSampleRate)}, nil
	default:
		return newCompressedAudioTranscoder(codec, info)
	}
}

// g711Transcoder decodes G.711 with pure-Go helpers and resamples the 8 kHz
// result to 16 kHz mono PCM16LE.
type g711Transcoder struct {
	codec     avframe.CodecType
	resampler *pcmResampler
}

func (t *g711Transcoder) transcode(payload []byte) ([]byte, error) {
	if len(payload) == 0 {
		return nil, nil
	}
	samples := make([]int16, len(payload))
	for i, encoded := range payload {
		samples[i] = decodeG711Sample(t.codec, encoded)
	}
	if t.resampler != nil {
		samples = t.resampler.process(samples)
	}
	if len(samples) == 0 {
		return nil, nil
	}
	return pcmSamplesToBytes(samples), nil
}

func (t *g711Transcoder) close() {}

func decodeG711Sample(codec avframe.CodecType, encoded byte) int16 {
	switch codec {
	case avframe.CodecG711U:
		return decodeMuLawSample(encoded)
	case avframe.CodecG711A:
		return decodeALawSample(encoded)
	default:
		return 0
	}
}

func decodeMuLawSample(encoded byte) int16 {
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

func decodeALawSample(encoded byte) int16 {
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

func pcmBytesToSamples(pcm []byte) ([]int16, bool) {
	if len(pcm)%2 != 0 {
		return nil, false
	}
	samples := make([]int16, len(pcm)/2)
	for i := range samples {
		samples[i] = int16(binary.LittleEndian.Uint16(pcm[i*2:]))
	}
	return samples, true
}

func pcmSamplesToBytes(samples []int16) []byte {
	out := make([]byte, len(samples)*2)
	for i, sample := range samples {
		binary.LittleEndian.PutUint16(out[i*2:], uint16(sample))
	}
	return out
}

// pcmResampler converts mono PCM16 between sample rates with linear
// interpolation. It keeps the previous input sample and a fractional phase
// measured over outRate so chunk boundaries stay continuous.
type pcmResampler struct {
	inRate   int
	outRate  int
	prev     int16
	havePrev bool
	pos      int
}

func newPCMResampler(inRate, outRate int) *pcmResampler {
	if inRate <= 0 || outRate <= 0 {
		return nil
	}
	return &pcmResampler{inRate: inRate, outRate: outRate}
}

func (r *pcmResampler) process(samples []int16) []int16 {
	if r == nil || r.inRate == r.outRate {
		return samples
	}
	out := make([]int16, 0, len(samples)*r.outRate/r.inRate+4)
	for _, sample := range samples {
		if !r.havePrev {
			r.prev = sample
			r.havePrev = true
			continue
		}
		for r.pos < r.outRate {
			frac := float64(r.pos) / float64(r.outRate)
			out = append(out, lerpSample(r.prev, sample, frac))
			r.pos += r.inRate
		}
		r.pos -= r.outRate
		r.prev = sample
	}
	return out
}

func lerpSample(a, b int16, frac float64) int16 {
	value := float64(a) + (float64(b)-float64(a))*frac
	if value > math.MaxInt16 {
		return math.MaxInt16
	}
	if value < math.MinInt16 {
		return math.MinInt16
	}
	return int16(math.Round(value))
}

const (
	vadChunkMS         = 20
	vadMinSpeechMS     = 200
	vadHangoverMS      = 300
	vadChunkBytes      = pcm16kSampleRate * vadChunkMS / 1000 * 2
	vadMinSpeechChunks = vadMinSpeechMS / vadChunkMS
	vadHangoverChunks  = vadHangoverMS / vadChunkMS
	vadFloorDB         = -90.0
)

// vadGate is an energy gate over 16 kHz mono PCM16LE. It confirms speech after
// vadMinSpeechMS of loud chunks and keeps speech active through a hangover so
// brief pauses do not split one utterance across windows.
type vadGate struct {
	thresholdDB float64
	carry       []byte
	speechRun   int
	hangover    int
}

func newVADGate(thresholdDB float64) *vadGate {
	return &vadGate{thresholdDB: thresholdDB}
}

// feed consumes PCM16LE and reports whether the stream is in a confirmed
// speech region, including hangover, during the supplied bytes.
func (v *vadGate) feed(pcm []byte) bool {
	if v == nil || len(pcm) == 0 {
		return false
	}
	data := pcm
	if len(v.carry) > 0 {
		data = append(append([]byte(nil), v.carry...), pcm...)
		v.carry = nil
	}
	speech := false
	for len(data) >= vadChunkBytes {
		chunk := data[:vadChunkBytes]
		data = data[vadChunkBytes:]
		if pcmDBFS16(chunk) >= v.thresholdDB {
			v.speechRun++
			v.hangover = vadHangoverChunks
		} else if v.hangover > 0 {
			v.hangover--
		} else {
			v.speechRun = 0
		}
		if v.speechRun >= vadMinSpeechChunks {
			speech = true
		}
	}
	if len(data) > 0 {
		v.carry = append([]byte(nil), data...)
	}
	return speech
}

// pcmDBFS16 returns the RMS level in dBFS of little-endian PCM16 samples.
func pcmDBFS16(pcm []byte) float64 {
	count := len(pcm) / 2
	if count == 0 {
		return vadFloorDB
	}
	var sum float64
	for i := 0; i < count; i++ {
		sample := float64(int16(binary.LittleEndian.Uint16(pcm[i*2:])))
		sum += sample * sample
	}
	rms := math.Sqrt(sum / float64(count))
	if rms <= 0 {
		return vadFloorDB
	}
	db := 20 * math.Log10(rms/32768.0)
	if db < vadFloorDB {
		return vadFloorDB
	}
	return db
}

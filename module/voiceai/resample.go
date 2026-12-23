package voiceai

import (
	"math"
	"strings"

	"github.com/im-pingo/liveforge/config"
)

// pcmResampler converts mono PCM16 between sample rates with linear
// interpolation. It keeps the previous input sample and a fractional phase
// measured over outRate so chunk boundaries stay continuous: the output length
// only loses one sample while the interpolation window warms up.
type pcmResampler struct {
	inRate   int
	outRate  int
	prev     int16
	havePrev bool
	// pos is the numerator of the next output position over outRate, in input
	// samples. Integer arithmetic avoids phase drift on long calls.
	pos int
}

func newPCMResampler(inRate, outRate int) *pcmResampler {
	if inRate <= 0 || outRate <= 0 {
		return nil
	}
	return &pcmResampler{inRate: inRate, outRate: outRate}
}

// process resamples one chunk of mono PCM16 samples. Equal rates return the
// input slice unchanged.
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

// effectiveSampleRate resolves the PCM rate exchanged with the voice backend.
// Twilio Media Streams are always 8 kHz μ-law; the native protocol accepts
// 8, 16, or 24 kHz and falls back to 8 kHz for unset or unsupported values.
func effectiveSampleRate(cfg config.VoiceAIConfig) int {
	if strings.EqualFold(strings.TrimSpace(cfg.Protocol), protocolTwilio) {
		return twilioSampleRate
	}
	switch cfg.SampleRate {
	case 8000, 16000, 24000:
		return cfg.SampleRate
	default:
		return voiceSampleRate
	}
}

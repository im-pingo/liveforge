package voiceai

import (
	"math"
	"testing"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

func TestPCMResamplerSameRatePassesThrough(t *testing.T) {
	samples := []int16{1, -2, 3, -4}
	resampler := newPCMResampler(8000, 8000)
	got := resampler.process(samples)
	if len(got) != len(samples) {
		t.Fatalf("same-rate output = %d samples, want %d", len(got), len(samples))
	}
	for i := range samples {
		if got[i] != samples[i] {
			t.Fatalf("same-rate output[%d] = %d, want %d", i, got[i], samples[i])
		}
	}
}

func TestPCMResamplerUpsamplesStream(t *testing.T) {
	chunk := make([]int16, 160)
	for i := range chunk {
		chunk[i] = int16(10000 * math.Sin(2*math.Pi*440*float64(i)/8000))
	}
	resampler := newPCMResampler(8000, 16000)
	var (
		out   []int16
		sizes []int
	)
	for i := 0; i < 5; i++ {
		resampled := resampler.process(chunk)
		sizes = append(sizes, len(resampled))
		out = append(out, resampled...)
	}
	if sizes[0] != 318 {
		t.Fatalf("first chunk = %d samples, want 318", sizes[0])
	}
	for i := 1; i < len(sizes); i++ {
		if sizes[i] != 320 {
			t.Fatalf("chunk %d = %d samples, want 320", i, sizes[i])
		}
	}
	if len(out) != 318+4*320 {
		t.Fatalf("total = %d samples, want %d", len(out), 318+4*320)
	}
	// The 440 Hz tone over 0.1 s crosses zero about 88 times at 16 kHz.
	crossings := 0
	for i := 1; i < len(out); i++ {
		if (out[i-1] < 0) != (out[i] < 0) {
			crossings++
		}
	}
	if crossings < 80 || crossings > 96 {
		t.Fatalf("zero crossings = %d, want about 88", crossings)
	}
}

func TestPCMResamplerDownsamplesStream(t *testing.T) {
	chunk := make([]int16, 320)
	for i := range chunk {
		chunk[i] = int16(10000 * math.Sin(2*math.Pi*440*float64(i)/16000))
	}
	resampler := newPCMResampler(16000, 8000)
	var out []int16
	for i := 0; i < 5; i++ {
		resampled := resampler.process(chunk)
		if len(resampled) != 160 {
			t.Fatalf("chunk %d = %d samples, want 160", i, len(resampled))
		}
		out = append(out, resampled...)
	}
	if len(out) != 800 {
		t.Fatalf("total = %d samples, want 800", len(out))
	}
	var sum float64
	for _, sample := range out {
		sum += float64(sample) * float64(sample)
	}
	rms := math.Sqrt(sum / float64(len(out)))
	if rms < 6000 || rms > 8000 {
		t.Fatalf("downsampled RMS = %.0f, want about 7071", rms)
	}
}

func TestPCMResamplerUpsamples24k(t *testing.T) {
	chunk := make([]int16, 160)
	for i := range chunk {
		chunk[i] = int16(6000 * math.Sin(2*math.Pi*300*float64(i)/8000))
	}
	resampler := newPCMResampler(8000, 24000)
	first := resampler.process(chunk)
	second := resampler.process(chunk)
	if len(first) != 3*159 {
		t.Fatalf("first chunk = %d samples, want %d", len(first), 3*159)
	}
	if len(second) != 480 {
		t.Fatalf("second chunk = %d samples, want 480", len(second))
	}
}

func TestEffectiveSampleRate(t *testing.T) {
	cases := []struct {
		name string
		cfg  config.VoiceAIConfig
		want int
	}{
		{"default", config.VoiceAIConfig{}, 8000},
		{"16k", config.VoiceAIConfig{SampleRate: 16000}, 16000},
		{"24k", config.VoiceAIConfig{SampleRate: 24000}, 24000},
		{"unsupported rate", config.VoiceAIConfig{SampleRate: 44100}, 8000},
		{"twilio forces 8k", config.VoiceAIConfig{Protocol: "twilio", SampleRate: 24000}, 8000},
		{"twilio case", config.VoiceAIConfig{Protocol: " Twilio "}, 8000},
	}
	for _, tc := range cases {
		if got := effectiveSampleRate(tc.cfg); got != tc.want {
			t.Errorf("%s: effectiveSampleRate = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestG711CallCodecWidebandRoundTrip(t *testing.T) {
	for _, rate := range []int{16000, 24000} {
		t.Run(avframe.CodecG711U.String(), func(t *testing.T) {
			encoder, err := newCallEncoder(avframe.CodecG711U, rate)
			if err != nil {
				t.Fatalf("newCallEncoder: %v", err)
			}
			defer encoder.Close()
			decoder, err := newCallDecoder(avframe.CodecG711U, rate)
			if err != nil {
				t.Fatalf("newCallDecoder: %v", err)
			}
			defer decoder.Close()

			samples := rate / 50 // 20 ms
			pcm := make([]int16, samples)
			for i := range pcm {
				pcm[i] = int16(12000 * math.Sin(2*math.Pi*440*float64(i)/float64(rate)))
			}
			encoded, err := encoder.Encode(pcmSamplesToBytes(pcm))
			if err != nil {
				t.Fatalf("Encode: %v", err)
			}
			if len(encoded) != 1 || len(encoded[0]) != 160 {
				t.Fatalf("payload = %d chunks first %d bytes, want one 160-byte G.711 frame", len(encoded), len(encoded[0]))
			}
			var decoded []byte
			for i := 0; i < 2; i++ {
				frame, decodeErr := decoder.Decode(encoded[0])
				if decodeErr != nil {
					t.Fatalf("Decode: %v", decodeErr)
				}
				decoded = append(decoded, frame...)
			}
			// Two decoded 20 ms frames should hold roughly two frames of PCM at
			// the bridge rate; the interpolation window drops one input sample.
			wantBytes := len(pcm) * 4
			if len(decoded) < wantBytes-8 || len(decoded) > wantBytes {
				t.Fatalf("decoded %d bytes, want about %d", len(decoded), wantBytes)
			}
			if rms := pcmRMS(decoded); rms < 4000 {
				t.Fatalf("decoded RMS = %.0f, want a recognisable tone", rms)
			}
		})
	}
}

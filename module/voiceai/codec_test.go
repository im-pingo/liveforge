package voiceai

import (
	"errors"
	"math"
	"testing"

	"github.com/im-pingo/liveforge/pkg/avframe"
)

// sinePCM renders samples of a mono 16-bit sine wave as little-endian PCM.
func sinePCM(samples int, frequency float64) []byte {
	pcm := make([]int16, samples)
	for i := range pcm {
		pcm[i] = int16(0.5 * math.MaxInt16 * math.Sin(2*math.Pi*frequency*float64(i)/voiceSampleRate))
	}
	return pcmSamplesToBytes(pcm)
}

func pcmRMS(pcm []byte) float64 {
	samples, ok := pcmBytesToSamples(pcm)
	if !ok || len(samples) == 0 {
		return 0
	}
	var sum float64
	for _, sample := range samples {
		sum += float64(sample) * float64(sample)
	}
	return math.Sqrt(sum / float64(len(samples)))
}

func TestG711CallCodecRoundTrip(t *testing.T) {
	for _, codec := range []avframe.CodecType{avframe.CodecG711U, avframe.CodecG711A} {
		t.Run(codec.String(), func(t *testing.T) {
			encoder, err := newCallEncoder(codec, voiceSampleRate)
			if err != nil {
				t.Fatalf("newCallEncoder: %v", err)
			}
			defer encoder.Close()
			decoder, err := newCallDecoder(codec, voiceSampleRate)
			if err != nil {
				t.Fatalf("newCallDecoder: %v", err)
			}
			defer decoder.Close()

			pcm := sinePCM(160, 440)
			payloads, err := encoder.Encode(pcm)
			if err != nil {
				t.Fatalf("Encode: %v", err)
			}
			if len(payloads) != 1 || len(payloads[0]) != len(pcm)/2 {
				t.Fatalf("payloads = %d with sizes %d, want one 20 ms payload", len(payloads), len(payloads[0]))
			}
			decoded, err := decoder.Decode(payloads[0])
			if err != nil {
				t.Fatalf("Decode: %v", err)
			}
			if len(decoded) != len(pcm) {
				t.Fatalf("decoded bytes = %d, want %d", len(decoded), len(pcm))
			}
			if rms := pcmRMS(decoded); rms < 1000 {
				t.Fatalf("decoded RMS = %.0f, want a recognisable tone", rms)
			}
		})
	}
}

func TestCallCodecRejectsOddPCM(t *testing.T) {
	encoder, err := newCallEncoder(avframe.CodecG711U, voiceSampleRate)
	if err != nil {
		t.Fatalf("newCallEncoder: %v", err)
	}
	defer encoder.Close()
	if _, err := encoder.Encode([]byte{0x01}); !errors.Is(err, errInvalidPCM) {
		t.Fatalf("Encode error = %v, want errInvalidPCM", err)
	}
}

func TestCallCodecRejectsUnsupportedCodec(t *testing.T) {
	rejects := func(err error) bool {
		return errors.Is(err, ErrCodecUnsupported)
	}
	if _, err := newCallDecoder(avframe.CodecAAC, voiceSampleRate); !rejects(err) {
		t.Fatalf("newCallDecoder(AAC) error = %v, want ErrCodecUnsupported", err)
	}
	if _, err := newCallEncoder(avframe.CodecAAC, voiceSampleRate); !rejects(err) {
		t.Fatalf("newCallEncoder(AAC) error = %v, want ErrCodecUnsupported", err)
	}
}

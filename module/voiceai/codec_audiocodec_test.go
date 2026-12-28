//go:build audiocodec

package voiceai

import (
	"errors"
	"testing"

	"github.com/im-pingo/liveforge/pkg/avframe"
)

func TestG722CallCodecRoundTrip(t *testing.T) {
	encoder, err := newCallEncoder(avframe.CodecG722, voiceSampleRate)
	if err != nil {
		t.Fatalf("newCallEncoder(G722): %v", err)
	}
	defer encoder.Close()
	decoder, err := newCallDecoder(avframe.CodecG722, voiceSampleRate)
	if err != nil {
		t.Fatalf("newCallDecoder(G722): %v", err)
	}
	defer decoder.Close()

	var (
		payloads [][]byte
		pcmLen   int
	)
	for i := 0; i < 10; i++ {
		pcm := sinePCM(160, 440)
		pcmLen += len(pcm)
		produced, encodeErr := encoder.Encode(pcm)
		if encodeErr != nil {
			t.Fatalf("Encode frame %d: %v", i, encodeErr)
		}
		payloads = append(payloads, produced...)
	}
	if len(payloads) == 0 {
		t.Fatal("G.722 encoder produced no payloads")
	}
	// G.722 packs 8 kHz samples at 8 bits each: one 20 ms packet is 160 bytes.
	if size := len(payloads[0]); size != 160 {
		t.Fatalf("payload size = %d, want 160", size)
	}

	var decoded []byte
	for _, payload := range payloads {
		pcm, decodeErr := decoder.Decode(payload)
		if decodeErr != nil {
			t.Fatalf("Decode: %v", decodeErr)
		}
		decoded = append(decoded, pcm...)
	}
	// The resampler warms up for a few samples; allow 25% slack at the head.
	if len(decoded) < pcmLen*3/4 {
		t.Fatalf("decoded bytes = %d, want close to %d", len(decoded), pcmLen)
	}
	if rms := pcmRMS(decoded); rms < 1000 {
		t.Fatalf("decoded RMS = %.0f, want a recognisable tone", rms)
	}
}

func TestOpusCallCodecRoundTrip(t *testing.T) {
	encoder, err := newCallEncoder(avframe.CodecOpus, voiceSampleRate)
	if err != nil {
		t.Fatalf("newCallEncoder(Opus): %v", err)
	}
	defer encoder.Close()
	decoder, err := newCallDecoder(avframe.CodecOpus, voiceSampleRate)
	if err != nil {
		t.Fatalf("newCallDecoder(Opus): %v", err)
	}
	defer decoder.Close()

	var (
		payloads [][]byte
		pcmLen   int
	)
	for i := 0; i < 10; i++ {
		pcm := sinePCM(160, 440)
		pcmLen += len(pcm)
		produced, encodeErr := encoder.Encode(pcm)
		if encodeErr != nil {
			t.Fatalf("Encode frame %d: %v", i, encodeErr)
		}
		payloads = append(payloads, produced...)
	}
	if len(payloads) == 0 {
		t.Fatal("Opus encoder produced no payloads")
	}

	var decoded []byte
	for _, payload := range payloads {
		pcm, decodeErr := decoder.Decode(payload)
		if decodeErr != nil {
			t.Fatalf("Decode: %v", decodeErr)
		}
		decoded = append(decoded, pcm...)
	}
	if len(decoded) < pcmLen*3/4 {
		t.Fatalf("decoded bytes = %d, want close to %d", len(decoded), pcmLen)
	}
	if rms := pcmRMS(decoded); rms < 1000 {
		t.Fatalf("decoded RMS = %.0f, want a recognisable tone", rms)
	}
}

func TestFFmpegCodecRejectsOddPCM(t *testing.T) {
	encoder, err := newCallEncoder(avframe.CodecOpus, voiceSampleRate)
	if err != nil {
		t.Fatalf("newCallEncoder(Opus): %v", err)
	}
	defer encoder.Close()
	if _, err := encoder.Encode([]byte{0x01}); !errors.Is(err, errInvalidPCM) {
		t.Fatalf("Encode error = %v, want errInvalidPCM", err)
	}
}

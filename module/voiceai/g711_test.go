package voiceai

import (
	"encoding/binary"
	"testing"

	"github.com/im-pingo/liveforge/pkg/avframe"
)

func TestG711KnownVectors(t *testing.T) {
	if got := encodeMuLaw(0); got != 0xFF {
		t.Fatalf("encodeMuLaw(0) = %#x, want 0xff", got)
	}
	if got := decodeMuLaw(0xFF); got != 0 {
		t.Fatalf("decodeMuLaw(0xff) = %d, want 0", got)
	}
	if got := encodeALaw(0); got != 0xD5 {
		t.Fatalf("encodeALaw(0) = %#x, want 0xd5", got)
	}
	if got := decodeALaw(0xD5); got != 8 {
		t.Fatalf("decodeALaw(0xd5) = %d, want 8", got)
	}
}

func TestG711RoundTripStaysWithinQuantizationError(t *testing.T) {
	for _, codec := range []avframe.CodecType{avframe.CodecG711U, avframe.CodecG711A} {
		for _, sample := range []int16{0, 1000, -1000, 12000, -12000, 32767, -32768} {
			pcm := make([]byte, 2)
			binary.LittleEndian.PutUint16(pcm, uint16(sample)) //nolint:gosec // test vector reinterprets the signed sample as raw bytes
			encoded, ok := encodeFromPCM(codec, pcm)
			if !ok || len(encoded) != 1 {
				t.Fatalf("codec %v: encodeFromPCM(%d) = %v, %v", codec, sample, encoded, ok)
			}
			decoded, ok := decodeToPCM(codec, encoded)
			if !ok || len(decoded) != 2 {
				t.Fatalf("codec %v: decodeToPCM(%v) = %v, %v", codec, encoded, decoded, ok)
			}
			got := int(int16(binary.LittleEndian.Uint16(decoded))) //nolint:gosec // decoded PCM is signed
			want := int(sample)
			diff := got - want
			if diff < 0 {
				diff = -diff
			}
			if diff > 4096 {
				t.Fatalf("codec %v: round trip %d -> %d exceeds quantization error", codec, sample, got)
			}
		}
	}
}

func TestG711RejectsUnsupportedInput(t *testing.T) {
	if _, ok := decodeToPCM(avframe.CodecOpus, []byte{1}); ok {
		t.Fatal("decodeToPCM accepted a non-G.711 codec")
	}
	if _, ok := encodeFromPCM(avframe.CodecOpus, []byte{1, 0}); ok {
		t.Fatal("encodeFromPCM accepted a non-G.711 codec")
	}
	if _, ok := encodeFromPCM(avframe.CodecG711U, []byte{1}); ok {
		t.Fatal("encodeFromPCM accepted an odd PCM length")
	}
}

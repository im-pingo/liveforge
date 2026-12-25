//go:build audiocodec

package analyze

import (
	"errors"
	"testing"

	"github.com/im-pingo/liveforge/pkg/audiocodec"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

func TestCompressedAudioSupport(t *testing.T) {
	if audioCodecToPCM16KSupported(avframe.CodecG729) {
		t.Fatal("G729 should not be supported")
	}
	if !audioCodecToPCM16KSupported(avframe.CodecAAC) {
		t.Skip("AAC decoder is unavailable in this FFmpeg build")
	}
	if !audioCodecToPCM16KSupported(avframe.CodecG711U) {
		t.Fatal("G711U should be supported by the pure-Go transcoder")
	}
}

func TestCompressedAudioTranscoderAAC(t *testing.T) {
	if !compressedAudioSupported(avframe.CodecAAC) {
		t.Skip("AAC codec is unavailable in this FFmpeg build")
	}
	encoder, err := audiocodec.Global().NewEncoder(avframe.CodecAAC)
	if err != nil {
		t.Skipf("AAC encoder is unavailable: %v", err)
	}
	defer encoder.Close()
	pcm := &audiocodec.PCMFrame{Samples: make([]int16, 1024*2), SampleRate: 44100, Channels: 2}
	for i := range pcm.Samples {
		if i%2 == 0 {
			pcm.Samples[i] = 12000
		}
	}
	transcoder, err := newAudioTranscoder(avframe.CodecAAC, trackInfo{AudioSequenceHeader: []byte{0x12, 0x10}})
	if err != nil {
		t.Fatalf("newAudioTranscoder(AAC): %v", err)
	}
	defer transcoder.close()

	// The encoder emits priming frames first, so feed a few frames and decode
	// everything it produces.
	var out []byte
	for i := 0; i < 5; i++ {
		payload, err := encoder.Encode(pcm)
		if err != nil {
			t.Skipf("AAC encode is unavailable: %v", err)
		}
		if len(payload) == 0 {
			continue
		}
		decoded, err := transcoder.transcode(payload)
		if err != nil {
			t.Fatalf("transcode AAC: %v", err)
		}
		out = append(out, decoded...)
	}
	if len(out) == 0 || len(out)%2 != 0 {
		t.Fatalf("transcoded PCM length = %d, want non-empty even length", len(out))
	}
	// Five 1024-sample frames at 44.1 kHz are ~116 ms, or ~1850 mono samples at 16 kHz.
	samples := len(out) / 2
	if samples < 800 || samples > 3000 {
		t.Fatalf("transcoded samples = %d, want roughly 1850", samples)
	}
	if db := pcmDBFS16(out); db < -30 || db > 0 {
		t.Fatalf("transcoded level = %v dBFS, want a loud tone", db)
	}
}

func TestCompressedAudioTranscoderUnsupported(t *testing.T) {
	_, err := newAudioTranscoder(avframe.CodecG729, trackInfo{})
	if err == nil || !errors.Is(err, errAudioCodecUnsupported) {
		t.Fatalf("newAudioTranscoder(G729) error = %v, want errAudioCodecUnsupported", err)
	}
}

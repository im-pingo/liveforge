//go:build !audiocodec

package voiceai

import (
	"errors"
	"testing"

	"github.com/im-pingo/liveforge/pkg/avframe"
)

func TestPortableBuildRejectsFFmpegCodecs(t *testing.T) {
	for _, codec := range []avframe.CodecType{avframe.CodecG722, avframe.CodecOpus} {
		if _, err := newCallDecoder(codec, voiceSampleRate); !errors.Is(err, ErrCodecUnsupported) {
			t.Fatalf("newCallDecoder(%s) error = %v, want ErrCodecUnsupported", codec, err)
		}
		if _, err := newCallEncoder(codec, voiceSampleRate); !errors.Is(err, ErrCodecUnsupported) {
			t.Fatalf("newCallEncoder(%s) error = %v, want ErrCodecUnsupported", codec, err)
		}
	}
}

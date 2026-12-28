//go:build !audiocodec

package analyze

import (
	"fmt"

	"github.com/im-pingo/liveforge/pkg/avframe"
)

// compressedAudioSupported reports whether a compressed codec can be decoded
// to PCM. Portable builds carry G.711 only; AAC, Opus, MP3, G.722, and Speex
// require the FFmpeg-backed audiocodec build tag.
func compressedAudioSupported(avframe.CodecType) bool { return false }

func newCompressedAudioTranscoder(codec avframe.CodecType, _ trackInfo) (audioTranscoder, error) {
	return nil, fmt.Errorf("%w: %s needs the audiocodec build tag", errAudioCodecUnsupported, codec)
}

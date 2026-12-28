//go:build !audiocodec

package voiceai

import (
	"fmt"

	"github.com/im-pingo/liveforge/pkg/avframe"
)

// newCallDecoder builds a decoder for the negotiated call codec. Portable
// builds carry G.711 only; G.722 and Opus require the FFmpeg-backed
// audiocodec build tag.
func newCallDecoder(codec avframe.CodecType, sampleRate int) (callDecoder, error) {
	if decoder, ok := newG711Decoder(codec, sampleRate); ok {
		return decoder, nil
	}
	return nil, fmt.Errorf("%w: %s needs the audiocodec build tag", ErrCodecUnsupported, codec)
}

// newCallEncoder builds an encoder for the negotiated call codec.
func newCallEncoder(codec avframe.CodecType, sampleRate int) (callEncoder, error) {
	if encoder, ok := newG711Encoder(codec, sampleRate); ok {
		return encoder, nil
	}
	return nil, fmt.Errorf("%w: %s needs the audiocodec build tag", ErrCodecUnsupported, codec)
}

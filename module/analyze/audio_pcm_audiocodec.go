//go:build audiocodec

package analyze

import (
	"errors"
	"fmt"

	"github.com/im-pingo/liveforge/pkg/audiocodec"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

// compressedAudioSupported reports whether the FFmpeg-backed registry has an
// available decoder for codec.
func compressedAudioSupported(codec avframe.CodecType) bool {
	switch codec {
	case avframe.CodecAAC, avframe.CodecOpus, avframe.CodecMP3, avframe.CodecG722, avframe.CodecSpeex:
	default:
		return false
	}
	decoder, err := audiocodec.Global().NewDecoder(codec)
	if err != nil {
		return false
	}
	defer decoder.Close()
	if active, ok := decoder.(interface{ Active() bool }); ok && !active.Active() {
		return false
	}
	return true
}

// compressedAudioTranscoder decodes AAC/Opus/MP3/G.722/Speex and resamples the
// decoded frame to 16 kHz mono PCM16LE. The resampler is created from the
// first decoded frame so codec-advertised rate and channels win over defaults.
type compressedAudioTranscoder struct {
	decoder    audiocodec.Decoder
	resampler  audiocodec.Resampler
	inRate     int
	inChannels int
}

func newCompressedAudioTranscoder(codec avframe.CodecType, info trackInfo) (audioTranscoder, error) {
	switch codec {
	case avframe.CodecAAC, avframe.CodecOpus, avframe.CodecMP3, avframe.CodecG722, avframe.CodecSpeex:
	default:
		return nil, fmt.Errorf("%w: %s", errAudioCodecUnsupported, codec)
	}
	decoder, err := audiocodec.Global().NewDecoder(codec)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", errAudioCodecUnsupported, codec, err)
	}
	if active, ok := decoder.(interface{ Active() bool }); ok && !active.Active() {
		decoder.Close()
		return nil, fmt.Errorf("%w: %s decoder is unavailable", errAudioCodecUnsupported, codec)
	}
	if len(info.AudioSequenceHeader) > 0 {
		decoder.SetExtradata(info.AudioSequenceHeader)
	}
	return &compressedAudioTranscoder{decoder: decoder}, nil
}

func (t *compressedAudioTranscoder) transcode(payload []byte) ([]byte, error) {
	if len(payload) == 0 {
		return nil, nil
	}
	frame, err := t.decoder.Decode(payload)
	if err != nil {
		return nil, err
	}
	if frame == nil || len(frame.Samples) == 0 {
		return nil, nil
	}
	out := frame
	if frame.SampleRate != pcm16kSampleRate || frame.Channels != 1 {
		if t.resampler == nil || t.inRate != frame.SampleRate || t.inChannels != frame.Channels {
			if t.resampler != nil {
				t.resampler.Close()
			}
			t.resampler = audiocodec.Global().NewResampler(frame.SampleRate, frame.Channels, pcm16kSampleRate, 1)
			t.inRate, t.inChannels = frame.SampleRate, frame.Channels
		}
		if t.resampler == nil {
			return nil, errors.New("audio resampler is unavailable")
		}
		out = t.resampler.Resample(frame)
		if out == nil || len(out.Samples) == 0 {
			return nil, nil
		}
	}
	return pcmSamplesToBytes(out.Samples), nil
}

func (t *compressedAudioTranscoder) close() {
	if t.resampler != nil {
		t.resampler.Close()
	}
	t.decoder.Close()
}

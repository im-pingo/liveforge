//go:build audiocodec

package voiceai

import (
	"errors"
	"fmt"

	"github.com/im-pingo/liveforge/pkg/audiocodec"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

// callFrameMS is the payload duration assumed when a codec does not report a
// fixed frame size. It matches the 20 ms ptime used in SIP offers.
const callFrameMS = 20

// ffmpegCallDecoder decodes G.722/Opus and resamples the result to the mono
// PCM rate the voice backend exchanges. The resampler is created from the
// first decoded frame so codec-advertised rate and channel count win over
// defaults (Opus packets decide their own channel count).
type ffmpegCallDecoder struct {
	decoder    audiocodec.Decoder
	resampler  audiocodec.Resampler
	inRate     int
	inChannels int
	rate       int
}

func newCallDecoder(codec avframe.CodecType, sampleRate int) (callDecoder, error) {
	rate := normalizeSampleRate(sampleRate)
	if decoder, ok := newG711Decoder(codec, rate); ok {
		return decoder, nil
	}
	switch codec {
	case avframe.CodecG722, avframe.CodecOpus:
	default:
		return nil, fmt.Errorf("%w: %s", ErrCodecUnsupported, codec)
	}
	decoder, err := audiocodec.Global().NewDecoder(codec)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrCodecUnsupported, codec, err)
	}
	active, ok := decoder.(interface{ Active() bool })
	if !ok || !active.Active() {
		decoder.Close()
		return nil, fmt.Errorf("%w: %s decoder is unavailable", ErrCodecUnsupported, codec)
	}
	return &ffmpegCallDecoder{decoder: decoder, rate: rate}, nil
}

func (d *ffmpegCallDecoder) Decode(payload []byte) ([]byte, error) {
	if len(payload) == 0 {
		return nil, nil
	}
	frame, err := d.decoder.Decode(payload)
	if err != nil {
		return nil, err
	}
	if len(frame.Samples) == 0 {
		return nil, nil
	}
	out := frame
	if frame.SampleRate != d.rate || frame.Channels != 1 {
		if d.resampler == nil || d.inRate != frame.SampleRate || d.inChannels != frame.Channels {
			if d.resampler != nil {
				d.resampler.Close()
			}
			d.resampler = audiocodec.Global().NewResampler(frame.SampleRate, frame.Channels, d.rate, 1)
			d.inRate, d.inChannels = frame.SampleRate, frame.Channels
		}
		if d.resampler == nil {
			return nil, errors.New("voiceai: audio resampler is unavailable")
		}
		out = d.resampler.Resample(frame)
		if out == nil || len(out.Samples) == 0 {
			return nil, nil
		}
	}
	return pcmSamplesToBytes(out.Samples), nil
}

func (d *ffmpegCallDecoder) Close() {
	if d.resampler != nil {
		d.resampler.Close()
	}
	d.decoder.Close()
}

// ffmpegCallEncoder encodes mono PCM into framed G.722/Opus payloads. Input is
// resampled to the codec rate and buffered until whole frames are available so
// the encoder always receives its native frame size.
type ffmpegCallEncoder struct {
	encoder   audiocodec.Encoder
	resampler audiocodec.Resampler
	frameSize int
	pending   []int16
	rate      int
}

func newCallEncoder(codec avframe.CodecType, sampleRate int) (callEncoder, error) {
	rate := normalizeSampleRate(sampleRate)
	if encoder, ok := newG711Encoder(codec, rate); ok {
		return encoder, nil
	}
	var (
		name      string
		codecRate int
		channels  int
	)
	switch codec {
	case avframe.CodecG722:
		name, codecRate, channels = "g722", 16000, 1
	case avframe.CodecOpus:
		name, codecRate, channels = "libopus", 48000, 1
	default:
		return nil, fmt.Errorf("%w: %s", ErrCodecUnsupported, codec)
	}
	encoder := audiocodec.NewFFmpegEncoder(name, codecRate, channels)
	if !encoder.Active() {
		encoder.Close()
		return nil, fmt.Errorf("%w: FFmpeg encoder %q is unavailable", ErrCodecUnsupported, name)
	}
	resampler := audiocodec.Global().NewResampler(rate, 1, encoder.SampleRate(), encoder.Channels())
	if resampler == nil {
		encoder.Close()
		return nil, fmt.Errorf("%w: audio resampler is unavailable", ErrCodecUnsupported)
	}
	frameSize := encoder.FrameSize()
	if frameSize <= 0 {
		frameSize = encoder.SampleRate() * callFrameMS / 1000
	}
	return &ffmpegCallEncoder{encoder: encoder, resampler: resampler, frameSize: frameSize, rate: rate}, nil
}

func (e *ffmpegCallEncoder) Encode(pcm []byte) ([][]byte, error) {
	samples, ok := pcmBytesToSamples(pcm)
	if !ok {
		return nil, errInvalidPCM
	}
	if len(samples) == 0 {
		return nil, nil
	}
	resampled := e.resampler.Resample(&audiocodec.PCMFrame{
		Samples:    samples,
		SampleRate: e.rate,
		Channels:   1,
	})
	if resampled == nil || len(resampled.Samples) == 0 {
		return nil, nil
	}
	e.pending = append(e.pending, resampled.Samples...)
	var payloads [][]byte
	for len(e.pending) >= e.frameSize {
		payload, err := e.encoder.Encode(&audiocodec.PCMFrame{
			Samples:    e.pending[:e.frameSize],
			SampleRate: e.encoder.SampleRate(),
			Channels:   e.encoder.Channels(),
		})
		if err != nil {
			e.pending = nil
			return nil, err
		}
		e.pending = e.pending[e.frameSize:]
		payloads = append(payloads, payload)
	}
	if len(e.pending) == 0 {
		e.pending = nil
	} else {
		e.pending = append([]int16(nil), e.pending...)
	}
	return payloads, nil
}

func (e *ffmpegCallEncoder) Close() {
	e.resampler.Close()
	e.encoder.Close()
}

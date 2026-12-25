package voiceai

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

const (
	aigcNoticeFrameDuration = 20 * time.Millisecond
	// aigcNoticeMaxDuration caps the opening notice audio at 30 seconds.
	aigcNoticeMaxDuration = 30 * time.Second
	// aigcNoticeRetryLimit bounds how long PlayAudio may reject a frame
	// before the notice is abandoned (2 seconds of 20 ms ticks).
	aigcNoticeRetryLimit = 100
)

var errInvalidNoticeWAV = errors.New("voiceai: aigc notice audio must be 16-bit mono PCM WAV at 8, 16, or 24 kHz")

// loadNoticeWAV reads an opening AI notice WAV and resamples it to the bridge
// sample rate. Only uncompressed 16-bit mono PCM at 8, 16, or 24 kHz is
// accepted.
func loadNoticeWAV(path string, targetRate int) ([]byte, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // the path comes from operator configuration
	if err != nil {
		return nil, fmt.Errorf("read aigc notice audio: %w", err)
	}
	if len(raw) < 12 || string(raw[0:4]) != "RIFF" || string(raw[8:12]) != "WAVE" {
		return nil, fmt.Errorf("%w: not a RIFF/WAVE file", errInvalidNoticeWAV)
	}
	var (
		formatOK   bool
		data       []byte
		sampleRate int
	)
	for offset := 12; offset+8 <= len(raw); {
		id := string(raw[offset : offset+4])
		size := int(binary.LittleEndian.Uint32(raw[offset+4 : offset+8])) //nolint:gosec // bounded by raw length check below
		body := offset + 8
		if size < 0 || body+size > len(raw) {
			return nil, fmt.Errorf("%w: truncated chunk %q", errInvalidNoticeWAV, id)
		}
		switch id {
		case "fmt ":
			if size < 16 {
				return nil, fmt.Errorf("%w: short fmt chunk", errInvalidNoticeWAV)
			}
			audioFormat := binary.LittleEndian.Uint16(raw[body : body+2])
			channels := binary.LittleEndian.Uint16(raw[body+2 : body+4])
			rate := binary.LittleEndian.Uint32(raw[body+4 : body+8])
			bits := binary.LittleEndian.Uint16(raw[body+14 : body+16])
			if audioFormat != 1 || channels != 1 || bits != 16 || !supportedSampleRate(int(rate)) {
				return nil, fmt.Errorf("%w: got format %d channels %d rate %d bits %d",
					errInvalidNoticeWAV, audioFormat, channels, rate, bits)
			}
			sampleRate = int(rate)
			formatOK = true
		case "data":
			data = raw[body : body+size]
		}
		offset = body + size
		if size%2 == 1 {
			offset++
		}
	}
	if !formatOK || data == nil {
		return nil, fmt.Errorf("%w: missing fmt or data chunk", errInvalidNoticeWAV)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("%w: empty audio", errInvalidNoticeWAV)
	}
	data = data[:len(data)&^1]
	duration := time.Duration(len(data)/2) * time.Second / time.Duration(sampleRate)
	if duration > aigcNoticeMaxDuration {
		return nil, fmt.Errorf("%w: audio exceeds 30s", errInvalidNoticeWAV)
	}
	rate := normalizeSampleRate(targetRate)
	if sampleRate == rate {
		return data, nil
	}
	samples, _ := pcmBytesToSamples(data)
	resampler := newPCMResampler(sampleRate, rate)
	pcm := pcmSamplesToBytes(resampler.process(samples))
	return pcm, nil
}

// supportedSampleRate reports whether a WAV sample rate is one of the PCM
// rates the voice bridge accepts.
func supportedSampleRate(rate int) bool {
	switch rate {
	case 8000, 16000, 24000:
		return true
	default:
		return false
	}
}

// noticesEnabled reports whether an opening AI notice is configured.
func (b *bridge) noticeEnabled() bool {
	return b.cfg.AIGCNotice.Enabled
}

// noticeText returns the configured notice text for the backend start message.
func (b *bridge) noticeText() string {
	if !b.noticeEnabled() {
		return ""
	}
	return b.cfg.AIGCNotice.Text
}

// playNotice queues the pre-recorded AI notice into the call before the voice
// backend is dialed. Frames are paced at real time because the gateway
// playback queue holds only about two seconds. Rejections are retried until
// the gateway accepts or the retry budget is exhausted.
func (b *bridge) playNotice(encoder callEncoder) {
	if !b.noticeEnabled() || strings.TrimSpace(b.cfg.AIGCNotice.Audio) == "" || b.module.gateway == nil {
		return
	}
	rate := normalizeSampleRate(b.sampleRate)
	pcm, err := loadNoticeWAV(b.cfg.AIGCNotice.Audio, rate)
	if err != nil {
		b.module.setLastError("voiceai aigc_notice: " + err.Error())
		return
	}
	chunkBytes := rate * 2 / 50 // one 20 ms PCM16 mono frame
	if chunkBytes < 2 {
		chunkBytes = 2
	}
	rejected := 0
	for offset := 0; offset < len(pcm); offset += chunkBytes {
		if b.ctx.Err() != nil {
			return
		}
		end := offset + chunkBytes
		if end > len(pcm) {
			end = len(pcm)
		}
		chunk := pcm[offset:end]
		payloads, encErr := encoder.Encode(chunk)
		if encErr != nil {
			b.module.setLastError("voiceai aigc_notice: " + encErr.Error())
			return
		}
		for _, payload := range payloads {
			for !b.module.gateway.PlayAudio(b.key, payload) {
				rejected++
				if rejected > aigcNoticeRetryLimit {
					b.module.setLastError("voiceai aigc_notice: playback queue rejected the notice")
					return
				}
				if !b.waitNoticeTick() {
					return
				}
			}
		}
		b.recorder.writeAgent(chunk)
		if !b.waitNoticeTick() {
			return
		}
	}
	b.module.aigcNotices.Add(1)
}

func (b *bridge) waitNoticeTick() bool {
	timer := time.NewTimer(aigcNoticeFrameDuration)
	defer timer.Stop()
	select {
	case <-b.ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

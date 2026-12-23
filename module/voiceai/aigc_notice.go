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
	// aigcNoticeChunkBytes is one 20 ms PCM16 mono frame at 8 kHz.
	aigcNoticeChunkBytes    = voiceSampleRate * 2 / 50
	aigcNoticeFrameDuration = 20 * time.Millisecond
	// maxAIGCNoticeBytes caps the opening notice audio at 30 seconds.
	maxAIGCNoticeBytes = voiceSampleRate * 2 * 30
	// aigcNoticeRetryLimit bounds how long PlayAudio may reject a frame
	// before the notice is abandoned (2 seconds of 20 ms ticks).
	aigcNoticeRetryLimit = 100
)

var errInvalidNoticeWAV = errors.New("voiceai: aigc notice audio must be 16-bit mono PCM WAV at 8 kHz")

// loadNoticeWAV reads an opening AI notice WAV. Only uncompressed 16-bit mono
// PCM at 8 kHz is accepted, matching the recorder output format and the call
// bridge PCM rate.
func loadNoticeWAV(path string) ([]byte, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // the path comes from operator configuration
	if err != nil {
		return nil, fmt.Errorf("read aigc notice audio: %w", err)
	}
	if len(raw) < 12 || string(raw[0:4]) != "RIFF" || string(raw[8:12]) != "WAVE" {
		return nil, fmt.Errorf("%w: not a RIFF/WAVE file", errInvalidNoticeWAV)
	}
	var (
		formatOK bool
		data     []byte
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
			sampleRate := binary.LittleEndian.Uint32(raw[body+4 : body+8])
			bits := binary.LittleEndian.Uint16(raw[body+14 : body+16])
			if audioFormat != 1 || channels != 1 || sampleRate != voiceSampleRate || bits != 16 {
				return nil, fmt.Errorf("%w: got format %d channels %d rate %d bits %d",
					errInvalidNoticeWAV, audioFormat, channels, sampleRate, bits)
			}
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
	if len(data) > maxAIGCNoticeBytes {
		return nil, fmt.Errorf("%w: audio exceeds 30s", errInvalidNoticeWAV)
	}
	return data[:len(data)&^1], nil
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
	pcm, err := loadNoticeWAV(b.cfg.AIGCNotice.Audio)
	if err != nil {
		b.module.setLastError("voiceai aigc_notice: " + err.Error())
		return
	}
	rejected := 0
	for offset := 0; offset < len(pcm); offset += aigcNoticeChunkBytes {
		if b.ctx.Err() != nil {
			return
		}
		end := offset + aigcNoticeChunkBytes
		if end > len(pcm) {
			end = len(pcm)
		}
		payloads, encErr := encoder.Encode(pcm[offset:end])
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

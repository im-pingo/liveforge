package gb28181

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

const (
	// broadcastSampleRate is the fixed G.711 clock rate used by GB28181 voice
	// broadcast. Audio from TTS or an API upload is resampled to 8 kHz mono.
	broadcastSampleRate = 8000
	// broadcastFrameSamples is one 20 ms G.711 frame at 8 kHz.
	broadcastFrameSamples = 160
	// broadcastFrameBytes is the encoded payload size of one 20 ms G.711 frame.
	broadcastFrameBytes = 160
	// PCMA silence byte (ITU-T G.711 A-law).
	alawSilence = 0xD5
	// PCMU silence byte (ITU-T G.711 mu-law).
	mulawSilence = 0xFF
)

var (
	// ErrVoiceBroadcastInvalid marks request errors such as empty text, text
	// over the configured limit, or unsupported audio formats.
	ErrVoiceBroadcastInvalid = errors.New("voice broadcast request is invalid")
	// ErrVoiceBroadcastUnsupportedAudio marks audio payloads that are not WAV
	// or raw PCM16.
	ErrVoiceBroadcastUnsupportedAudio = errors.New("voice broadcast audio format is unsupported")
)

// decodeBroadcastAudio decodes WAV (PCM16 mono/stereo) or raw PCM16 audio into
// mono 8 kHz samples.
func decodeBroadcastAudio(data []byte, contentType string) ([]int16, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("%w: empty audio", ErrVoiceBroadcastInvalid)
	}
	mediaType, params := parseBroadcastContentType(contentType)
	if len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WAVE" {
		return decodeBroadcastWAV(data)
	}
	if mediaType == "" || isRawPCMContentType(mediaType) {
		rate := broadcastSampleRate
		if raw := params["rate"]; raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed < 1000 || parsed > 192000 {
				return nil, fmt.Errorf("%w: invalid PCM sample rate %q", ErrVoiceBroadcastInvalid, raw)
			}
			rate = parsed
		}
		samples, err := decodeRawPCM16(data, rate)
		if err != nil {
			return nil, err
		}
		return resampleBroadcastPCM(samples, rate), nil
	}
	if strings.HasPrefix(mediaType, "audio/") || mediaType == "application/octet-stream" {
		return nil, fmt.Errorf("%w: %s (send WAV or raw PCM16)", ErrVoiceBroadcastUnsupportedAudio, mediaType)
	}
	return nil, fmt.Errorf("%w: %s", ErrVoiceBroadcastUnsupportedAudio, contentType)
}

func parseBroadcastContentType(contentType string) (string, map[string]string) {
	params := map[string]string{}
	parts := strings.Split(contentType, ";")
	mediaType := strings.ToLower(strings.TrimSpace(parts[0]))
	for _, part := range parts[1:] {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		value = strings.TrimSpace(value)
		value = strings.Trim(value, `"`)
		params[key] = value
	}
	return mediaType, params
}

func isRawPCMContentType(mediaType string) bool {
	switch mediaType {
	case "audio/l16", "audio/pcm", "audio/raw", "application/octet-stream":
		return true
	}
	return false
}

func decodeRawPCM16(data []byte, sampleRate int) ([]int16, error) {
	if len(data)%2 != 0 {
		return nil, fmt.Errorf("%w: PCM16 payload has an odd byte length", ErrVoiceBroadcastInvalid)
	}
	samples := make([]int16, len(data)/2)
	for i := range samples {
		samples[i] = int16(binary.LittleEndian.Uint16(data[i*2:])) //nolint:gosec // reinterpret 16-bit PCM bytes
	}
	if len(samples) == 0 {
		return nil, fmt.Errorf("%w: empty PCM16 audio", ErrVoiceBroadcastInvalid)
	}
	return samples, nil
}

// decodeBroadcastWAV parses a RIFF/WAVE container with 16-bit PCM. Stereo is
// downmixed to mono and the source sample rate is returned via resampling.
func decodeBroadcastWAV(data []byte) ([]int16, error) {
	if len(data) < 12 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return nil, fmt.Errorf("%w: not a RIFF/WAVE file", ErrVoiceBroadcastInvalid)
	}
	var (
		formatTag     uint16
		channels      int
		sampleRate    int
		bitsPerSample int
		haveFmt       bool
		pcmData       []byte
		haveData      bool
	)
	for offset := 12; offset+8 <= len(data); {
		chunkID := string(data[offset : offset+4])
		chunkSize := int(binary.LittleEndian.Uint32(data[offset+4 : offset+8]))
		offset += 8
		if chunkSize < 0 || offset+chunkSize > len(data) {
			// Truncated final data chunk: clamp instead of rejecting a stream
			// that was cut at the end.
			if chunkID == "data" && offset < len(data) {
				chunkSize = len(data) - offset
			} else {
				break
			}
		}
		chunk := data[offset : offset+chunkSize]
		switch chunkID {
		case "fmt ":
			if len(chunk) < 16 {
				return nil, fmt.Errorf("%w: WAV fmt chunk is too short", ErrVoiceBroadcastInvalid)
			}
			formatTag = binary.LittleEndian.Uint16(chunk[0:2])
			channels = int(binary.LittleEndian.Uint16(chunk[2:4]))
			sampleRate = int(binary.LittleEndian.Uint32(chunk[4:8]))
			bitsPerSample = int(binary.LittleEndian.Uint16(chunk[14:16]))
			haveFmt = true
		case "data":
			pcmData = chunk
			haveData = true
		}
		offset += chunkSize
		if chunkSize%2 == 1 && offset < len(data) {
			offset++
		}
		if haveFmt && haveData {
			break
		}
	}
	if !haveFmt || !haveData {
		return nil, fmt.Errorf("%w: WAV file is missing fmt or data chunk", ErrVoiceBroadcastInvalid)
	}
	if formatTag != 1 {
		return nil, fmt.Errorf("%w: WAV format tag %d (only PCM is supported)", ErrVoiceBroadcastUnsupportedAudio, formatTag)
	}
	if bitsPerSample != 16 {
		return nil, fmt.Errorf("%w: WAV bit depth %d (only 16-bit PCM is supported)", ErrVoiceBroadcastUnsupportedAudio, bitsPerSample)
	}
	if channels < 1 || channels > 2 {
		return nil, fmt.Errorf("%w: WAV channel count %d (only mono or stereo is supported)", ErrVoiceBroadcastUnsupportedAudio, channels)
	}
	if sampleRate < 1000 || sampleRate > 192000 {
		return nil, fmt.Errorf("%w: WAV sample rate %d", ErrVoiceBroadcastInvalid, sampleRate)
	}
	frameSize := channels * 2
	frameCount := len(pcmData) / frameSize
	if frameCount == 0 {
		return nil, fmt.Errorf("%w: WAV data chunk is empty", ErrVoiceBroadcastInvalid)
	}
	mono := make([]int16, frameCount)
	for i := 0; i < frameCount; i++ {
		base := i * frameSize
		left := int32(int16(binary.LittleEndian.Uint16(pcmData[base:]))) //nolint:gosec // reinterpret PCM16
		if channels == 1 {
			mono[i] = int16(left) //nolint:gosec // reinterpret PCM16
			continue
		}
		right := int32(int16(binary.LittleEndian.Uint16(pcmData[base+2:]))) //nolint:gosec // reinterpret PCM16
		mono[i] = int16((left + right) / 2)                                 //nolint:gosec // averaged PCM16 sample
	}
	return resampleBroadcastPCM(mono, sampleRate), nil
}

// resampleBroadcastPCM converts mono PCM16 to 8 kHz using linear interpolation.
func resampleBroadcastPCM(samples []int16, srcRate int) []int16 {
	if srcRate == broadcastSampleRate || len(samples) == 0 {
		return samples
	}
	outLen := int(int64(len(samples)) * int64(broadcastSampleRate) / int64(srcRate))
	if outLen <= 0 {
		return []int16{}
	}
	out := make([]int16, outLen)
	ratio := float64(srcRate) / float64(broadcastSampleRate)
	last := len(samples) - 1
	for i := range out {
		pos := float64(i) * ratio
		i0 := int(pos)
		if i0 > last {
			i0 = last
		}
		i1 := i0 + 1
		if i1 > last {
			i1 = last
		}
		frac := pos - float64(i0)
		value := math.Round(float64(samples[i0])*(1-frac) + float64(samples[i1])*frac)
		if value > math.MaxInt16 {
			value = math.MaxInt16
		} else if value < math.MinInt16 {
			value = math.MinInt16
		}
		out[i] = int16(value)
	}
	return out
}

// broadcastCodec describes one G.711 wire codec.
type broadcastCodec struct {
	name        string
	payloadType uint8
	clockRate   int
	rtpmapName  string
	silence     byte
	encode      func(int16) byte
}

func normalizeBroadcastCodec(name string) (broadcastCodec, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "pcma", "g711a", "g711a-law", "alaw", "a-law":
		return broadcastCodecPCMA(), true
	case "pcmu", "g711u", "g711mu", "mulaw", "mu-law", "ulaw":
		return broadcastCodecPCMU(), true
	}
	return broadcastCodec{}, false
}

func broadcastCodecPCMA() broadcastCodec {
	return broadcastCodec{
		name:        "pcma",
		payloadType: 8,
		clockRate:   broadcastSampleRate,
		rtpmapName:  "PCMA",
		silence:     alawSilence,
		encode:      encodeALawSample,
	}
}

func broadcastCodecPCMU() broadcastCodec {
	return broadcastCodec{
		name:        "pcmu",
		payloadType: 0,
		clockRate:   broadcastSampleRate,
		rtpmapName:  "PCMU",
		silence:     mulawSilence,
		encode:      encodeMuLawSample,
	}
}

func encodeALawSample(sample int16) byte {
	const (
		bias = 0x55
		clip = 32635
	)
	sign := byte(0x00)
	value := int(sample)
	if value >= 0 {
		sign = 0x80
	} else {
		value = -value - 1
	}
	if value > clip {
		value = clip
	}
	if value < 256 {
		return (sign | byte(value>>4)) ^ bias
	}
	exponent := 7
	for mask := 0x4000; exponent > 0 && value&mask == 0; mask >>= 1 {
		exponent--
	}
	mantissa := byte((value >> (exponent + 3)) & 0x0F)
	return (sign | byte(exponent<<4) | mantissa) ^ bias //nolint:gosec // exponent is bounded to 0-7
}

func encodeMuLawSample(sample int16) byte {
	const (
		bias = 0x84
		clip = 32635
	)
	sign := byte(0)
	value := int(sample)
	if value < 0 {
		value = -value
		sign = 0x80
	}
	if value > clip {
		value = clip
	}
	value += bias
	exponent := 7
	for mask := 0x4000; exponent > 0 && value&mask == 0; mask >>= 1 {
		exponent--
	}
	mantissa := byte((value >> (exponent + 3)) & 0x0F)
	return ^(sign | byte(exponent<<4) | mantissa) //nolint:gosec // exponent is bounded to 0-7
}

// encodeBroadcastG711 encodes mono 8 kHz PCM16 into G.711 payload bytes.
func encodeBroadcastG711(samples []int16, codec broadcastCodec) []byte {
	encoded := make([]byte, len(samples))
	encode := codec.encode
	if encode == nil {
		encode = encodeALawSample
	}
	for i, sample := range samples {
		encoded[i] = encode(sample)
	}
	return encoded
}

// splitBroadcastFrames splits G.711 payload into 20 ms frames, padding the last
// frame with codec silence.
func splitBroadcastFrames(encoded []byte, codec broadcastCodec) [][]byte {
	if len(encoded) == 0 {
		return nil
	}
	frames := make([][]byte, 0, (len(encoded)+broadcastFrameBytes-1)/broadcastFrameBytes)
	for offset := 0; offset < len(encoded); offset += broadcastFrameBytes {
		end := offset + broadcastFrameBytes
		if end > len(encoded) {
			frame := make([]byte, broadcastFrameBytes)
			copy(frame, encoded[offset:])
			for i := len(encoded) - offset; i < broadcastFrameBytes; i++ {
				frame[i] = codec.silence
			}
			frames = append(frames, frame)
			break
		}
		frame := make([]byte, broadcastFrameBytes)
		copy(frame, encoded[offset:end])
		frames = append(frames, frame)
	}
	return frames
}

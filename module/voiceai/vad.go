package voiceai

import (
	"encoding/binary"
	"math"
	"time"

	"github.com/im-pingo/liveforge/config"
)

const (
	vadFrameMS = 20
	vadFloorDB = -90.0
)

// vadState is an energy detector with minimum-speech and hangover windows.
// It reports transitions only, so a bridge can emit speech_start/speech_end
// to the backend and stop queued playback when the caller talks over it.
type vadState struct {
	cfg             config.VoiceAIVADConfig
	minSpeechFrames int
	hangoverFrames  int
	speechFrames    int
	silenceFrames   int
	speaking        bool
	// onset is the time of the first above-threshold frame in the current
	// speech run, used to measure barge-in stop latency.
	onset time.Time
}

func newVADState(cfg config.VoiceAIVADConfig) *vadState {
	minSpeech := cfg.MinSpeechMS / vadFrameMS
	if minSpeech < 1 {
		minSpeech = 1
	}
	hangover := cfg.HangoverMS / vadFrameMS
	if hangover < 0 {
		hangover = 0
	}
	return &vadState{cfg: cfg, minSpeechFrames: minSpeech, hangoverFrames: hangover}
}

// process consumes one PCM16 chunk and reports speech start and end edges.
func (v *vadState) process(pcm []byte) (started, ended bool) {
	if pcmDBFS(pcm) >= v.cfg.ThresholdDB {
		if v.speechFrames == 0 {
			v.onset = time.Now()
		}
		v.speechFrames++
		v.silenceFrames = 0
		if !v.speaking && v.speechFrames >= v.minSpeechFrames {
			v.speaking = true
			return true, false
		}
		return false, false
	}
	v.speechFrames = 0
	if !v.speaking {
		return false, false
	}
	v.silenceFrames++
	if v.silenceFrames >= v.hangoverFrames {
		v.speaking = false
		v.silenceFrames = 0
		return false, true
	}
	return false, false
}

// pcmDBFS returns the RMS level of a PCM16 little-endian chunk in dBFS.
func pcmDBFS(pcm []byte) float64 {
	samples := len(pcm) / 2
	if samples == 0 {
		return vadFloorDB
	}
	var sum float64
	for i := 0; i < samples; i++ {
		sample := float64(int16(binary.LittleEndian.Uint16(pcm[i*2:]))) //nolint:gosec // PCM16 reinterpretation
		sum += sample * sample
	}
	mean := sum / float64(samples)
	if mean <= 0 {
		return vadFloorDB
	}
	level := 10 * math.Log10(mean/(32768.0*32768.0))
	if level < vadFloorDB {
		return vadFloorDB
	}
	return level
}

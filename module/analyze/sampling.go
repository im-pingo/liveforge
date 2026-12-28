package analyze

import (
	"fmt"
	"math"

	"github.com/im-pingo/liveforge/config"
)

// samplingPolicy is the resolved sampling and packaging policy of one session.
type samplingPolicy struct {
	kind           string
	fps            float64
	minGapMS       int64
	format         string
	audioFormat    string
	vad            bool
	vadThresholdDB float64
	ffmpegPath     string
}

// newSamplingPolicy validates cfg and resolves its sampling policy. cfg may
// carry per-request overrides; the module defaults are already applied by the
// caller when the config came from the loader.
func newSamplingPolicy(cfg config.AnalyzeConfig) (samplingPolicy, error) {
	check := cfg.Policy()
	check.FFmpegPath = cfg.EffectiveFFmpegPath()
	if err := config.ValidateAnalyzePolicy(check, "analyze"); err != nil {
		return samplingPolicy{}, err
	}
	kind, fps, err := config.ParseAnalyzeSampling(cfg.Sampling)
	if err != nil {
		return samplingPolicy{}, fmt.Errorf("analyze.sampling %w", err)
	}
	format, err := config.NormalizeAnalyzeFormat(cfg.Format)
	if err != nil {
		return samplingPolicy{}, fmt.Errorf("analyze.format %w", err)
	}
	audioFormat, err := config.NormalizeAnalyzeAudioFormat(cfg.AudioFormat)
	if err != nil {
		return samplingPolicy{}, fmt.Errorf("analyze.audio_format %w", err)
	}
	policy := samplingPolicy{
		kind:           kind,
		fps:            fps,
		format:         format,
		audioFormat:    audioFormat,
		vad:            cfg.VAD,
		vadThresholdDB: cfg.VADThresholdDB,
		ffmpegPath:     cfg.EffectiveFFmpegPath(),
	}
	if kind == config.AnalyzeSamplingFPS {
		policy.minGapMS = int64(math.Ceil(1000 / fps))
	}
	return policy, nil
}

func (p samplingPolicy) samplingLabel() string {
	return config.AnalyzeSamplingLabel(p.kind, p.fps)
}

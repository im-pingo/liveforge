package voiceai

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// voiceaiMetrics records the latency targets of the voice bridge: turn
// response, barge-in stop, and recording transcription.
type voiceaiMetrics struct {
	turns   prometheus.Histogram
	bargeIn prometheus.Histogram
	asr     *prometheus.HistogramVec
}

func newVoiceAIMetrics() *voiceaiMetrics {
	return &voiceaiMetrics{
		turns: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "liveforge_voiceai_turn_seconds",
			Help:    "Time from detected end of caller speech to the first agent audio queued into the call.",
			Buckets: []float64{0.05, 0.1, 0.2, 0.3, 0.4, 0.5, 0.6, 0.8, 1, 1.2, 1.5, 2, 3, 5},
		}),
		bargeIn: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "liveforge_voiceai_bargein_seconds",
			Help:    "Time from caller speech onset during playback to queued playback stopping.",
			Buckets: []float64{0.01, 0.02, 0.05, 0.1, 0.15, 0.2, 0.25, 0.3, 0.4, 0.5, 0.75, 1, 2},
		}),
		asr: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "liveforge_voiceai_asr_seconds",
			Help:    "Time to transcribe one completed call recording.",
			Buckets: []float64{0.1, 0.25, 0.5, 1, 2, 3, 5, 10, 30, 60},
		}, []string{"result"}),
	}
}

func (m *Module) observeTurn(elapsed time.Duration) {
	if m.metrics == nil {
		return
	}
	if elapsed < 0 {
		elapsed = 0
	}
	m.metrics.turns.Observe(elapsed.Seconds())
}

func (m *Module) observeBargeIn(elapsed time.Duration) {
	if m.metrics == nil {
		return
	}
	if elapsed < 0 {
		elapsed = 0
	}
	m.metrics.bargeIn.Observe(elapsed.Seconds())
}

func (m *Module) observeASR(elapsed time.Duration, err error) {
	if m.metrics == nil {
		return
	}
	if elapsed < 0 {
		elapsed = 0
	}
	result := "ok"
	if err != nil {
		result = "error"
	}
	m.metrics.asr.WithLabelValues(result).Observe(elapsed.Seconds())
}

// PrometheusCollectors exposes voice bridge latency histograms to the metrics module.
func (m *Module) PrometheusCollectors() []prometheus.Collector {
	if m.metrics == nil {
		return nil
	}
	return []prometheus.Collector{m.metrics.turns, m.metrics.bargeIn, m.metrics.asr}
}

package analyze

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/im-pingo/liveforge/config"
)

const (
	maxBackendLabelRunes = 64
	modeJobs             = "jobs"
	modeStream           = "stream"
	operationAnalyze     = "analyze"
)

// analyzeMetrics records the backend round-trip time for analysis windows.
// labels: mode (jobs|stream), backend, result (ok|error).
type analyzeMetrics struct {
	roundtrip *prometheus.HistogramVec
}

func newAnalyzeMetrics() *analyzeMetrics {
	return &analyzeMetrics{
		roundtrip: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "liveforge_analyze_roundtrip_seconds",
			Help:    "Time from sending one analysis job or stream window to receiving the backend response.",
			Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 3, 5, 10, 30},
		}, []string{"mode", "backend", "result"}),
	}
}

// backendLabel bounds the operator-configured backend name used as a label.
func backendLabel(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return config.DefaultAnalyzeBackend
	}
	if utf8.RuneCountInString(name) > maxBackendLabelRunes {
		name = string([]rune(name)[:maxBackendLabelRunes])
	}
	return name
}

func (m *Module) observeRoundtrip(mode, backend string, elapsed time.Duration, err error) {
	if m.metrics == nil {
		return
	}
	result := "ok"
	if err != nil {
		result = "error"
	}
	m.metrics.roundtrip.WithLabelValues(mode, backendLabel(backend), result).Observe(elapsed.Seconds())
}

// PrometheusCollectors exposes analysis latency histograms to the metrics module.
func (m *Module) PrometheusCollectors() []prometheus.Collector {
	if m.metrics == nil {
		return nil
	}
	return []prometheus.Collector{m.metrics.roundtrip}
}

package capture

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// captureMetrics records snapshot capture latency. labels: result (ok|error).
type captureMetrics struct {
	snapshot *prometheus.HistogramVec
}

func newCaptureMetrics() *captureMetrics {
	return &captureMetrics{
		snapshot: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "liveforge_capture_snapshot_seconds",
			Help:    "Time to capture one snapshot artifact from request admission to a ready JPEG.",
			Buckets: []float64{0.05, 0.1, 0.15, 0.2, 0.3, 0.4, 0.5, 0.75, 1, 2, 5},
		}, []string{"result"}),
	}
}

func (m *Module) observeSnapshot(elapsed time.Duration, err error) {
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
	m.metrics.snapshot.WithLabelValues(result).Observe(elapsed.Seconds())
}

// PrometheusCollectors exposes snapshot latency histograms to the metrics module.
func (m *Module) PrometheusCollectors() []prometheus.Collector {
	if m.metrics == nil {
		return nil
	}
	return []prometheus.Collector{m.metrics.snapshot}
}

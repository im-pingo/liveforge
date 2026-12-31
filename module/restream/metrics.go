package restream

import "github.com/prometheus/client_golang/prometheus"

// restreamMetrics records push activity per destination. Destination names
// come from bounded configuration, so label cardinality stays bounded.
type restreamMetrics struct {
	active     *prometheus.GaugeVec
	connects   *prometheus.CounterVec
	reconnects *prometheus.CounterVec
}

func newRestreamMetrics() *restreamMetrics {
	return &restreamMetrics{
		active: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "liveforge_restream_active_pushes",
			Help: "Current active restream destination pushes.",
		}, []string{"destination"}),
		connects: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "liveforge_restream_connects_total",
			Help: "Total restream connection attempts by result.",
		}, []string{"destination", "result"}),
		reconnects: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "liveforge_restream_reconnects_total",
			Help: "Total restream reconnect attempts.",
		}, []string{"destination"}),
	}
}

func (m *restreamMetrics) pushStarted(destination string) {
	if m == nil {
		return
	}
	m.active.WithLabelValues(destination).Inc()
}

func (m *restreamMetrics) pushStopped(destination string) {
	if m == nil {
		return
	}
	m.active.WithLabelValues(destination).Dec()
}

func (m *restreamMetrics) connect(destination, result string) {
	if m == nil {
		return
	}
	m.connects.WithLabelValues(destination, result).Inc()
}

func (m *restreamMetrics) reconnect(destination string) {
	if m == nil {
		return
	}
	m.reconnects.WithLabelValues(destination).Inc()
}

// PrometheusCollectors exposes restream collectors to the metrics module.
func (m *Module) PrometheusCollectors() []prometheus.Collector {
	if m.metrics == nil {
		return nil
	}
	return []prometheus.Collector{m.metrics.active, m.metrics.connects, m.metrics.reconnects}
}

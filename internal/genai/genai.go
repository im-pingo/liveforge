// Package genai exposes optional OpenTelemetry GenAI semantic-convention
// metrics for AI backend calls. It uses Prometheus histogram names and labels
// derived from the OpenTelemetry GenAI conventions so existing Prometheus
// deployments can query token usage and operation latency without adding an
// OpenTelemetry SDK dependency.
//
// Observation is disabled by default and becomes active only when the metrics
// module starts with metrics.otel_genai enabled.
package genai

import (
	"encoding/json"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/prometheus/client_golang/prometheus"
)

const (
	// maxLabelRunes bounds every GenAI label value reported by a backend.
	maxLabelRunes = 64
	// maxDistinctLabelValues bounds label cardinality per label. Values past
	// the cap are reported as "other" for the lifetime of the process.
	maxDistinctLabelValues = 32
	// maxTokens bounds token counts reported by a backend.
	maxTokens = 1 << 30
	// defaultValue is used for the placeholder labels required by the
	// OpenTelemetry conventions when a backend omits them.
	defaultValue = "unknown"
	// errorTypeBackend marks a failed backend call.
	errorTypeBackend = "backend_error"
)

// Usage is the optional gen_ai block a backend may include in a response.
type Usage struct {
	Operation     string `json:"operation"`
	Provider      string `json:"provider"`
	RequestModel  string `json:"request_model"`
	ResponseModel string `json:"response_model"`
	InputTokens   int64  `json:"input_tokens"`
	OutputTokens  int64  `json:"output_tokens"`
}

// Empty reports whether the usage carries no reportable information.
func (u Usage) Empty() bool {
	return strings.TrimSpace(u.Operation) == "" &&
		strings.TrimSpace(u.Provider) == "" &&
		strings.TrimSpace(u.RequestModel) == "" &&
		strings.TrimSpace(u.ResponseModel) == "" &&
		u.InputTokens <= 0 && u.OutputTokens <= 0
}

// Parse decodes the optional gen_ai response block. It is lenient: a missing,
// null, or malformed block reports ok=false so it never fails the parent
// backend response.
func Parse(raw json.RawMessage) (Usage, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return Usage{}, false
	}
	var usage Usage
	if err := json.Unmarshal(raw, &usage); err != nil {
		return Usage{}, false
	}
	if usage.Empty() {
		return Usage{}, false
	}
	usage.InputTokens = clampTokens(usage.InputTokens)
	usage.OutputTokens = clampTokens(usage.OutputTokens)
	return usage, true
}

func clampTokens(value int64) int64 {
	if value < 0 {
		return 0
	}
	if value > maxTokens {
		return maxTokens
	}
	return value
}

// Metrics owns the GenAI histogram vectors. The zero value is not usable; use
// NewMetrics or Default.
type Metrics struct {
	enabled           atomic.Bool
	operationDuration *prometheus.HistogramVec
	tokenUsage        *prometheus.HistogramVec

	mu       sync.Mutex
	distinct map[string]map[string]struct{}
}

// NewMetrics creates a disabled GenAI metrics set.
func NewMetrics() *Metrics {
	return &Metrics{
		operationDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "gen_ai_client_operation_duration_seconds",
			Help:    "Duration of AI backend operations following OpenTelemetry GenAI conventions.",
			Buckets: []float64{0.01, 0.02, 0.04, 0.08, 0.16, 0.32, 0.64, 1.28, 2.56, 5.12, 10.24, 20.48, 40.96, 81.92},
		}, []string{
			"gen_ai_operation_name",
			"gen_ai_provider_name",
			"gen_ai_request_model",
			"gen_ai_response_model",
			"error_type",
		}),
		tokenUsage: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "gen_ai_client_token_usage",
			Help:    "Token usage reported by AI backends following OpenTelemetry GenAI conventions.",
			Buckets: []float64{1, 4, 16, 64, 256, 1024, 4096, 16384, 65536, 262144, 1048576, 4194304, 16777216, 67108864},
		}, []string{
			"gen_ai_operation_name",
			"gen_ai_provider_name",
			"gen_ai_request_model",
			"gen_ai_response_model",
			"error_type",
			"gen_ai_token_type",
		}),
		distinct: make(map[string]map[string]struct{}),
	}
}

// SetEnabled toggles observation for this metrics set.
func (m *Metrics) SetEnabled(enabled bool) { m.enabled.Store(enabled) }

// Enabled reports whether observation is active.
func (m *Metrics) Enabled() bool { return m.enabled.Load() }

// Collectors returns the GenAI histogram vectors for registration.
func (m *Metrics) Collectors() []prometheus.Collector {
	return []prometheus.Collector{m.operationDuration, m.tokenUsage}
}

// Reset clears recorded observations and cardinality state. It is intended for
// tests and does not change the enabled flag.
func (m *Metrics) Reset() {
	m.operationDuration.Reset()
	m.tokenUsage.Reset()
	m.mu.Lock()
	m.distinct = make(map[string]map[string]struct{})
	m.mu.Unlock()
}

// Observe records one backend call when observation is enabled. A non-nil err
// records the call with error_type=backend_error.
func (m *Metrics) Observe(duration time.Duration, usage Usage, err error) {
	if m == nil || !m.enabled.Load() {
		return
	}
	seconds := duration.Seconds()
	if math.IsNaN(seconds) || seconds < 0 {
		seconds = 0
	}
	errorType := ""
	if err != nil {
		errorType = errorTypeBackend
	}
	operation := m.label("operation", usage.Operation)
	provider := m.label("provider", usage.Provider)
	requestModel := m.label("request_model", usage.RequestModel)
	responseModel := m.label("response_model", usage.ResponseModel)
	m.operationDuration.WithLabelValues(operation, provider, requestModel, responseModel, errorType).Observe(seconds)
	if usage.InputTokens > 0 {
		m.tokenUsage.WithLabelValues(operation, provider, requestModel, responseModel, errorType, "input").Observe(float64(usage.InputTokens))
	}
	if usage.OutputTokens > 0 {
		m.tokenUsage.WithLabelValues(operation, provider, requestModel, responseModel, errorType, "output").Observe(float64(usage.OutputTokens))
	}
}

// ObserveOperation records one backend call using operation as the operation
// name when the backend did not report one.
func (m *Metrics) ObserveOperation(operation string, duration time.Duration, usage Usage, err error) {
	if strings.TrimSpace(usage.Operation) == "" {
		usage.Operation = operation
	}
	m.Observe(duration, usage, err)
}

// label sanitizes one backend-provided label and enforces the per-field
// distinct-value cap so a misbehaving backend cannot create unbounded series.
func (m *Metrics) label(field, value string) string {
	value = sanitizeLabel(value)
	if value == "" {
		return defaultValue
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	seen := m.distinct[field]
	if seen == nil {
		seen = make(map[string]struct{})
		m.distinct[field] = seen
	}
	if _, ok := seen[value]; ok {
		return value
	}
	if len(seen) >= maxDistinctLabelValues {
		return "other"
	}
	seen[value] = struct{}{}
	return value
}

// sanitizeLabel trims, strips control characters, collapses whitespace, and
// bounds a label to maxLabelRunes.
func sanitizeLabel(value string) string {
	var b strings.Builder
	lastSpace := false
	for _, r := range strings.TrimSpace(value) {
		if unicode.IsControl(r) {
			r = ' '
		}
		if unicode.IsSpace(r) {
			if lastSpace {
				continue
			}
			r = ' '
			lastSpace = true
		} else {
			lastSpace = false
		}
		if b.Len() >= maxLabelRunes*4 {
			break
		}
		b.WriteRune(r)
	}
	runes := []rune(strings.TrimSpace(b.String()))
	if len(runes) > maxLabelRunes {
		runes = runes[:maxLabelRunes]
	}
	return string(runes)
}

// Default is the process-wide GenAI metrics set observed by AI modules.
var Default = NewMetrics()

// Observe records one backend call on the process-wide metrics set.
func Observe(duration time.Duration, usage Usage, err error) {
	Default.Observe(duration, usage, err)
}

// ObserveOperation records one backend call on the process-wide metrics set
// using operation as the fallback operation name.
func ObserveOperation(operation string, duration time.Duration, usage Usage, err error) {
	Default.ObserveOperation(operation, duration, usage, err)
}

// SetEnabled toggles observation on the process-wide metrics set.
func SetEnabled(enabled bool) { Default.SetEnabled(enabled) }

// Enabled reports whether the process-wide metrics set observes calls.
func Enabled() bool { return Default.Enabled() }

// Collectors returns the process-wide GenAI histogram vectors.
func Collectors() []prometheus.Collector { return Default.Collectors() }

// Reset clears the process-wide metrics set. It is intended for tests.
func Reset() { Default.Reset() }

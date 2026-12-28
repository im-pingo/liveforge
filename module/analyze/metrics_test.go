package analyze

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/internal/genai"
)

func collectHistograms(t *testing.T, collectors []prometheus.Collector) map[string][]*dto.Metric {
	t.Helper()
	registry := prometheus.NewRegistry()
	for _, collector := range collectors {
		if err := registry.Register(collector); err != nil {
			t.Fatalf("register collector: %v", err)
		}
	}
	families, err := registry.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	out := make(map[string][]*dto.Metric, len(families))
	for _, family := range families {
		out[family.GetName()] = family.GetMetric()
	}
	return out
}

func histogramSample(t *testing.T, metrics []*dto.Metric, labels map[string]string) (uint64, float64) {
	t.Helper()
	for _, metric := range metrics {
		got := make(map[string]string, len(metric.GetLabel()))
		for _, label := range metric.GetLabel() {
			got[label.GetName()] = label.GetValue()
		}
		match := true
		for name, want := range labels {
			if got[name] != want {
				match = false
				break
			}
		}
		if match {
			return metric.GetHistogram().GetSampleCount(), metric.GetHistogram().GetSampleSum()
		}
	}
	return 0, 0
}

func TestPostJobParsesGenAIUsage(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"events":[{"type":"object","text":"person"}],"gen_ai":{"operation":"chat","provider":"openai","request_model":"gpt-4o","input_tokens":120,"output_tokens":30}}`))
	}))
	defer backend.Close()

	events, usage, ok, err := postJob(context.Background(), &http.Client{}, config.AnalyzeConfig{Endpoint: backend.URL}, &job{})
	if err != nil {
		t.Fatalf("postJob: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	if !ok || usage.Operation != "chat" || usage.InputTokens != 120 || usage.OutputTokens != 30 {
		t.Fatalf("usage = %+v ok=%v", usage, ok)
	}
}

func TestPostJobIgnoresMalformedGenAIUsage(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"events":[{"type":"object","text":"person"}],"gen_ai":"not-an-object"}`))
	}))
	defer backend.Close()

	events, _, ok, err := postJob(context.Background(), &http.Client{}, config.AnalyzeConfig{Endpoint: backend.URL}, &job{})
	if err != nil {
		t.Fatalf("malformed gen_ai must not fail the job: %v", err)
	}
	if ok {
		t.Fatal("malformed gen_ai should report ok=false")
	}
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
}

func TestProcessObservesJobsRoundtrip(t *testing.T) {
	genai.Reset()
	genai.SetEnabled(true)
	t.Cleanup(func() {
		genai.SetEnabled(false)
		genai.Reset()
	})

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var j job
		_ = json.NewDecoder(r.Body).Decode(&j)
		if j.JobID == "job-fail" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{"events":[],"gen_ai":{"operation":"chat","provider":"openai","request_model":"gpt-4o","input_tokens":40,"output_tokens":10}}`))
	}))
	defer backend.Close()

	s := core.NewServer(analyzeTestConfig())
	m := NewModule()
	m.server = s
	analyzeCfg := config.AnalyzeConfig{Enabled: true, Endpoint: backend.URL, Timeout: time.Second}
	m.cfg.Store(&analyzeCfg)
	t.Cleanup(m.cancel)

	m.process(&job{JobID: "job-ok", StreamKey: "live/test", Backend: "vision"})
	m.process(&job{JobID: "job-fail", StreamKey: "live/test", Backend: "vision"})

	families := collectHistograms(t, m.PrometheusCollectors())
	metrics := families["liveforge_analyze_roundtrip_seconds"]
	if count, _ := histogramSample(t, metrics, map[string]string{"mode": "jobs", "backend": "vision", "result": "ok"}); count != 1 {
		t.Fatalf("ok roundtrip count = %d, want 1", count)
	}
	if count, _ := histogramSample(t, metrics, map[string]string{"mode": "jobs", "backend": "vision", "result": "error"}); count != 1 {
		t.Fatalf("error roundtrip count = %d, want 1", count)
	}

	genAI := collectHistograms(t, genai.Collectors())
	if count, _ := histogramSample(t, genAI["gen_ai_client_operation_duration_seconds"], map[string]string{
		"gen_ai_operation_name": "chat",
		"gen_ai_provider_name":  "openai",
		"gen_ai_request_model":  "gpt-4o",
		"error_type":            "",
	}); count != 1 {
		t.Fatalf("gen_ai duration count = %d, want 1", count)
	}
	if count, sum := histogramSample(t, genAI["gen_ai_client_token_usage"], map[string]string{
		"gen_ai_operation_name": "chat",
		"gen_ai_token_type":     "input",
	}); count != 1 || sum != 40 {
		t.Fatalf("gen_ai input tokens count=%d sum=%v, want 1 and 40", count, sum)
	}
	if count, sum := histogramSample(t, genAI["gen_ai_client_token_usage"], map[string]string{
		"gen_ai_operation_name": "chat",
		"gen_ai_token_type":     "output",
	}); count != 1 || sum != 10 {
		t.Fatalf("gen_ai output tokens count=%d sum=%v, want 1 and 10", count, sum)
	}
}

func TestStreamHandleMessageObservesRoundtrip(t *testing.T) {
	genai.Reset()
	genai.SetEnabled(true)
	t.Cleanup(func() {
		genai.SetEnabled(false)
		genai.Reset()
	})

	m := NewModule()
	t.Cleanup(m.cancel)
	sess := &session{module: m, backend: "realtime"}
	stream := &streamSession{session: sess, pending: make(map[string]time.Time)}
	stream.recordSent("job-1")
	stream.recordSent("job-other")

	stream.handleMessage([]byte(`{"type":"events","job_id":"job-1","events":[],"gen_ai":{"operation":"chat","provider":"openai","input_tokens":12,"output_tokens":3}}`))
	// A duplicate response must not double-observe.
	stream.handleMessage([]byte(`{"type":"events","job_id":"job-1","events":[]}`))
	// Unknown job IDs are ignored.
	stream.handleMessage([]byte(`{"type":"events","job_id":"job-missing","events":[]}`))

	families := collectHistograms(t, m.PrometheusCollectors())
	metrics := families["liveforge_analyze_roundtrip_seconds"]
	if count, _ := histogramSample(t, metrics, map[string]string{"mode": "stream", "backend": "realtime", "result": "ok"}); count != 1 {
		t.Fatalf("stream roundtrip count = %d, want 1", count)
	}
	if _, ok := stream.takeSent("job-other"); !ok {
		t.Fatal("unrelated pending window should remain tracked")
	}

	genAI := collectHistograms(t, genai.Collectors())
	if count, _ := histogramSample(t, genAI["gen_ai_client_operation_duration_seconds"], map[string]string{
		"gen_ai_operation_name": "chat",
		"gen_ai_provider_name":  "openai",
		"error_type":            "",
	}); count != 1 {
		t.Fatalf("gen_ai duration count = %d, want 1", count)
	}
	if count, sum := histogramSample(t, genAI["gen_ai_client_token_usage"], map[string]string{
		"gen_ai_token_type": "output",
	}); count != 1 || sum != 3 {
		t.Fatalf("gen_ai output tokens count=%d sum=%v, want 1 and 3", count, sum)
	}
}

func TestStreamPendingTimestampsAreBounded(t *testing.T) {
	stream := &streamSession{pending: make(map[string]time.Time)}
	for i := 0; i < maxPendingWindows+50; i++ {
		stream.recordSent("job-" + strings.Repeat("x", i%3) + string(rune('0'+i%10)) + time.Duration(i).String())
	}
	stream.pendingMu.Lock()
	size := len(stream.pending)
	stream.pendingMu.Unlock()
	if size > maxPendingWindows {
		t.Fatalf("pending map grew to %d, want <= %d", size, maxPendingWindows)
	}
	stream.clearPending()
	stream.pendingMu.Lock()
	size = len(stream.pending)
	stream.pendingMu.Unlock()
	if size != 0 {
		t.Fatalf("pending map after clear = %d, want 0", size)
	}
}

func TestBackendLabelDefaults(t *testing.T) {
	if got := backendLabel(""); got != config.DefaultAnalyzeBackend {
		t.Fatalf("backendLabel(\"\") = %q, want %q", got, config.DefaultAnalyzeBackend)
	}
	long := strings.Repeat("b", 200)
	if got := backendLabel(long); len([]rune(got)) != maxBackendLabelRunes {
		t.Fatalf("backendLabel(long) length = %d, want %d", len([]rune(got)), maxBackendLabelRunes)
	}
}

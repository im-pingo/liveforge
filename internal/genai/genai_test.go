package genai

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

func gatherHistogram(t *testing.T, collectors []prometheus.Collector, name string) map[string]*dto.Metric {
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
	out := make(map[string]*dto.Metric)
	for _, family := range families {
		if family.GetName() != name {
			continue
		}
		for _, metric := range family.GetMetric() {
			key := labelsKey(metric.GetLabel())
			out[key] = metric
		}
	}
	return out
}

func labelsKey(labels []*dto.LabelPair) string {
	parts := make([]string, 0, len(labels))
	for _, label := range labels {
		parts = append(parts, label.GetName()+"="+label.GetValue())
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}

func TestParseGenAIUsage(t *testing.T) {
	cases := []struct {
		name   string
		raw    string
		wantOK bool
		check  func(t *testing.T, usage Usage)
	}{
		{
			name:   "valid",
			raw:    `{"operation":"chat","provider":"openai","request_model":"gpt-4o","response_model":"gpt-4o-2024-08-06","input_tokens":120,"output_tokens":30}`,
			wantOK: true,
			check: func(t *testing.T, usage Usage) {
				if usage.Operation != "chat" || usage.Provider != "openai" || usage.RequestModel != "gpt-4o" || usage.ResponseModel != "gpt-4o-2024-08-06" {
					t.Fatalf("unexpected labels: %+v", usage)
				}
				if usage.InputTokens != 120 || usage.OutputTokens != 30 {
					t.Fatalf("unexpected tokens: %+v", usage)
				}
			},
		},
		{name: "empty", raw: ``, wantOK: false},
		{name: "null", raw: `null`, wantOK: false},
		{name: "malformed", raw: `{"input_tokens":"many"}`, wantOK: false},
		{name: "not an object", raw: `[1,2]`, wantOK: false},
		{name: "all zero", raw: `{"operation":"  ","input_tokens":0}`, wantOK: false},
		{
			name:   "negative tokens clamp to zero",
			raw:    `{"operation":"chat","input_tokens":-5,"output_tokens":-1}`,
			wantOK: true,
			check: func(t *testing.T, usage Usage) {
				if usage.InputTokens != 0 || usage.OutputTokens != 0 {
					t.Fatalf("negative tokens not clamped: %+v", usage)
				}
			},
		},
		{
			name:   "huge tokens clamp to bound",
			raw:    `{"operation":"chat","input_tokens":99999999999,"output_tokens":99999999999}`,
			wantOK: true,
			check: func(t *testing.T, usage Usage) {
				if usage.InputTokens != maxTokens || usage.OutputTokens != maxTokens {
					t.Fatalf("huge tokens not clamped: %+v", usage)
				}
			},
		},
		{
			name:   "unknown fields are ignored",
			raw:    `{"operation":"embed","extra":{"nested":true}}`,
			wantOK: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			usage, ok := Parse(json.RawMessage(tc.raw))
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (usage %+v)", ok, tc.wantOK, usage)
			}
			if tc.check != nil {
				tc.check(t, usage)
			}
		})
	}
}

func TestObserveDisabledByDefault(t *testing.T) {
	m := NewMetrics()
	if m.Enabled() {
		t.Fatal("new metrics set should be disabled")
	}
	usage := Usage{Operation: "chat", Provider: "openai", RequestModel: "gpt-4o", InputTokens: 100, OutputTokens: 20}
	m.Observe(time.Second, usage, nil)
	if got := gatherHistogram(t, m.Collectors(), "gen_ai_client_operation_duration_seconds"); len(got) != 0 {
		t.Fatalf("disabled metrics recorded %d series", len(got))
	}

	m.SetEnabled(true)
	m.Observe(250*time.Millisecond, usage, nil)
	durations := gatherHistogram(t, m.Collectors(), "gen_ai_client_operation_duration_seconds")
	if len(durations) != 1 {
		t.Fatalf("duration series = %d, want 1", len(durations))
	}
	for key, metric := range durations {
		want := "error_type=,gen_ai_operation_name=chat,gen_ai_provider_name=openai,gen_ai_request_model=gpt-4o,gen_ai_response_model=unknown"
		if key != want {
			t.Fatalf("duration labels = %q, want %q", key, want)
		}
		if metric.GetHistogram().GetSampleCount() != 1 {
			t.Fatalf("duration count = %d, want 1", metric.GetHistogram().GetSampleCount())
		}
		if diff := metric.GetHistogram().GetSampleSum() - 0.25; diff > 1e-9 || diff < -1e-9 {
			t.Fatalf("duration sum = %v, want 0.25", metric.GetHistogram().GetSampleSum())
		}
	}

	tokens := gatherHistogram(t, m.Collectors(), "gen_ai_client_token_usage")
	if len(tokens) != 2 {
		t.Fatalf("token series = %d, want 2", len(tokens))
	}
	var input, output *dto.Metric
	for _, metric := range tokens {
		for _, label := range metric.GetLabel() {
			if label.GetName() == "gen_ai_token_type" {
				switch label.GetValue() {
				case "input":
					input = metric
				case "output":
					output = metric
				}
			}
		}
	}
	if input == nil || output == nil {
		t.Fatalf("missing token series: %v", tokens)
	}
	if got := input.GetHistogram().GetSampleSum(); got != 100 {
		t.Fatalf("input token sum = %v, want 100", got)
	}
	if got := output.GetHistogram().GetSampleSum(); got != 20 {
		t.Fatalf("output token sum = %v, want 20", got)
	}
}

func TestObserveErrorTypeAndZeroTokens(t *testing.T) {
	m := NewMetrics()
	m.SetEnabled(true)
	m.Observe(time.Second, Usage{Operation: "chat", InputTokens: 0, OutputTokens: 0}, errors.New("backend failed"))

	durations := gatherHistogram(t, m.Collectors(), "gen_ai_client_operation_duration_seconds")
	if len(durations) != 1 {
		t.Fatalf("duration series = %d, want 1", len(durations))
	}
	for key := range durations {
		if !strings.Contains(key, "error_type=backend_error") {
			t.Fatalf("error label missing from %q", key)
		}
	}
	if tokens := gatherHistogram(t, m.Collectors(), "gen_ai_client_token_usage"); len(tokens) != 0 {
		t.Fatalf("zero token usage should not create series, got %d", len(tokens))
	}
}

func TestObserveSanitizesAndBoundsLabels(t *testing.T) {
	m := NewMetrics()
	m.SetEnabled(true)
	long := strings.Repeat("x", 200)
	noisy := "  gpt\t4o\n\r  mini  "
	m.Observe(time.Second, Usage{
		Operation:     long,
		Provider:      noisy,
		RequestModel:  "",
		ResponseModel: "\x00\x01",
	}, nil)

	durations := gatherHistogram(t, m.Collectors(), "gen_ai_client_operation_duration_seconds")
	if len(durations) != 1 {
		t.Fatalf("duration series = %d, want 1", len(durations))
	}
	for key, metric := range durations {
		labels := make(map[string]string)
		for _, label := range metric.GetLabel() {
			labels[label.GetName()] = label.GetValue()
		}
		if got := labels["gen_ai_operation_name"]; utf8.RuneCountInString(got) != maxLabelRunes {
			t.Fatalf("operation label length = %d, want %d", utf8.RuneCountInString(got), maxLabelRunes)
		}
		if got := labels["gen_ai_provider_name"]; got != "gpt 4o mini" {
			t.Fatalf("provider label = %q, want sanitized %q (%s)", got, "gpt 4o mini", key)
		}
		if got := labels["gen_ai_request_model"]; got != defaultValue {
			t.Fatalf("empty request model = %q, want %q", got, defaultValue)
		}
		if got := labels["gen_ai_response_model"]; got != defaultValue {
			t.Fatalf("control-only response model = %q, want %q", got, defaultValue)
		}
	}

	// Values beyond the per-field cap collapse into "other".
	for i := 0; i < maxDistinctLabelValues+10; i++ {
		m.Observe(time.Second, Usage{Operation: "op-" + strings.Repeat("a", i%5) + string(rune('A'+i%26)) + string(rune('a'+i/26))}, nil)
	}
	durations = gatherHistogram(t, m.Collectors(), "gen_ai_client_operation_duration_seconds")
	other := 0
	for _, metric := range durations {
		for _, label := range metric.GetLabel() {
			if label.GetName() == "gen_ai_operation_name" && label.GetValue() == "other" {
				other++
			}
		}
	}
	if other == 0 {
		t.Fatal("expected overflow operation labels to collapse into other")
	}
	if len(durations) > maxDistinctLabelValues+2 {
		t.Fatalf("operation cardinality is unbounded: %d series", len(durations))
	}
}

func TestPackageDefaultsAreDisabled(t *testing.T) {
	Reset()
	SetEnabled(false)
	t.Cleanup(func() {
		SetEnabled(false)
		Reset()
	})
	if Enabled() {
		t.Fatal("package default should be disabled")
	}
	Observe(time.Second, Usage{Operation: "chat", InputTokens: 10}, nil)
	if got := gatherHistogram(t, Collectors(), "gen_ai_client_operation_duration_seconds"); len(got) != 0 {
		t.Fatalf("disabled package default recorded %d series", len(got))
	}
	SetEnabled(true)
	Observe(time.Second, Usage{Operation: "chat", InputTokens: 10}, nil)
	if got := gatherHistogram(t, Collectors(), "gen_ai_client_operation_duration_seconds"); len(got) != 1 {
		t.Fatalf("enabled package default recorded %d series, want 1", len(got))
	}
	Reset()
	if got := gatherHistogram(t, Collectors(), "gen_ai_client_operation_duration_seconds"); len(got) != 0 {
		t.Fatalf("reset package default recorded %d series", len(got))
	}
}

func TestObserveOperationFallback(t *testing.T) {
	m := NewMetrics()
	m.SetEnabled(true)
	m.ObserveOperation("transcribe", time.Second, Usage{InputTokens: 5}, nil)
	m.ObserveOperation("transcribe", time.Second, Usage{Operation: "chat", InputTokens: 5}, nil)

	durations := gatherHistogram(t, m.Collectors(), "gen_ai_client_operation_duration_seconds")
	if len(durations) != 2 {
		t.Fatalf("duration series = %d, want 2", len(durations))
	}
	var fallback, reported bool
	for key := range durations {
		if strings.Contains(key, "gen_ai_operation_name=transcribe") {
			fallback = true
		}
		if strings.Contains(key, "gen_ai_operation_name=chat") {
			reported = true
		}
	}
	if !fallback || !reported {
		t.Fatalf("fallback=%v reported=%v, want both", fallback, reported)
	}
}

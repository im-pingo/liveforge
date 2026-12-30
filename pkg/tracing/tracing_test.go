package tracing

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type capturedKV struct {
	Key   string         `json:"key"`
	Value map[string]any `json:"value"`
}

type capturedEvent struct {
	TimeUnixNano string       `json:"timeUnixNano"`
	Name         string       `json:"name"`
	Attributes   []capturedKV `json:"attributes"`
}

type capturedStatus struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type capturedSpan struct {
	TraceID           string          `json:"traceId"`
	SpanID            string          `json:"spanId"`
	ParentSpanID      string          `json:"parentSpanId"`
	Name              string          `json:"name"`
	Kind              int             `json:"kind"`
	StartTimeUnixNano string          `json:"startTimeUnixNano"`
	EndTimeUnixNano   string          `json:"endTimeUnixNano"`
	Attributes        []capturedKV    `json:"attributes"`
	Status            *capturedStatus `json:"status"`
	Events            []capturedEvent `json:"events"`
}

type capturedPayload struct {
	ResourceSpans []struct {
		Resource struct {
			Attributes []capturedKV `json:"attributes"`
		} `json:"resource"`
		ScopeSpans []struct {
			Scope struct {
				Name string `json:"name"`
			} `json:"scope"`
			Spans []capturedSpan `json:"spans"`
		} `json:"scopeSpans"`
	} `json:"resourceSpans"`
}

// newOTLPCollector starts an OTLP/HTTP JSON receiver that records every
// exported payload.
func newOTLPCollector(t *testing.T) (*httptest.Server, string, func() []capturedPayload) {
	t.Helper()
	var mu sync.Mutex
	var payloads []capturedPayload
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("export method = %q, want POST", r.Method)
		}
		if r.URL.Path != "/v1/traces" {
			t.Errorf("export path = %q, want /v1/traces", r.URL.Path)
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("export content-type = %q, want application/json", ct)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read export body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var payload capturedPayload
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Errorf("decode export payload: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		payloads = append(payloads, payload)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	collect := func() []capturedPayload {
		mu.Lock()
		defer mu.Unlock()
		out := make([]capturedPayload, len(payloads))
		copy(out, payloads)
		return out
	}
	return srv, srv.URL + "/v1/traces", collect
}

func allCapturedSpans(payloads []capturedPayload) []capturedSpan {
	var spans []capturedSpan
	for _, p := range payloads {
		for _, rs := range p.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				spans = append(spans, ss.Spans...)
			}
		}
	}
	return spans
}

func capturedSpanByName(t *testing.T, spans []capturedSpan, name string) capturedSpan {
	t.Helper()
	for _, sp := range spans {
		if sp.Name == name {
			return sp
		}
	}
	names := make([]string, 0, len(spans))
	for _, sp := range spans {
		names = append(names, sp.Name)
	}
	t.Fatalf("span %q not exported; have %v", name, names)
	return capturedSpan{}
}

// capturedAttrs flattens OTLP attributes into "key|valueField" -> value so
// each test can assert the exact wire type of every attribute.
func capturedAttrs(t *testing.T, attrs []capturedKV) map[string]any {
	t.Helper()
	out := make(map[string]any, len(attrs))
	for _, a := range attrs {
		if len(a.Value) != 1 {
			t.Errorf("attribute %q value = %v, want exactly one field", a.Key, a.Value)
		}
		for field, value := range a.Value {
			out[a.Key+"|"+field] = value
		}
	}
	return out
}

func enableTracing(t *testing.T, endpoint, service string, ratio float64) {
	t.Helper()
	if err := Configure(Config{Enabled: true, Endpoint: endpoint, ServiceName: service, SampleRatio: ratio}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = Shutdown(ctx)
	})
}

func stopTracing(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

func TestDisabledTracingIsNoop(t *testing.T) {
	if err := Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown with no tracer: %v", err)
	}
	ctx, span := Start(context.Background(), SpanKindServer, "GET /noop", String("k", "v"))
	if span.IsRecording() {
		t.Fatal("span records while tracing is disabled")
	}
	span.SetAttribute("k", "v")
	span.SetAttributes(String("a", "b"))
	span.SetName("renamed")
	span.RecordError(errors.New("boom"))
	span.SetStatusError("failed")
	span.End()

	nilCtx, span2 := Start(nil, SpanKindInternal, "nil context")
	if span2.IsRecording() {
		t.Fatal("span records with nil context while tracing is disabled")
	}
	span2.End()
	if nilCtx != nil {
		t.Fatal("disabled Start replaced the caller context")
	}

	h := http.Header{}
	Inject(ctx, h)
	if got := h.Get("traceparent"); got != "" {
		t.Fatalf("Inject wrote traceparent %q with tracing disabled", got)
	}
	if got := TraceID(ctx); got != "" {
		t.Fatalf("TraceID = %q with tracing disabled", got)
	}
	if SpanFromContext(ctx) != nil {
		t.Fatal("SpanFromContext returned a span with tracing disabled")
	}
	if _, ok := SpanContextFromContext(ctx); ok {
		t.Fatal("SpanContextFromContext reported a span with tracing disabled")
	}

	var nilSpan *Span
	nilSpan.SetAttribute("x", "y")
	nilSpan.SetAttributes(String("x", "y"))
	nilSpan.SetName("x")
	nilSpan.RecordError(errors.New("x"))
	nilSpan.SetStatusError("x")
	nilSpan.End()
	if nilSpan.IsRecording() {
		t.Fatal("nil span reports recording")
	}
}

func TestConfigureValidation(t *testing.T) {
	_ = Shutdown(context.Background())
	cases := []struct {
		name    string
		cfg     Config
		wantErr string
	}{
		{"missing scheme", Config{Enabled: true, Endpoint: "localhost:4318/v1/traces", SampleRatio: 1}, "tracing.endpoint"},
		{"unsupported scheme", Config{Enabled: true, Endpoint: "grpc://localhost:4317", SampleRatio: 1}, "tracing.endpoint"},
		{"missing host", Config{Enabled: true, Endpoint: "http:///v1/traces", SampleRatio: 1}, "tracing.endpoint"},
		{"ratio negative", Config{Enabled: true, SampleRatio: -0.1}, "tracing.sample_ratio"},
		{"ratio above one", Config{Enabled: true, SampleRatio: 1.5}, "tracing.sample_ratio"},
		{"ratio NaN", Config{Enabled: true, SampleRatio: math.NaN()}, "tracing.sample_ratio"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Configure(tc.cfg)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Configure() error = %v, want containing %q", err, tc.wantErr)
			}
		})
	}
	if global.Load() != nil {
		t.Fatal("invalid Configure left a tracer installed")
	}
	// Disabled configurations ignore the remaining fields.
	if err := Configure(Config{Enabled: false, Endpoint: "not a url", SampleRatio: 2}); err != nil {
		t.Fatalf("disabled Configure returned %v", err)
	}
}

func TestConfigureFillsDefaults(t *testing.T) {
	_ = Shutdown(context.Background())
	if err := Configure(Config{Enabled: true, SampleRatio: 1}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	tr := global.Load()
	if tr == nil {
		t.Fatal("no tracer installed")
	}
	if tr.cfg.Endpoint != DefaultEndpoint {
		t.Fatalf("endpoint = %q, want %q", tr.cfg.Endpoint, DefaultEndpoint)
	}
	if tr.cfg.ServiceName != DefaultServiceName {
		t.Fatalf("service name = %q, want %q", tr.cfg.ServiceName, DefaultServiceName)
	}
	stopTracing(t)
}

func TestExportsSpanPayload(t *testing.T) {
	srv, endpoint, collect := newOTLPCollector(t)
	enableTracing(t, endpoint, "liveforge-test", 1)

	before := time.Now()
	_, span := Start(context.Background(), SpanKindServer, "initial",
		String("http.request.method", "GET"),
		Int("route.count", 3),
		Float("sample.ratio", 0.5),
		Bool("cache.hit", true),
	)
	if !span.IsRecording() {
		t.Fatal("span is not recording")
	}
	span.SetAttribute("late", "value")
	span.SetAttribute("late.int", 7)
	span.SetAttribute("late.float", 1.25)
	span.SetAttribute("late.bool", false)
	span.SetAttribute("unsupported", struct{ A int }{A: 1})
	span.SetAttribute("", "ignored")
	span.SetName("GET /api/v1/things/{id}")
	span.SetStatusError("upstream failed")
	span.End()
	span.End() // idempotent

	stopTracing(t)
	payloads := collect()
	if len(payloads) != 1 {
		t.Fatalf("exported %d payloads, want 1", len(payloads))
	}
	spans := allCapturedSpans(payloads)
	if len(spans) != 1 {
		t.Fatalf("exported %d spans, want 1", len(spans))
	}
	sp := spans[0]
	if len(sp.TraceID) != 32 || !isLowerHex(sp.TraceID) || sp.TraceID == strings.Repeat("0", 32) {
		t.Fatalf("traceId = %q, want 32 lowercase hex chars", sp.TraceID)
	}
	if len(sp.SpanID) != 16 || !isLowerHex(sp.SpanID) || sp.SpanID == strings.Repeat("0", 16) {
		t.Fatalf("spanId = %q, want 16 lowercase hex chars", sp.SpanID)
	}
	if sp.ParentSpanID != "" {
		t.Fatalf("parentSpanId = %q, want empty for a root span", sp.ParentSpanID)
	}
	if sp.Name != "GET /api/v1/things/{id}" {
		t.Fatalf("name = %q", sp.Name)
	}
	if sp.Kind != int(SpanKindServer) {
		t.Fatalf("kind = %d, want %d", sp.Kind, int(SpanKindServer))
	}
	startNs, err := strconv.ParseInt(sp.StartTimeUnixNano, 10, 64)
	if err != nil {
		t.Fatalf("startTimeUnixNano = %q: %v", sp.StartTimeUnixNano, err)
	}
	endNs, err := strconv.ParseInt(sp.EndTimeUnixNano, 10, 64)
	if err != nil {
		t.Fatalf("endTimeUnixNano = %q: %v", sp.EndTimeUnixNano, err)
	}
	if startNs < before.Add(-time.Second).UnixNano() || startNs > time.Now().UnixNano() {
		t.Fatalf("startTimeUnixNano = %d, outside the expected window", startNs)
	}
	if endNs < startNs {
		t.Fatalf("endTimeUnixNano %d before startTimeUnixNano %d", endNs, startNs)
	}
	attrs := capturedAttrs(t, sp.Attributes)
	wantAttrs := map[string]any{
		"http.request.method|stringValue": "GET",
		"route.count|intValue":            "3",
		"sample.ratio|doubleValue":        0.5,
		"cache.hit|boolValue":             true,
		"late|stringValue":                "value",
		"late.int|intValue":               "7",
		"late.float|doubleValue":          1.25,
		"late.bool|boolValue":             false,
	}
	for key, want := range wantAttrs {
		got, ok := attrs[key]
		if !ok {
			t.Errorf("missing attribute %q in %v", key, attrs)
			continue
		}
		if got != want {
			t.Errorf("attribute %q = %#v, want %#v", key, got, want)
		}
	}
	if _, ok := attrs["unsupported|stringValue"]; ok {
		t.Error("unsupported attribute value was exported")
	}
	if _, ok := attrs["|stringValue"]; ok {
		t.Error("empty attribute key was exported")
	}
	if len(attrs) != len(wantAttrs) {
		t.Errorf("exported %d attributes, want %d: %v", len(attrs), len(wantAttrs), attrs)
	}
	if sp.Status == nil || sp.Status.Code != 2 || sp.Status.Message != "upstream failed" {
		t.Fatalf("status = %+v, want error status with message", sp.Status)
	}

	rs := payloads[0].ResourceSpans[0]
	resAttrs := capturedAttrs(t, rs.Resource.Attributes)
	if resAttrs["service.name|stringValue"] != "liveforge-test" {
		t.Fatalf("service.name = %v", resAttrs["service.name|stringValue"])
	}
	if rs.ScopeSpans[0].Scope.Name != "liveforge" {
		t.Fatalf("scope name = %q, want liveforge", rs.ScopeSpans[0].Scope.Name)
	}
	_ = srv
}

func TestChildSpansInheritParentTrace(t *testing.T) {
	_, endpoint, collect := newOTLPCollector(t)
	enableTracing(t, endpoint, "liveforge-test", 1)

	ctx, root := Start(context.Background(), SpanKindServer, "root")
	ctx, child := Start(ctx, SpanKindInternal, "child")
	_, grandchild := Start(ctx, SpanKindClient, "grandchild")
	grandchild.End()
	child.End()
	root.End()
	stopTracing(t)

	spans := allCapturedSpans(collect())
	if len(spans) != 3 {
		t.Fatalf("exported %d spans, want 3", len(spans))
	}
	r := capturedSpanByName(t, spans, "root")
	c := capturedSpanByName(t, spans, "child")
	g := capturedSpanByName(t, spans, "grandchild")
	if r.ParentSpanID != "" {
		t.Fatalf("root parentSpanId = %q", r.ParentSpanID)
	}
	if c.TraceID != r.TraceID {
		t.Fatalf("child traceId = %q, want %q", c.TraceID, r.TraceID)
	}
	if c.ParentSpanID != r.SpanID {
		t.Fatalf("child parentSpanId = %q, want %q", c.ParentSpanID, r.SpanID)
	}
	if c.SpanID == r.SpanID || c.SpanID == "" {
		t.Fatalf("child spanId = %q collides with root", c.SpanID)
	}
	if g.TraceID != r.TraceID || g.ParentSpanID != c.SpanID {
		t.Fatalf("grandchild trace/parent = %q/%q, want %q/%q", g.TraceID, g.ParentSpanID, r.TraceID, c.SpanID)
	}
	if g.Kind != int(SpanKindClient) {
		t.Fatalf("grandchild kind = %d, want %d", g.Kind, int(SpanKindClient))
	}
}

func TestSamplingDropsWhenRatioZero(t *testing.T) {
	_, endpoint, collect := newOTLPCollector(t)
	enableTracing(t, endpoint, "liveforge-test", 0)

	ctx, span := Start(context.Background(), SpanKindInternal, "dropped")
	if span.IsRecording() {
		t.Fatal("sample_ratio 0 recorded a span")
	}
	sc, ok := SpanContextFromContext(ctx)
	if !ok || !sc.IsValid() || sc.Sampled {
		t.Fatalf("span context = %+v, ok = %v, want valid unsampled", sc, ok)
	}
	if TraceID(ctx) == "" {
		t.Fatal("unsampled span context lost its trace id")
	}
	_, child := Start(ctx, SpanKindInternal, "child")
	if child.IsRecording() {
		t.Fatal("child of an unsampled parent recorded a span")
	}
	span.End()
	child.End()
	stopTracing(t)
	if spans := allCapturedSpans(collect()); len(spans) != 0 {
		t.Fatalf("exported %d spans with sample_ratio 0", len(spans))
	}
}

func TestRecordErrorAddsExceptionEvent(t *testing.T) {
	_, endpoint, collect := newOTLPCollector(t)
	enableTracing(t, endpoint, "liveforge-test", 1)

	_, span := Start(context.Background(), SpanKindClient, "backend call")
	span.RecordError(errors.New("connection refused"))
	span.RecordError(nil) // ignored
	span.End()
	stopTracing(t)

	spans := allCapturedSpans(collect())
	if len(spans) != 1 {
		t.Fatalf("exported %d spans, want 1", len(spans))
	}
	sp := spans[0]
	if len(sp.Events) != 1 {
		t.Fatalf("events = %+v, want 1 exception event", sp.Events)
	}
	ev := sp.Events[0]
	if ev.Name != "exception" {
		t.Fatalf("event name = %q, want exception", ev.Name)
	}
	if _, err := strconv.ParseInt(ev.TimeUnixNano, 10, 64); err != nil {
		t.Fatalf("event timeUnixNano = %q: %v", ev.TimeUnixNano, err)
	}
	attrs := capturedAttrs(t, ev.Attributes)
	if attrs["exception.type|stringValue"] != "*errors.errorString" {
		t.Fatalf("exception.type = %v", attrs["exception.type|stringValue"])
	}
	if attrs["exception.message|stringValue"] != "connection refused" {
		t.Fatalf("exception.message = %v", attrs["exception.message|stringValue"])
	}
	if sp.Status != nil {
		t.Fatalf("RecordError changed status to %+v", sp.Status)
	}
}

func TestParseTraceparent(t *testing.T) {
	valid := []struct {
		raw      string
		traceHex string
		spanHex  string
		sampled  bool
	}{
		{"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01", "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7", true},
		{"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-00", "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7", false},
		{"  00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01  ", "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7", true},
		{"01-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01-extra", "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7", true},
	}
	for _, tc := range valid {
		sc, ok := ParseTraceparent(tc.raw)
		if !ok {
			t.Errorf("ParseTraceparent(%q) rejected a valid header", tc.raw)
			continue
		}
		if sc.TraceIDHex() != tc.traceHex || sc.SpanIDHex() != tc.spanHex || sc.Sampled != tc.sampled {
			t.Errorf("ParseTraceparent(%q) = trace %s span %s sampled %v", tc.raw, sc.TraceIDHex(), sc.SpanIDHex(), sc.Sampled)
		}
	}

	invalid := []string{
		"",
		"garbage",
		"00-4bf92f3577b34da6a3ce929d0e0e473-00f067aa0ba902b7-01",
		"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b-01",
		"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-1",
		"00-00000000000000000000000000000000-00f067aa0ba902b7-01",
		"00-4bf92f3577b34da6a3ce929d0e0e4736-0000000000000000-01",
		"ff-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		"00-4BF92F3577B34DA6A3CE929D0E0E4736-00f067aa0ba902b7-01",
		"00-4bf92f3577b34da6a3ce929d0e0e473g-00f067aa0ba902b7-01",
		"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01-extra",
		"0-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
	}
	for _, raw := range invalid {
		if sc, ok := ParseTraceparent(raw); ok {
			t.Errorf("ParseTraceparent(%q) = %+v, true; want invalid", raw, sc)
		}
	}
}

func TestInjectPropagatesCurrentSpan(t *testing.T) {
	_, endpoint, _ := newOTLPCollector(t)
	enableTracing(t, endpoint, "liveforge-test", 1)

	ctx, span := Start(context.Background(), SpanKindServer, "root")
	sc, ok := SpanContextFromContext(ctx)
	if !ok {
		t.Fatal("span context missing from Start context")
	}
	h := http.Header{}
	Inject(ctx, h)
	want := "00-" + sc.TraceIDHex() + "-" + sc.SpanIDHex() + "-01"
	if got := h.Get("traceparent"); got != want {
		t.Fatalf("traceparent = %q, want %q", got, want)
	}
	parsed, ok := ParseTraceparent(want)
	if !ok || parsed.TraceID != sc.TraceID || parsed.SpanID != sc.SpanID || !parsed.Sampled {
		t.Fatalf("round trip of %q = %+v, ok = %v", want, parsed, ok)
	}
	span.End()
	stopTracing(t)

	empty := http.Header{}
	Inject(context.Background(), empty)
	Inject(nil, empty)
	Inject(ctx, nil)
	if got := empty.Get("traceparent"); got != "" {
		t.Fatalf("Inject wrote %q without a span context", got)
	}
}

func TestHTTPMiddlewareRecordsServerSpans(t *testing.T) {
	_, endpoint, collect := newOTLPCollector(t)
	enableTracing(t, endpoint, "liveforge-test", 1)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/things/{id}", func(w http.ResponseWriter, r *http.Request) {
		span := SpanFromContext(r.Context())
		if span == nil || !span.IsRecording() {
			t.Errorf("handler has no recording span")
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		span.SetAttribute("thing.id", r.PathValue("id"))
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /boom", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	mux.HandleFunc("GET /panic", func(w http.ResponseWriter, r *http.Request) {
		panic("kaboom")
	})
	mux.HandleFunc("GET /skip", func(w http.ResponseWriter, r *http.Request) {
		if SpanFromContext(r.Context()) != nil {
			t.Errorf("skipped request has a span")
		}
		w.WriteHeader(http.StatusNoContent)
	})
	handler := HTTPMiddleware(mux, func(r *http.Request) bool { return r.URL.Path == "/skip" })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { _ = recover() }()
		handler.ServeHTTP(w, r)
	}))
	defer srv.Close()

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/things/42", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request with traceparent: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status = %d, want 201", resp.StatusCode)
	}

	resp, err = http.Get(srv.URL + "/boom")
	if err != nil {
		t.Fatalf("boom request: %v", err)
	}
	resp.Body.Close()

	resp, err = http.Get(srv.URL + "/skip")
	if err != nil {
		t.Fatalf("skip request: %v", err)
	}
	resp.Body.Close()

	resp, err = http.Get(srv.URL + "/panic")
	if err == nil {
		resp.Body.Close()
	}

	stopTracing(t)
	spans := allCapturedSpans(collect())
	if len(spans) != 3 {
		names := make([]string, 0, len(spans))
		for _, sp := range spans {
			names = append(names, sp.Name)
		}
		t.Fatalf("exported %d spans (%v), want 3", len(spans), names)
	}

	thing := capturedSpanByName(t, spans, "GET /api/v1/things/{id}")
	if thing.TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("traceId = %q, want incoming trace id", thing.TraceID)
	}
	if thing.ParentSpanID != "00f067aa0ba902b7" {
		t.Fatalf("parentSpanId = %q, want incoming span id", thing.ParentSpanID)
	}
	if thing.Kind != int(SpanKindServer) {
		t.Fatalf("kind = %d, want server", thing.Kind)
	}
	attrs := capturedAttrs(t, thing.Attributes)
	if attrs["http.request.method|stringValue"] != "GET" {
		t.Errorf("http.request.method = %v", attrs["http.request.method|stringValue"])
	}
	if attrs["url.path|stringValue"] != "/api/v1/things/42" {
		t.Errorf("url.path = %v", attrs["url.path|stringValue"])
	}
	if attrs["http.route|stringValue"] != "GET /api/v1/things/{id}" {
		t.Errorf("http.route = %v", attrs["http.route|stringValue"])
	}
	if attrs["http.response.status_code|intValue"] != "201" {
		t.Errorf("http.response.status_code = %v", attrs["http.response.status_code|intValue"])
	}
	if attrs["thing.id|stringValue"] != "42" {
		t.Errorf("thing.id = %v", attrs["thing.id|stringValue"])
	}
	if thing.Status != nil && thing.Status.Code == 2 {
		t.Errorf("2xx request marked as error status: %+v", thing.Status)
	}

	boom := capturedSpanByName(t, spans, "GET /boom")
	if boom.ParentSpanID != "" {
		t.Fatalf("boom parentSpanId = %q, want none", boom.ParentSpanID)
	}
	if len(boom.TraceID) != 32 || !isLowerHex(boom.TraceID) {
		t.Fatalf("boom traceId = %q", boom.TraceID)
	}
	boomAttrs := capturedAttrs(t, boom.Attributes)
	if boomAttrs["http.response.status_code|intValue"] != "500" {
		t.Errorf("boom status attr = %v", boomAttrs["http.response.status_code|intValue"])
	}
	if boom.Status == nil || boom.Status.Code != 2 {
		t.Errorf("boom status = %+v, want error", boom.Status)
	}

	panicSpan := capturedSpanByName(t, spans, "GET /panic")
	if panicSpan.Status == nil || panicSpan.Status.Code != 2 {
		t.Errorf("panic status = %+v, want error", panicSpan.Status)
	}
	if len(panicSpan.Events) == 0 || panicSpan.Events[0].Name != "exception" {
		t.Errorf("panic events = %+v, want exception event", panicSpan.Events)
	}
	if evAttrs := capturedAttrs(t, panicSpan.Events[0].Attributes); evAttrs["exception.message|stringValue"] != "panic: kaboom" {
		t.Errorf("panic exception.message = %v", evAttrs["exception.message|stringValue"])
	}
}

func TestHTTPMiddlewareRespectsUnsampledParent(t *testing.T) {
	_, endpoint, collect := newOTLPCollector(t)
	enableTracing(t, endpoint, "liveforge-test", 1)

	var seen *Span
	mux := http.NewServeMux()
	mux.HandleFunc("GET /inside", func(w http.ResponseWriter, r *http.Request) {
		seen = SpanFromContext(r.Context())
		// Injecting should still propagate the upstream traceparent flags.
		h := http.Header{}
		Inject(r.Context(), h)
		w.Header().Set("X-Traceparent", h.Get("traceparent"))
		w.WriteHeader(http.StatusOK)
	})
	srv := httptest.NewServer(HTTPMiddleware(mux, nil))
	defer srv.Close()

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/inside", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-00")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	resp.Body.Close()
	if seen != nil {
		t.Fatal("unsampled upstream request recorded a span")
	}
	got := resp.Header.Get("X-Traceparent")
	parts := strings.Split(got, "-")
	if len(parts) != 4 || parts[0] != "00" || parts[1] != "4bf92f3577b34da6a3ce929d0e0e4736" || parts[3] != "00" {
		t.Fatalf("propagated traceparent = %q, want same trace id with flags 00", got)
	}
	if parts[2] == "00f067aa0ba902b7" || len(parts[2]) != 16 {
		t.Fatalf("propagated span id = %q, want a fresh non-parent span id", parts[2])
	}
	stopTracing(t)
	if spans := allCapturedSpans(collect()); len(spans) != 0 {
		t.Fatalf("exported %d spans for an unsampled parent", len(spans))
	}
}

func TestHTTPMiddlewareDisabledPassesThrough(t *testing.T) {
	_ = Shutdown(context.Background())
	called := false
	mux := http.NewServeMux()
	mux.HandleFunc("GET /plain", func(w http.ResponseWriter, r *http.Request) {
		called = true
		if SpanFromContext(r.Context()) != nil {
			t.Error("disabled middleware attached a span")
		}
		w.WriteHeader(http.StatusOK)
	})
	srv := httptest.NewServer(HTTPMiddleware(mux, nil))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/plain")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !called {
		t.Fatal("handler not called")
	}
}

func TestShutdownFlushesBatchedSpans(t *testing.T) {
	_, endpoint, collect := newOTLPCollector(t)
	enableTracing(t, endpoint, "liveforge-test", 1)
	const total = 150
	for i := 0; i < total; i++ {
		_, sp := Start(context.Background(), SpanKindInternal, "burst")
		sp.End()
	}
	stopTracing(t)
	spans := allCapturedSpans(collect())
	if len(spans) != total {
		t.Fatalf("exported %d spans, want %d", len(spans), total)
	}
	// After Shutdown, new spans are no-ops.
	_, after := Start(context.Background(), SpanKindInternal, "after")
	if after.IsRecording() {
		t.Fatal("span recorded after Shutdown")
	}
	after.End()
}

func TestExporterFailureDoesNotFailShutdown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	enableTracing(t, srv.URL+"/v1/traces", "liveforge-test", 1)
	_, span := Start(context.Background(), SpanKindInternal, "fails")
	span.End()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown with failing exporter: %v", err)
	}
}

func TestShutdownWithUnreachableExporter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL + "/v1/traces"
	srv.Close()
	enableTracing(t, url, "liveforge-test", 1)
	_, span := Start(context.Background(), SpanKindInternal, "unreachable")
	span.End()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown with unreachable exporter: %v", err)
	}
}

func TestBatchThresholdFlushesWhenBatchIsFull(t *testing.T) {
	tr := newTracer(Config{Enabled: true, Endpoint: "http://127.0.0.1:1/v1/traces", ServiceName: "test"}, &http.Client{}, 64)
	tr.batchSize = 4
	batches := make(chan int, 8)
	tr.exportFn = func(ctx context.Context, spans []spanData) error {
		batches <- len(spans)
		return nil
	}
	go tr.run()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = tr.shutdown(ctx)
	}()
	for i := 0; i < 10; i++ {
		tr.enqueue(spanData{name: "s"})
	}
	for i := 0; i < 2; i++ {
		select {
		case n := <-batches:
			if n != 4 {
				t.Fatalf("batch %d size = %d, want 4", i, n)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("batch %d was not flushed at the batch threshold", i)
		}
	}
}

func TestQueueOverflowDropsSpans(t *testing.T) {
	tr := newTracer(Config{Enabled: true, Endpoint: "http://127.0.0.1:1/v1/traces", ServiceName: "test"}, &http.Client{}, 2)
	tr.batchSize = 1
	started := make(chan struct{})
	release := make(chan struct{})
	tr.exportFn = func(ctx context.Context, spans []spanData) error {
		select {
		case <-started:
		default:
			close(started)
		}
		<-release
		return nil
	}
	go tr.run()
	tr.enqueue(spanData{name: "blocker"})
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("exporter did not start")
	}
	for i := 0; i < 20; i++ {
		tr.enqueue(spanData{name: "queued"})
	}
	if got := tr.dropped.Load(); got == 0 {
		t.Fatal("expected dropped spans when the export queue is full")
	}
	close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := tr.shutdown(ctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
}

func TestConfigureReplacesPreviousTracer(t *testing.T) {
	_, firstURL, firstCollect := newOTLPCollector(t)
	_, secondURL, secondCollect := newOTLPCollector(t)
	if err := Configure(Config{Enabled: true, Endpoint: firstURL, ServiceName: "first", SampleRatio: 1}); err != nil {
		t.Fatalf("Configure first: %v", err)
	}
	_, first := Start(context.Background(), SpanKindInternal, "first-span")
	first.End()
	if err := Configure(Config{Enabled: true, Endpoint: secondURL, ServiceName: "second", SampleRatio: 1}); err != nil {
		t.Fatalf("Configure second: %v", err)
	}
	_, second := Start(context.Background(), SpanKindInternal, "second-span")
	second.End()
	stopTracing(t)

	if spans := allCapturedSpans(firstCollect()); len(spans) != 1 || spans[0].Name != "first-span" {
		t.Fatalf("first collector spans = %+v, want the flushed first-span", spans)
	}
	if spans := allCapturedSpans(secondCollect()); len(spans) != 1 || spans[0].Name != "second-span" {
		t.Fatalf("second collector spans = %+v, want second-span", spans)
	}
}

func TestEnabledReflectsConfiguration(t *testing.T) {
	if err := Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown with no tracer: %v", err)
	}
	if Enabled() {
		t.Fatal("tracing reports enabled before Configure")
	}
	_, endpoint, _ := newOTLPCollector(t)
	if err := Configure(Config{Enabled: true, Endpoint: endpoint, ServiceName: "enabled-test", SampleRatio: 1}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if !Enabled() {
		t.Fatal("tracing reports disabled after Configure")
	}
	if err := Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if Enabled() {
		t.Fatal("tracing reports enabled after Shutdown")
	}
}

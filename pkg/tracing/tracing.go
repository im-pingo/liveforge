// Package tracing is a small dependency-free OpenTelemetry exporter for
// LiveForge. Spans are sampled, buffered in a bounded queue, and exported in
// batches as OTLP/HTTP JSON to an OpenTelemetry Collector or any OTLP/HTTP
// compatible backend. When tracing is disabled every operation is a no-op.
package tracing

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	// DefaultEndpoint is the standard OpenTelemetry Collector OTLP/HTTP trace
	// receiver.
	DefaultEndpoint = "http://localhost:4318/v1/traces"
	// DefaultServiceName is reported as resource service.name when the
	// configuration leaves it empty.
	DefaultServiceName = "liveforge"

	defaultQueueSize     = 2048
	defaultBatchSize     = 64
	defaultFlushInterval = 2 * time.Second
	defaultExportTimeout = 5 * time.Second

	shutdownFlushTimeout = 2 * time.Second
	maxTraceparentBytes  = 512

	maxSpanNameBytes     = 256
	maxSpanAttributes    = 128
	maxSpanEvents        = 16
	maxAttributeKeyBytes = 128
	maxAttributeStrBytes = 2048
	maxErrorMessageBytes = 1024

	statusCodeUnset = 0
	statusCodeError = 2
)

// Config controls the process-wide tracer. It mirrors the tracing section of
// the server configuration.
type Config struct {
	// Enabled turns on span collection and export.
	Enabled bool
	// Endpoint is the full OTLP/HTTP traces URL, for example
	// http://localhost:4318/v1/traces.
	Endpoint string
	// ServiceName is reported as the resource service.name attribute.
	ServiceName string
	// SampleRatio is the fraction of root traces to record, in [0, 1].
	SampleRatio float64
}

// SpanKind matches the OTLP SpanKind enum values used on the wire.
type SpanKind int

// Span kinds exported on the wire.
const (
	SpanKindInternal SpanKind = 1
	SpanKindServer   SpanKind = 2
	SpanKindClient   SpanKind = 3
)

// Attribute is a key/value pair attached to a span or event.
type Attribute struct {
	Key   string
	Value any
}

// String returns a string attribute.
func String(key, value string) Attribute { return Attribute{Key: key, Value: value} }

// Int returns a 64-bit integer attribute.
func Int(key string, value int64) Attribute { return Attribute{Key: key, Value: value} }

// Float returns a double attribute.
func Float(key string, value float64) Attribute { return Attribute{Key: key, Value: value} }

// Bool returns a boolean attribute.
func Bool(key string, value bool) Attribute { return Attribute{Key: key, Value: value} }

const (
	attrKindString byte = 's'
	attrKindInt    byte = 'i'
	attrKindDouble byte = 'd'
	attrKindBool   byte = 'b'
)

type attrValue struct {
	kind byte
	str  string
	i64  int64
	f64  float64
	b    bool
}

type keyValue struct {
	key   string
	value attrValue
}

type spanEvent struct {
	time       time.Time
	name       string
	attributes []keyValue
}

type spanData struct {
	traceID       string
	spanID        string
	parentSpanID  string
	name          string
	kind          SpanKind
	start         time.Time
	end           time.Time
	attributes    []keyValue
	statusCode    int
	statusMessage string
	events        []spanEvent
}

// Span is an in-flight trace span. A nil *Span and a span created while
// tracing is disabled are safe no-ops.
type Span struct {
	tracer *tracer

	mu    sync.Mutex
	data  spanData
	ended bool
}

var noopSpan = &Span{}

// IsRecording reports whether the span collects attributes and will be
// exported.
func (s *Span) IsRecording() bool {
	return s != nil && s.tracer != nil
}

// SetName overrides the span name until End.
func (s *Span) SetName(name string) {
	if !s.IsRecording() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	s.data.name = truncate(name, maxSpanNameBytes)
}

// SetAttribute attaches an attribute to the span. Supported values are
// string, bool, integer types, float types, time.Duration, and fmt.Stringer;
// other values are ignored. NaN and infinite floats are ignored.
func (s *Span) SetAttribute(key string, value any) {
	if !s.IsRecording() || key == "" {
		return
	}
	kv, ok := makeKeyValue(key, value)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	s.setAttributeLocked(kv)
}

// SetAttributes attaches several attributes at once.
func (s *Span) SetAttributes(attrs ...Attribute) {
	if !s.IsRecording() {
		return
	}
	values := make([]keyValue, 0, len(attrs))
	for _, a := range attrs {
		if a.Key == "" {
			continue
		}
		if kv, ok := makeKeyValue(a.Key, a.Value); ok {
			values = append(values, kv)
		}
	}
	if len(values) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	for _, kv := range values {
		s.setAttributeLocked(kv)
	}
}

func (s *Span) setAttributeLocked(kv keyValue) {
	for i := range s.data.attributes {
		if s.data.attributes[i].key == kv.key {
			s.data.attributes[i] = kv
			return
		}
	}
	if len(s.data.attributes) >= maxSpanAttributes {
		return
	}
	s.data.attributes = append(s.data.attributes, kv)
}

// RecordError records an exception event on the span. It does not change the
// span status; call SetStatusError for that.
func (s *Span) RecordError(err error) {
	if err == nil || !s.IsRecording() {
		return
	}
	now := time.Now()
	attrs := []keyValue{
		{key: "exception.type", value: attrValue{kind: attrKindString, str: truncate(fmt.Sprintf("%T", err), maxAttributeStrBytes)}},
		{key: "exception.message", value: attrValue{kind: attrKindString, str: truncate(err.Error(), maxErrorMessageBytes)}},
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended || len(s.data.events) >= maxSpanEvents {
		return
	}
	s.data.events = append(s.data.events, spanEvent{time: now, name: "exception", attributes: attrs})
}

// SetStatusError marks the span as failed with the given message.
func (s *Span) SetStatusError(message string) {
	if !s.IsRecording() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	s.data.statusCode = statusCodeError
	s.data.statusMessage = truncate(message, maxErrorMessageBytes)
}

// End finishes the span and queues it for export. Calling End more than once
// is safe; only the first call has an effect.
func (s *Span) End() {
	if !s.IsRecording() {
		return
	}
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.ended = true
	if s.data.end.IsZero() {
		s.data.end = time.Now()
	}
	if s.data.end.Before(s.data.start) {
		s.data.end = s.data.start
	}
	data := s.data
	tr := s.tracer
	s.mu.Unlock()
	tr.enqueue(data)
}

// SpanContext identifies a trace and the active span within it.
type SpanContext struct {
	TraceID [16]byte
	SpanID  [8]byte
	Sampled bool
}

// IsValid reports whether both ids are non-zero.
func (sc SpanContext) IsValid() bool {
	return sc.TraceID != ([16]byte{}) && sc.SpanID != ([8]byte{})
}

// TraceIDHex returns the lowercase hex encoding of the trace id.
func (sc SpanContext) TraceIDHex() string { return hex.EncodeToString(sc.TraceID[:]) }

// SpanIDHex returns the lowercase hex encoding of the span id.
func (sc SpanContext) SpanIDHex() string { return hex.EncodeToString(sc.SpanID[:]) }

type activeSpanKey struct{}

type activeSpan struct {
	sc   SpanContext
	span *Span
}

func activeFromContext(ctx context.Context) (activeSpan, bool) {
	if ctx == nil {
		return activeSpan{}, false
	}
	a, ok := ctx.Value(activeSpanKey{}).(activeSpan)
	return a, ok
}

// Start begins a span. When tracing is disabled the returned span is a no-op
// and the context is returned unchanged.
func Start(ctx context.Context, kind SpanKind, name string, attrs ...Attribute) (context.Context, *Span) {
	tr := global.Load()
	if tr == nil {
		return ctx, noopSpan
	}
	if ctx == nil {
		ctx = context.Background()
	}
	parent, ok := activeFromContext(ctx)
	return startSpan(ctx, tr, parent.sc, ok && parent.sc.IsValid(), kind, name, attrs...)
}

func startSpan(ctx context.Context, tr *tracer, parent SpanContext, hasParent bool, kind SpanKind, name string, attrs ...Attribute) (context.Context, *Span) {
	var traceID [16]byte
	sampled := false
	parentSpanID := ""
	if hasParent && parent.IsValid() {
		traceID = parent.TraceID
		sampled = parent.Sampled
		parentSpanID = parent.SpanIDHex()
	} else {
		traceID = newTraceID()
		sampled = tr.sample()
	}
	spanID := newSpanID()
	sc := SpanContext{TraceID: traceID, SpanID: spanID, Sampled: sampled}
	if !sampled {
		return context.WithValue(ctx, activeSpanKey{}, activeSpan{sc: sc}), noopSpan
	}
	if kind < SpanKindInternal || kind > SpanKindClient {
		kind = SpanKindInternal
	}
	data := spanData{
		traceID:      sc.TraceIDHex(),
		spanID:       sc.SpanIDHex(),
		parentSpanID: parentSpanID,
		name:         truncate(name, maxSpanNameBytes),
		kind:         kind,
		start:        time.Now(),
	}
	sp := &Span{tracer: tr, data: data}
	sp.SetAttributes(attrs...)
	return context.WithValue(ctx, activeSpanKey{}, activeSpan{sc: sc, span: sp}), sp
}

// SpanFromContext returns the active recording span, or nil when the context
// carries no recording span.
func SpanFromContext(ctx context.Context) *Span {
	a, ok := activeFromContext(ctx)
	if !ok {
		return nil
	}
	return a.span
}

// SpanContextFromContext returns the active span context, including for
// unsampled traces.
func SpanContextFromContext(ctx context.Context) (SpanContext, bool) {
	a, ok := activeFromContext(ctx)
	if !ok || !a.sc.IsValid() {
		return SpanContext{}, false
	}
	return a.sc, true
}

// TraceID returns the hex trace id carried by ctx, or an empty string.
func TraceID(ctx context.Context) string {
	a, ok := activeFromContext(ctx)
	if !ok || !a.sc.IsValid() {
		return ""
	}
	return a.sc.TraceIDHex()
}

// ParseTraceparent parses a W3C traceparent header value. Version 00 and
// forward-compatible higher versions (except ff) are accepted; malformed,
// zero, uppercase, or oversized values are rejected.
func ParseTraceparent(raw string) (SpanContext, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxTraceparentBytes {
		return SpanContext{}, false
	}
	parts := strings.Split(raw, "-")
	if len(parts) < 4 {
		return SpanContext{}, false
	}
	version := parts[0]
	if len(version) != 2 || !isLowerHex(version) || version == "ff" {
		return SpanContext{}, false
	}
	if version == "00" && len(parts) != 4 {
		return SpanContext{}, false
	}
	traceHex, spanHex, flagsHex := parts[1], parts[2], parts[3]
	if len(traceHex) != 32 || !isLowerHex(traceHex) {
		return SpanContext{}, false
	}
	if len(spanHex) != 16 || !isLowerHex(spanHex) {
		return SpanContext{}, false
	}
	if len(flagsHex) != 2 || !isLowerHex(flagsHex) {
		return SpanContext{}, false
	}
	var sc SpanContext
	traceBytes, err := hex.DecodeString(traceHex)
	if err != nil || len(traceBytes) != len(sc.TraceID) {
		return SpanContext{}, false
	}
	copy(sc.TraceID[:], traceBytes)
	spanBytes, err := hex.DecodeString(spanHex)
	if err != nil || len(spanBytes) != len(sc.SpanID) {
		return SpanContext{}, false
	}
	copy(sc.SpanID[:], spanBytes)
	if !sc.IsValid() {
		return SpanContext{}, false
	}
	flags, err := hex.DecodeString(flagsHex)
	if err != nil || len(flags) != 1 {
		return SpanContext{}, false
	}
	sc.Sampled = flags[0]&0x01 == 0x01
	return sc, true
}

// Inject writes the W3C traceparent header for the active span context in ctx
// into h. It leaves h untouched when ctx carries no valid span context.
func Inject(ctx context.Context, h http.Header) {
	if h == nil {
		return
	}
	a, ok := activeFromContext(ctx)
	if !ok || !a.sc.IsValid() {
		return
	}
	flags := "00"
	if a.sc.Sampled {
		flags = "01"
	}
	h.Set("traceparent", "00-"+a.sc.TraceIDHex()+"-"+a.sc.SpanIDHex()+"-"+flags)
}

// HTTPMiddleware wraps next so every non-skipped request produces a server
// span. An incoming valid W3C traceparent header becomes the parent context.
// The span name and http.route attribute use the matched ServeMux pattern
// when one is available. The wrapped response writer preserves http.Flusher
// and http.Hijacker so streaming and WebSocket responses keep working.
func HTTPMiddleware(next http.Handler, skip func(*http.Request) bool) http.Handler {
	if next == nil {
		next = http.NotFoundHandler()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tr := global.Load()
		if tr == nil || (skip != nil && skip(r)) {
			next.ServeHTTP(w, r)
			return
		}
		var parent SpanContext
		hasParent := false
		if raw := r.Header.Get("traceparent"); raw != "" {
			if sc, ok := ParseTraceparent(raw); ok {
				parent, hasParent = sc, true
			}
		}
		ctx, span := startSpan(r.Context(), tr, parent, hasParent, SpanKindServer, r.Method+" "+r.URL.Path)
		span.SetAttributes(
			String("http.request.method", r.Method),
			String("url.path", r.URL.Path),
		)
		rec := &statusRecorder{ResponseWriter: w}
		request := r.WithContext(ctx)
		defer func() {
			if recovered := recover(); recovered != nil {
				span.RecordError(fmt.Errorf("panic: %v", recovered))
				span.SetStatusError("handler panic")
				status := rec.status
				if status == 0 {
					status = http.StatusInternalServerError
				}
				span.SetAttribute("http.response.status_code", int64(status))
				span.End()
				panic(recovered)
			}
			status := rec.status
			if status == 0 {
				status = http.StatusOK
			}
			span.SetAttribute("http.response.status_code", int64(status))
			if pattern := request.Pattern; pattern != "" {
				span.SetAttribute("http.route", pattern)
				name := r.Method + " " + pattern
				if strings.HasPrefix(pattern, r.Method+" ") {
					name = pattern
				}
				span.SetName(name)
			}
			if status >= 500 {
				span.SetAttribute("error.type", strconv.Itoa(status))
				span.SetStatusError("HTTP " + strconv.Itoa(status))
			}
			span.End()
		}()
		next.ServeHTTP(rec, request)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (w *statusRecorder) WriteHeader(code int) {
	// Informational responses do not determine the final status.
	if code >= 100 && code < 200 {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusRecorder) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(p)
}

func (w *statusRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusRecorder) Flush() {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := w.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, http.ErrNotSupported
}

var (
	globalMu sync.Mutex
	global   atomic.Pointer[tracer]
)

type tracer struct {
	cfg    Config
	client *http.Client

	queue chan spanData
	stop  chan struct{}
	done  chan struct{}

	dropped atomic.Uint64

	batchSize     int
	flushEvery    time.Duration
	exportTimeout time.Duration

	// exportFn overrides the network exporter in tests.
	exportFn func(ctx context.Context, spans []spanData) error

	stopOnce sync.Once
}

// Configure installs a new process-wide tracer, replacing and flushing any
// previous one. A disabled configuration stops the current tracer and returns
// nil without validating the remaining fields.
func Configure(cfg Config) error {
	if !cfg.Enabled {
		return Shutdown(context.Background())
	}
	cfg.Endpoint = strings.TrimSpace(cfg.Endpoint)
	if cfg.Endpoint == "" {
		cfg.Endpoint = DefaultEndpoint
	}
	if err := validateEndpoint(cfg.Endpoint); err != nil {
		return err
	}
	if math.IsNaN(cfg.SampleRatio) || cfg.SampleRatio < 0 || cfg.SampleRatio > 1 {
		return fmt.Errorf("tracing.sample_ratio must be between 0 and 1")
	}
	if strings.TrimSpace(cfg.ServiceName) == "" {
		cfg.ServiceName = DefaultServiceName
	}
	tr := newTracer(cfg, &http.Client{}, defaultQueueSize)
	go tr.run()
	globalMu.Lock()
	old := global.Swap(tr)
	globalMu.Unlock()
	if old != nil {
		ctx, cancel := context.WithTimeout(context.Background(), shutdownFlushTimeout)
		_ = old.shutdown(ctx)
		cancel()
	}
	return nil
}

// Enabled reports whether tracing has been configured and is exporting.
func Enabled() bool {
	return global.Load() != nil
}

// Shutdown stops the process-wide tracer, flushes queued spans, and returns
// once the exporter has finished or ctx is done.
func Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	globalMu.Lock()
	old := global.Swap(nil)
	globalMu.Unlock()
	if old == nil {
		return nil
	}
	return old.shutdown(ctx)
}

func validateEndpoint(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("tracing.endpoint must be an http or https URL")
	}
	return nil
}

func newTracer(cfg Config, client *http.Client, queueSize int) *tracer {
	if client == nil {
		client = &http.Client{}
	}
	if queueSize <= 0 {
		queueSize = defaultQueueSize
	}
	return &tracer{
		cfg:           cfg,
		client:        client,
		queue:         make(chan spanData, queueSize),
		stop:          make(chan struct{}),
		done:          make(chan struct{}),
		batchSize:     defaultBatchSize,
		flushEvery:    defaultFlushInterval,
		exportTimeout: defaultExportTimeout,
	}
}

func (t *tracer) enqueue(data spanData) {
	select {
	case t.queue <- data:
	default:
		t.dropped.Add(1)
	}
}

func (t *tracer) run() {
	defer close(t.done)
	ticker := time.NewTicker(t.flushEvery)
	defer ticker.Stop()
	batch := make([]spanData, 0, t.batchSize)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		if err := t.export(batch); err != nil {
			slog.Debug("trace export failed", "endpoint", t.cfg.Endpoint, "spans", len(batch), "error", err)
		}
		batch = batch[:0]
	}
	for {
		select {
		case data := <-t.queue:
			batch = append(batch, data)
			if len(batch) >= t.batchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		case <-t.stop:
		drain:
			for {
				select {
				case data := <-t.queue:
					batch = append(batch, data)
				default:
					break drain
				}
			}
			flush()
			return
		}
	}
}

func (t *tracer) export(batch []spanData) error {
	if t.exportFn != nil {
		return t.exportFn(context.Background(), batch)
	}
	ctx, cancel := context.WithTimeout(context.Background(), t.exportTimeout)
	defer cancel()
	return t.postBatch(ctx, batch)
}

func (t *tracer) postBatch(ctx context.Context, spans []spanData) error {
	payload := buildOTLPPayload(t.cfg.ServiceName, spans)
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal otlp payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.cfg.Endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build otlp request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.client.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("otlp exporter returned status %d", resp.StatusCode)
	}
	return nil
}

func (t *tracer) shutdown(ctx context.Context) error {
	t.stopOnce.Do(func() { close(t.stop) })
	select {
	case <-t.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (t *tracer) sample() bool {
	ratio := t.cfg.SampleRatio
	if ratio <= 0 {
		return false
	}
	if ratio >= 1 {
		return true
	}
	var buf [8]byte
	_, _ = rand.Read(buf[:])
	// Use the top 53 bits so the sample fraction maps exactly onto float64.
	v := binary.BigEndian.Uint64(buf[:]) >> 11
	return float64(v)/float64(uint64(1)<<53) < ratio
}

func newTraceID() [16]byte {
	var id [16]byte
	for id == ([16]byte{}) {
		_, _ = rand.Read(id[:])
	}
	return id
}

func newSpanID() [8]byte {
	var id [8]byte
	for id == ([8]byte{}) {
		_, _ = rand.Read(id[:])
	}
	return id
}

func isLowerHex(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func makeKeyValue(key string, value any) (keyValue, bool) {
	av, ok := toAttrValue(value)
	if !ok {
		return keyValue{}, false
	}
	return keyValue{key: truncate(key, maxAttributeKeyBytes), value: av}, true
}

func toAttrValue(value any) (attrValue, bool) {
	switch v := value.(type) {
	case string:
		return attrValue{kind: attrKindString, str: truncate(v, maxAttributeStrBytes)}, true
	case bool:
		return attrValue{kind: attrKindBool, b: v}, true
	case int:
		return attrValue{kind: attrKindInt, i64: int64(v)}, true
	case int8:
		return attrValue{kind: attrKindInt, i64: int64(v)}, true
	case int16:
		return attrValue{kind: attrKindInt, i64: int64(v)}, true
	case int32:
		return attrValue{kind: attrKindInt, i64: int64(v)}, true
	case int64:
		return attrValue{kind: attrKindInt, i64: v}, true
	case uint:
		if uint64(v) > math.MaxInt64 {
			return attrValue{}, false
		}
		return attrValue{kind: attrKindInt, i64: int64(v)}, true
	case uint64:
		if v > math.MaxInt64 {
			return attrValue{}, false
		}
		return attrValue{kind: attrKindInt, i64: int64(v)}, true
	case float32:
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return attrValue{}, false
		}
		return attrValue{kind: attrKindDouble, f64: f}, true
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return attrValue{}, false
		}
		return attrValue{kind: attrKindDouble, f64: v}, true
	case time.Duration:
		return attrValue{kind: attrKindInt, i64: int64(v)}, true
	case fmt.Stringer:
		return attrValue{kind: attrKindString, str: truncate(v.String(), maxAttributeStrBytes)}, true
	default:
		return attrValue{}, false
	}
}

func truncate(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// OTLP/HTTP JSON wire types (opentelemetry-proto json mapping).

type otlpPayload struct {
	ResourceSpans []otlpResourceSpans `json:"resourceSpans"`
}

type otlpResourceSpans struct {
	Resource   otlpResource     `json:"resource"`
	ScopeSpans []otlpScopeSpans `json:"scopeSpans"`
}

type otlpResource struct {
	Attributes []otlpKeyValue `json:"attributes"`
}

type otlpScopeSpans struct {
	Scope otlpScope  `json:"scope"`
	Spans []otlpSpan `json:"spans"`
}

type otlpScope struct {
	Name string `json:"name"`
}

type otlpSpan struct {
	TraceID           string         `json:"traceId"`
	SpanID            string         `json:"spanId"`
	ParentSpanID      string         `json:"parentSpanId,omitempty"`
	Name              string         `json:"name"`
	Kind              int            `json:"kind"`
	StartTimeUnixNano string         `json:"startTimeUnixNano"`
	EndTimeUnixNano   string         `json:"endTimeUnixNano"`
	Attributes        []otlpKeyValue `json:"attributes,omitempty"`
	Status            *otlpStatus    `json:"status,omitempty"`
	Events            []otlpEvent    `json:"events,omitempty"`
}

type otlpKeyValue struct {
	Key   string       `json:"key"`
	Value otlpAnyValue `json:"value"`
}

type otlpAnyValue struct {
	StringValue *string  `json:"stringValue,omitempty"`
	IntValue    *string  `json:"intValue,omitempty"`
	DoubleValue *float64 `json:"doubleValue,omitempty"`
	BoolValue   *bool    `json:"boolValue,omitempty"`
}

type otlpStatus struct {
	Code    int    `json:"code"`
	Message string `json:"message,omitempty"`
}

type otlpEvent struct {
	TimeUnixNano string         `json:"timeUnixNano"`
	Name         string         `json:"name"`
	Attributes   []otlpKeyValue `json:"attributes,omitempty"`
}

func buildOTLPPayload(serviceName string, spans []spanData) otlpPayload {
	service := serviceName
	sdkName := "liveforge"
	sdkLanguage := "go"
	wireSpans := make([]otlpSpan, 0, len(spans))
	for _, sp := range spans {
		wireSpans = append(wireSpans, toOTLPSpan(sp))
	}
	return otlpPayload{ResourceSpans: []otlpResourceSpans{{
		Resource: otlpResource{Attributes: []otlpKeyValue{
			{Key: "service.name", Value: otlpAnyValue{StringValue: &service}},
			{Key: "telemetry.sdk.name", Value: otlpAnyValue{StringValue: &sdkName}},
			{Key: "telemetry.sdk.language", Value: otlpAnyValue{StringValue: &sdkLanguage}},
		}},
		ScopeSpans: []otlpScopeSpans{{
			Scope: otlpScope{Name: "liveforge"},
			Spans: wireSpans,
		}},
	}}}
}

func toOTLPSpan(sp spanData) otlpSpan {
	wire := otlpSpan{
		TraceID:           sp.traceID,
		SpanID:            sp.spanID,
		ParentSpanID:      sp.parentSpanID,
		Name:              sp.name,
		Kind:              int(sp.kind),
		StartTimeUnixNano: strconv.FormatInt(sp.start.UnixNano(), 10),
		EndTimeUnixNano:   strconv.FormatInt(sp.end.UnixNano(), 10),
	}
	if len(sp.attributes) > 0 {
		wire.Attributes = toOTLPKeyValues(sp.attributes)
	}
	if sp.statusCode != statusCodeUnset {
		wire.Status = &otlpStatus{Code: sp.statusCode, Message: sp.statusMessage}
	}
	for _, ev := range sp.events {
		wire.Events = append(wire.Events, otlpEvent{
			TimeUnixNano: strconv.FormatInt(ev.time.UnixNano(), 10),
			Name:         ev.name,
			Attributes:   toOTLPKeyValues(ev.attributes),
		})
	}
	return wire
}

func toOTLPKeyValues(attrs []keyValue) []otlpKeyValue {
	out := make([]otlpKeyValue, 0, len(attrs))
	for _, kv := range attrs {
		out = append(out, otlpKeyValue{Key: kv.key, Value: toOTLPAnyValue(kv.value)})
	}
	return out
}

func toOTLPAnyValue(v attrValue) otlpAnyValue {
	switch v.kind {
	case attrKindString:
		s := v.str
		return otlpAnyValue{StringValue: &s}
	case attrKindInt:
		s := strconv.FormatInt(v.i64, 10)
		return otlpAnyValue{IntValue: &s}
	case attrKindDouble:
		f := v.f64
		return otlpAnyValue{DoubleValue: &f}
	case attrKindBool:
		b := v.b
		return otlpAnyValue{BoolValue: &b}
	default:
		return otlpAnyValue{}
	}
}

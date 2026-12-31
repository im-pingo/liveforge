package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/pkg/tracing"
)

func TestSkipTraceRequest(t *testing.T) {
	tests := []struct {
		method string
		path   string
		want   bool
	}{
		{http.MethodGet, "/console/static/console.js", true},
		{http.MethodGet, "/console/static/styles/console.css", true},
		{http.MethodGet, "/sdk/liveforge-player.js", true},
		{http.MethodPost, "/api/v1/qoe", true},
		{http.MethodGet, "/api/v1/server/health", true},
		{http.MethodGet, "/debug/pprof/goroutine", true},
		{http.MethodGet, "/api/v1/streams", false},
		{http.MethodGet, "/api/v1/qoe/summary", false},
		{http.MethodGet, "/console", false},
		{http.MethodGet, "/watch/live/demo", false},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, tt.path, nil)
			if got := skipTraceRequest(r); got != tt.want {
				t.Fatalf("skipTraceRequest(%s %s) = %v, want %v", tt.method, tt.path, got, tt.want)
			}
		})
	}
}

// spanNameCollector records the name of every span exported to it.
type spanNameCollector struct {
	mu     sync.Mutex
	server *httptest.Server
	names  []string
}

func newSpanNameCollector(t *testing.T) *spanNameCollector {
	t.Helper()
	c := &spanNameCollector{}
	c.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			ResourceSpans []struct {
				ScopeSpans []struct {
					Spans []struct {
						Name string `json:"name"`
					} `json:"spans"`
				} `json:"scopeSpans"`
			} `json:"resourceSpans"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		c.mu.Lock()
		for _, rs := range payload.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				for _, span := range ss.Spans {
					c.names = append(c.names, span.Name)
				}
			}
		}
		c.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(c.server.Close)
	return c
}

func (c *spanNameCollector) snapshot() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.names...)
}

func TestModuleTracingSkipsInfrastructureRequests(t *testing.T) {
	collector := newSpanNameCollector(t)
	if err := tracing.Configure(tracing.Config{
		Enabled:     true,
		Endpoint:    collector.server.URL,
		ServiceName: "api-test",
		SampleRatio: 1,
	}); err != nil {
		t.Fatalf("configure tracing: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tracing.Shutdown(ctx)
	})

	m, _, _ := newTestModule(t, nil)

	requests := []struct{ method, path string }{
		{http.MethodGet, "/api/v1/streams"},
		{http.MethodGet, "/api/v1/server/health"},
		{http.MethodPost, "/api/v1/qoe"},
		{http.MethodGet, "/console/static/console.css"},
		{http.MethodGet, "/sdk/liveforge-player.js"},
		{http.MethodGet, "/api/v1/qoe/summary"},
	}
	for _, req := range requests {
		r := httptest.NewRequest(req.method, req.path, nil)
		w := httptest.NewRecorder()
		m.httpSrv.Handler.ServeHTTP(w, r)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := tracing.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown tracing: %v", err)
	}

	names := collector.snapshot()
	if !containsName(names, "GET /api/v1/streams") {
		t.Fatalf("missing span for traced request; got %v", names)
	}
	if !containsName(names, "GET /api/v1/qoe/summary") {
		t.Fatalf("missing span for traced QoE summary; got %v", names)
	}
	for _, skipped := range []string{"GET /api/v1/server/health", "POST /api/v1/qoe"} {
		for _, name := range names {
			if name == skipped {
				t.Fatalf("unexpected span %q for skipped request", name)
			}
		}
	}
	for _, name := range names {
		if strings.HasPrefix(name, "GET /console/static/") || strings.HasPrefix(name, "GET /sdk/") {
			t.Fatalf("unexpected span %q for skipped asset request", name)
		}
	}
}

func containsName(names []string, want string) bool {
	for _, name := range names {
		if name == want {
			return true
		}
	}
	return false
}

package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/pkg/tracing"
)

type capturedTraceSpan struct {
	Name       string
	Status     int
	Attributes map[string]string
}

type eventTraceCollector struct {
	mu     sync.Mutex
	server *httptest.Server
	spans  []capturedTraceSpan
}

func newEventTraceCollector(t *testing.T) *eventTraceCollector {
	t.Helper()
	c := &eventTraceCollector{}
	c.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			ResourceSpans []struct {
				ScopeSpans []struct {
					Spans []struct {
						Name       string `json:"name"`
						Attributes []struct {
							Key   string `json:"key"`
							Value struct {
								StringValue *string `json:"stringValue"`
							} `json:"value"`
						} `json:"attributes"`
						Status struct {
							Code int `json:"code"`
						} `json:"status"`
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
					attrs := make(map[string]string, len(span.Attributes))
					for _, attr := range span.Attributes {
						if attr.Value.StringValue != nil {
							attrs[attr.Key] = *attr.Value.StringValue
						}
					}
					c.spans = append(c.spans, capturedTraceSpan{
						Name:       span.Name,
						Status:     span.Status.Code,
						Attributes: attrs,
					})
				}
			}
		}
		c.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(c.server.Close)
	return c
}

func (c *eventTraceCollector) snapshot() []capturedTraceSpan {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]capturedTraceSpan(nil), c.spans...)
}

func (c *eventTraceCollector) find(name string, attrs map[string]string) *capturedTraceSpan {
	for _, span := range c.snapshot() {
		if span.Name != name {
			continue
		}
		matches := true
		for key, want := range attrs {
			if span.Attributes[key] != want {
				matches = false
				break
			}
		}
		if matches {
			span := span
			return &span
		}
	}
	return nil
}

func TestEventBusTracingRecordsDispatchSpans(t *testing.T) {
	collector := newEventTraceCollector(t)
	if err := tracing.Configure(tracing.Config{
		Enabled:     true,
		Endpoint:    collector.server.URL,
		ServiceName: "event-bus-test",
		SampleRatio: 1,
	}); err != nil {
		t.Fatalf("configure tracing: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tracing.Shutdown(ctx)
	})

	bus := NewEventBus()
	bus.Register(HookRegistration{
		Event:    EventPublish,
		Mode:     HookSync,
		Priority: 1,
		Consumer: "gate",
		Handler:  func(*EventContext) error { return nil },
	})
	bus.Register(HookRegistration{
		Event:    EventPublish,
		Mode:     HookAsync,
		Priority: 2,
		Consumer: "recorder",
		Handler:  func(*EventContext) error { return errors.New("recorder unavailable") },
	})

	eventCtx := &EventContext{
		StreamKey:   "live/demo",
		Protocol:    "http",
		PublisherID: "pub-1",
		RemoteAddr:  "127.0.0.1:1234",
	}
	if err := bus.Emit(EventPublish, eventCtx); err != nil {
		t.Fatalf("emit: %v", err)
	}
	drainCtx, cancelDrain := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelDrain()
	if err := bus.Drain(drainCtx); err != nil {
		t.Fatalf("drain: %v", err)
	}

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelShutdown()
	if err := tracing.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("shutdown tracing: %v", err)
	}

	syncSpan := collector.find("event.dispatch", map[string]string{
		"event.name":       "publish",
		"event.stream_key": "live/demo",
		"event.protocol":   "http",
	})
	if syncSpan == nil {
		t.Fatalf("missing sync dispatch span; got %+v", collector.snapshot())
	}
	if syncSpan.Attributes["event.publisher_id"] != "pub-1" {
		t.Fatalf("publisher attr = %q, want pub-1", syncSpan.Attributes["event.publisher_id"])
	}

	asyncSpan := collector.find("event.hook", map[string]string{
		"event.name":       "publish",
		"event.consumer":   "recorder",
		"event.stream_key": "live/demo",
	})
	if asyncSpan == nil {
		t.Fatalf("missing async hook span; got %+v", collector.snapshot())
	}
	if asyncSpan.Status != 2 {
		t.Fatalf("async hook status = %d, want error status 2", asyncSpan.Status)
	}
}

func TestEventTraceNameCoversEveryEventType(t *testing.T) {
	for event := EventStreamCreate; event <= EventChatMessage; event++ {
		if name := eventTraceName(event); name == "" || strings.HasPrefix(name, "event") {
			t.Fatalf("eventTraceName(%d) = %q, want a stable name", uint16(event), name)
		}
	}
}

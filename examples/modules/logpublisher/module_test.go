package logpublisher

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func TestModuleCountsPublishLifecycle(t *testing.T) {
	server := core.NewServer(&config.Config{})
	server.RegisterModule(NewModule())
	if err := server.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer server.Shutdown()

	bus := server.GetEventBus()
	if err := bus.Emit(core.EventPublish, &core.EventContext{StreamKey: "live/demo", PublisherID: "publisher-1"}); err != nil {
		t.Fatalf("emit publish: %v", err)
	}
	if err := bus.Emit(core.EventPublishStop, &core.EventContext{StreamKey: "live/demo", PublisherID: "publisher-1"}); err != nil {
		t.Fatalf("emit publish stop: %v", err)
	}
	if err := bus.Emit(core.EventSubscribe, &core.EventContext{StreamKey: "live/demo", SubscriberID: "viewer-1"}); err != nil {
		t.Fatalf("emit subscribe: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := bus.Drain(ctx); err != nil {
		t.Fatalf("drain: %v", err)
	}

	handler, ok := server.APIHandlers()[statsPath]
	if !ok {
		t.Fatalf("module did not register %s", statsPath)
	}
	permissioned, ok := handler.(core.APIPermissionHandler)
	if !ok || permissioned.APIPermission() != "server:read" {
		t.Fatalf("handler permission = %q, want server:read", permissioned.APIPermission())
	}

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/modules/logpublisher/stats", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if got := recorder.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("content type = %q, want application/json", got)
	}
	var stats Stats
	if err := json.Unmarshal(recorder.Body.Bytes(), &stats); err != nil {
		t.Fatalf("decode stats: %v", err)
	}
	want := Stats{Publishes: 1, Unpublishes: 1, Subscribes: 1, LastStream: "live/demo"}
	if stats != want {
		t.Fatalf("stats = %+v, want %+v", stats, want)
	}
}

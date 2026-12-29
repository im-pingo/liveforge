package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func TestEventTimelineRingBoundsOrderAndFilters(t *testing.T) {
	timeline := newEventTimeline(3, 1024)
	base := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 5; i++ {
		timeline.add("on_moderation", "live/a", "moderation", map[string]any{"index": i}, base.Add(time.Duration(i)*time.Second))
	}
	timeline.add("on_alarm", "live/b", "gb28181", nil, base.Add(10*time.Second))

	events := timeline.recent("", "", 10)
	if len(events) != 3 {
		t.Fatalf("ring retained %d events, want 3", len(events))
	}
	if events[0].Event != "on_alarm" || events[0].StreamKey != "live/b" {
		t.Fatalf("newest event = %+v", events[0])
	}
	if !strings.Contains(string(events[1].Extra), `"index":4`) {
		t.Fatalf("next newest payload = %s", events[1].Extra)
	}
	if events[0].Seq <= events[1].Seq {
		t.Fatalf("sequence order = %d then %d", events[0].Seq, events[1].Seq)
	}
	if events[0].Time.Location() != time.UTC {
		t.Fatalf("event time location = %s", events[0].Time.Location())
	}
	if filtered := timeline.recent("live/a", "", 2); len(filtered) != 2 || filtered[0].StreamKey != "live/a" {
		t.Fatalf("stream filter = %+v", filtered)
	}
	if alarms := timeline.recent("", "on_alarm", 10); len(alarms) != 1 || alarms[0].Event != "on_alarm" {
		t.Fatalf("event filter = %+v", alarms)
	}
	if none := timeline.recent("live/missing", "", 10); len(none) != 0 {
		t.Fatalf("missing stream returned %d events", len(none))
	}

	bounded := newEventTimeline(2, 16)
	bounded.add("on_capture", "live/a", "capture", map[string]any{"note": strings.Repeat("x", 64)}, base)
	entry := bounded.recent("", "", 1)
	if len(entry) != 1 || !entry[0].Truncated || len(entry[0].Extra) != 0 {
		t.Fatalf("oversized payload entry = %+v", entry)
	}
	if empty := newEventTimeline(0, 16); empty != nil {
		t.Fatalf("zero-capacity timeline = %+v, want nil", empty)
	}
}

func TestHandleEventTimelineValidationAndEmpty(t *testing.T) {
	h := &Handlers{timeline: newEventTimeline(8, 1024)}
	for _, path := range []string{
		"/api/v1/events/timeline?limit=0",
		"/api/v1/events/timeline?limit=501",
		"/api/v1/events/timeline?limit=abc",
		"/api/v1/events/timeline?event=bogus",
	} {
		w := httptest.NewRecorder()
		h.handleEventTimeline(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s status = %d, want 400", path, w.Code)
		}
		if !strings.Contains(w.Body.String(), `"message":`) {
			t.Fatalf("%s body = %s", path, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	h.handleEventTimeline(w, httptest.NewRequest(http.MethodGet, "/api/v1/events/timeline", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("empty timeline status = %d", w.Code)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("cache control = %q", w.Header().Get("Cache-Control"))
	}
	var empty struct {
		Events []timelineEvent `json:"events"`
		Count  int             `json:"count"`
		Limit  int             `json:"limit"`
	}
	if err := json.Unmarshal(decodeAPIData(t, w.Body.Bytes()), &empty); err != nil {
		t.Fatal(err)
	}
	if empty.Events == nil || len(empty.Events) != 0 || empty.Count != 0 || empty.Limit != timelineDefaultLimit {
		t.Fatalf("empty payload = %+v", empty)
	}
}

type timelineRedactor struct{}

func (timelineRedactor) Name() string                   { return "privacy" }
func (timelineRedactor) Init(*core.Server) error        { return nil }
func (timelineRedactor) Hooks() []core.HookRegistration { return nil }
func (timelineRedactor) Close() error                   { return nil }
func (timelineRedactor) Redact(text string) (string, int) {
	if !strings.Contains(text, "@") {
		return text, 0
	}
	return strings.ReplaceAll(text, "alice@example.com", "[email]"), 1
}

func TestEventTimelineRecordsBoundedRedactedEvents(t *testing.T) {
	server := core.NewServer(config.Defaults())
	server.RegisterModule(timelineRedactor{})
	h := newHandlersWithAudit(server, nil)
	bus := server.GetEventBus()

	drain := func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := bus.Drain(ctx); err != nil {
			t.Fatalf("drain async hooks: %v", err)
		}
	}
	events := []core.AnalysisEvent{{Type: "speech", Text: "mail alice@example.com", Labels: []string{"alice@example.com"}}}
	if err := bus.EmitAsync(core.EventAnalysisResult, &core.EventContext{StreamKey: "live/cam", Extra: map[string]any{"events": events, "note": "alice@example.com"}}); err != nil {
		t.Fatal(err)
	}
	drain()
	if err := bus.EmitAsync(core.EventModeration, &core.EventContext{StreamKey: "live/cam", Protocol: "moderation", Extra: map[string]any{"hit_id": "7", "text": "alice@example.com"}}); err != nil {
		t.Fatal(err)
	}
	drain()
	if err := bus.EmitAsync(core.EventSubscribe, &core.EventContext{StreamKey: "live/cam"}); err != nil {
		t.Fatal(err)
	}
	drain()

	w := httptest.NewRecorder()
	h.handleEventTimeline(w, httptest.NewRequest(http.MethodGet, "/api/v1/events/timeline?stream_key=live/cam&limit=10", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("timeline status = %d: %s", w.Code, w.Body.String())
	}
	var payload struct {
		Events []timelineEvent `json:"events"`
		Count  int             `json:"count"`
	}
	if err := json.Unmarshal(decodeAPIData(t, w.Body.Bytes()), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Count != 2 || len(payload.Events) != 2 {
		t.Fatalf("timeline events = %+v", payload)
	}
	if payload.Events[0].Event != "on_moderation" || payload.Events[1].Event != "on_analysis" {
		t.Fatalf("timeline order = %+v", payload.Events)
	}
	joined := string(payload.Events[0].Extra) + string(payload.Events[1].Extra)
	if strings.Contains(joined, "alice@example.com") {
		t.Fatalf("timeline leaked unredacted text: %s", joined)
	}
	if !strings.Contains(joined, "[email]") {
		t.Fatalf("timeline payloads = %s", joined)
	}

	w = httptest.NewRecorder()
	h.handleEventTimeline(w, httptest.NewRequest(http.MethodGet, "/api/v1/events/timeline?event=on_analysis", nil))
	if err := json.Unmarshal(decodeAPIData(t, w.Body.Bytes()), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Count != 1 || payload.Events[0].Event != "on_analysis" {
		t.Fatalf("analysis filter = %+v", payload)
	}
}

func TestEventTimelineRouteRegistered(t *testing.T) {
	server := core.NewServer(config.Defaults())
	mux := http.NewServeMux()
	registerRoutes(mux, server, NewAuditStore(16))
	_, pattern := mux.Handler(httptest.NewRequest(http.MethodGet, "/api/v1/events/timeline", nil))
	if pattern != "GET /api/v1/events/timeline" {
		t.Fatalf("timeline route pattern = %q", pattern)
	}
	if permission := permissionForRequest(httptest.NewRequest(http.MethodGet, "/api/v1/events/timeline", nil)); permission != "server:read" {
		t.Fatalf("timeline permission = %q, want server:read", permission)
	}
}

func TestTimelineAcceptsHighlightEvent(t *testing.T) {
	if name := timelineEventNames[core.EventHighlight]; name != "on_highlight" {
		t.Fatalf("highlight event name = %q, want on_highlight", name)
	}
	if timelineEventOrder[len(timelineEventOrder)-1] != "on_highlight" {
		t.Fatalf("event order = %v", timelineEventOrder)
	}
	h := &Handlers{timeline: newEventTimeline(8, 1024)}
	h.timeline.add("on_highlight", "live/a", "highlight", map[string]any{"highlight_id": "hl_1", "state": "ready"}, time.Now())
	w := httptest.NewRecorder()
	h.handleEventTimeline(w, httptest.NewRequest(http.MethodGet, "/api/v1/events/timeline?event=on_highlight", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"on_highlight"`) || !strings.Contains(w.Body.String(), `"hl_1"`) {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
}

package moderation

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

func manualActionCall(m *Module, body string, principal *core.Principal) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/moderation/actions", strings.NewReader(body))
	if principal != nil {
		r = r.WithContext(core.WithPrincipal(r.Context(), *principal))
	}
	w := httptest.NewRecorder()
	m.handleAction(w, r)
	return w
}

func decodeManualOutcome(t *testing.T, w *httptest.ResponseRecorder) ManualActionOutcome {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	var outcome ManualActionOutcome
	if err := json.Unmarshal(w.Body.Bytes(), &outcome); err != nil {
		t.Fatal(err)
	}
	return outcome
}

func TestManualMuteActionAppliesViewerDirective(t *testing.T) {
	server := newActionServer(t, 1000)
	captured := make(chan *core.EventContext, 1)
	server.GetEventBus().Register(core.HookRegistration{
		Event: core.EventModeration,
		Mode:  core.HookAsync,
		Handler: func(ctx *core.EventContext) error {
			captured <- ctx
			return nil
		},
	})
	stream, _ := startActionStream(t, server, "live/test", "pub-1")
	for dts := int64(100); dts <= 1000; dts += 100 {
		writeActionVideo(stream, avframe.FrameTypeInterframe, dts)
		writeActionAudio(stream, dts)
	}
	m := newTestModule(server, moderationTestConfig())
	hit := m.hits.add(Hit{StreamKey: "live/test", PublisherID: "pub-1", Rule: "moderation", Label: "nsfw", Action: "event"})
	liveDTS := stream.LiveDTS()
	if liveDTS != 1000 {
		t.Fatalf("live DTS = %d, want 1000", liveDTS)
	}

	principal := core.Principal{Name: "alice", Role: "operator"}
	w := manualActionCall(m, `{"hit_id":"`+hit.ID+`","action":"mute","duration_ms":2000}`, &principal)
	outcome := decodeManualOutcome(t, w)
	if !outcome.Applied || outcome.Kicked {
		t.Fatalf("outcome = %+v", outcome)
	}
	if outcome.HitID != hit.ID || outcome.StreamKey != "live/test" || outcome.Action != "mute" {
		t.Fatalf("outcome identity = %+v", outcome)
	}
	if outcome.WindowStartMS != liveDTS || outcome.WindowEndMS != liveDTS+2000 || outcome.DurationMS != 2000 {
		t.Fatalf("outcome window = %+v", outcome)
	}
	if !outcome.Manual || outcome.Operator != "alice" {
		t.Fatalf("outcome operator = %+v", outcome)
	}
	if got := stream.OutputDirectiveCount(); got != 1 {
		t.Fatalf("output directives = %d, want 1", got)
	}
	if status := m.status(); status.Mutes != 1 || status.Cuts != 0 || status.Slates != 0 {
		t.Fatalf("status = %+v", status)
	}

	for dts := liveDTS + 100; dts <= liveDTS+2500; dts += 100 {
		writeActionVideo(stream, avframe.FrameTypeInterframe, dts)
		writeActionAudio(stream, dts)
	}
	seenMuted := 0
	for _, frame := range readViewerFrames(stream) {
		if frame.MediaType != avframe.MediaTypeAudio {
			continue
		}
		inWindow := frame.DTS >= liveDTS && frame.DTS < liveDTS+2000
		if inWindow {
			seenMuted++
			if !bytes.Equal(frame.Payload, []byte{0xD5, 0xD5}) {
				t.Fatalf("audio at %d not muted: %x", frame.DTS, frame.Payload)
			}
			continue
		}
		if bytes.Equal(frame.Payload, []byte{0xD5, 0xD5}) {
			t.Fatalf("audio at %d muted outside the directive window", frame.DTS)
		}
	}
	if seenMuted == 0 {
		t.Fatal("viewer output did not contain the muted window")
	}

	select {
	case ctx := <-captured:
		if ctx.StreamKey != "live/test" || ctx.Protocol != "moderation" {
			t.Fatalf("event context = %+v", ctx)
		}
		if ctx.Extra["manual"] != true || ctx.Extra["operator"] != "alice" || ctx.Extra["action"] != "mute" {
			t.Fatalf("event extra = %+v", ctx.Extra)
		}
		if ctx.Extra["hit_id"] != hit.ID || ctx.Extra["window_start_ms"] != liveDTS || ctx.Extra["window_end_ms"] != liveDTS+2000 || ctx.Extra["duration_ms"] != int64(2000) {
			t.Fatalf("event extra window = %+v", ctx.Extra)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no moderation event was emitted for the manual action")
	}
}

func TestManualCutActionDefaultsToFiveSecondWindow(t *testing.T) {
	server := newActionServer(t, 1000)
	stream, _ := startActionStream(t, server, "live/test", "pub-1")
	for dts := int64(100); dts <= 1000; dts += 100 {
		writeActionVideo(stream, avframe.FrameTypeInterframe, dts)
	}
	m := newTestModule(server, moderationTestConfig())
	hit := m.hits.add(Hit{StreamKey: "live/test", PublisherID: "pub-1", Rule: "moderation", Action: "event"})
	liveDTS := stream.LiveDTS()

	w := manualActionCall(m, `{"hit_id":"`+hit.ID+`","action":"cut"}`, nil)
	outcome := decodeManualOutcome(t, w)
	if !outcome.Applied || outcome.Action != "cut" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if outcome.WindowStartMS != liveDTS || outcome.WindowEndMS-outcome.WindowStartMS != 5000 {
		t.Fatalf("outcome window = %+v, want default 5s from live DTS", outcome)
	}
	if outcome.Operator != "api" || !outcome.Manual {
		t.Fatalf("outcome operator = %+v", outcome)
	}
	if got := stream.OutputDirectiveCount(); got != 1 {
		t.Fatalf("output directives = %d, want 1", got)
	}
	if status := m.status(); status.Cuts != 1 || status.Mutes != 0 {
		t.Fatalf("status = %+v", status)
	}
}

func TestManualSlateActionSwitchesToConfiguredSlate(t *testing.T) {
	server := newSlateActionServer(t)
	target, original := startActionStream(t, server, "live/main", "pub-1")
	source, _ := startActionStream(t, server, "live/slate", "slate-pub")
	for dts := int64(100); dts <= 3000; dts += 100 {
		writeActionVideo(source, avframe.FrameTypeInterframe, dts)
	}
	cfg := moderationTestConfig()
	cfg.SlateStream = "live/slate"
	cfg.SlateDuration = 120 * time.Millisecond
	m := newTestModule(server, cfg)
	hit := m.hits.add(Hit{StreamKey: "live/main", PublisherID: "pub-1", Rule: "moderation", Action: "event"})

	principal := core.Principal{Name: "bob", Role: "operator"}
	w := manualActionCall(m, `{"hit_id":"`+hit.ID+`","action":"slate"}`, &principal)
	outcome := decodeManualOutcome(t, w)
	if !outcome.Applied || !outcome.Kicked || outcome.SlateStream != "live/slate" || outcome.Action != "slate" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if outcome.DurationMS != 120 || outcome.Operator != "bob" {
		t.Fatalf("outcome duration/operator = %+v", outcome)
	}
	if !original.closed.Load() {
		t.Fatal("original publisher was not closed by the manual slate action")
	}
	if pub := target.Publisher(); pub == nil || pub.ID() == "pub-1" {
		t.Fatalf("slate publisher not attached: %v", pub)
	}
	if status := m.status(); status.Slates != 1 || status.Kicks != 0 {
		t.Fatalf("status = %+v", status)
	}

	deadline := time.Now().Add(2 * time.Second)
	for target.Publisher() != nil {
		if time.Now().After(deadline) {
			t.Fatal("slate publisher did not end after slate_duration")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestManualSlateActionAcceptsStreamAndDurationOverrides(t *testing.T) {
	server := newSlateActionServer(t)
	target, original := startActionStream(t, server, "live/main", "pub-1")
	source, _ := startActionStream(t, server, "live/slate", "slate-pub")
	for dts := int64(100); dts <= 3000; dts += 100 {
		writeActionVideo(source, avframe.FrameTypeInterframe, dts)
	}
	captured := make(chan *core.EventContext, 1)
	server.GetEventBus().Register(core.HookRegistration{
		Event: core.EventPublish,
		Mode:  core.HookAsync,
		Handler: func(ctx *core.EventContext) error {
			if ctx.Extra["slate"] == true {
				captured <- ctx
			}
			return nil
		},
	})
	cfg := moderationTestConfig()
	cfg.Rules = nil
	cfg.SlateStream = ""
	m := newTestModule(server, cfg)
	hit := m.hits.add(Hit{StreamKey: "live/main", PublisherID: "pub-1", Rule: "moderation", Action: "event"})

	w := manualActionCall(m, `{"hit_id":"`+hit.ID+`","action":"slate","slate_stream":"live/slate","duration_ms":150}`, nil)
	outcome := decodeManualOutcome(t, w)
	if !outcome.Applied || outcome.SlateStream != "live/slate" || outcome.DurationMS != 150 {
		t.Fatalf("outcome = %+v", outcome)
	}
	if !original.closed.Load() || target.Publisher() == original {
		t.Fatal("manual slate override did not switch the publisher")
	}
	select {
	case ctx := <-captured:
		if ctx.Extra["slate_stream"] != "live/slate" || ctx.Extra["slate_duration_ms"] != int64(150) {
			t.Fatalf("slate publish extra = %+v", ctx.Extra)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no slate publish event was emitted")
	}
	deadline := time.Now().Add(2 * time.Second)
	for target.Publisher() != nil {
		if time.Now().After(deadline) {
			t.Fatal("slate publisher did not end after the overridden duration")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestManualActionRejectsInvalidRequests(t *testing.T) {
	server := newActionServer(t, 1000)
	stream, _ := startActionStream(t, server, "live/test", "pub-1")
	for dts := int64(100); dts <= 1000; dts += 100 {
		writeActionVideo(stream, avframe.FrameTypeInterframe, dts)
	}
	m := newTestModule(server, moderationTestConfig())
	hit := m.hits.add(Hit{StreamKey: "live/test", PublisherID: "pub-1", Rule: "moderation", Action: "event"})
	offlineHit := m.hits.add(Hit{StreamKey: "live/offline", Rule: "moderation", Action: "event"})

	for _, tc := range []struct {
		name      string
		principal *core.Principal
		body      string
		want      int
		wantError string
	}{
		{"missing hit id", nil, `{"action":"mute"}`, http.StatusBadRequest, "hit_id"},
		{"unknown hit", nil, `{"hit_id":"999","action":"mute"}`, http.StatusNotFound, "not found"},
		{"unsupported action", nil, `{"hit_id":"` + hit.ID + `","action":"kick"}`, http.StatusBadRequest, "action"},
		{"duration below minimum", nil, `{"hit_id":"` + hit.ID + `","action":"mute","duration_ms":99}`, http.StatusBadRequest, "duration_ms"},
		{"duration above maximum", nil, `{"hit_id":"` + hit.ID + `","action":"cut","duration_ms":300001}`, http.StatusBadRequest, "duration_ms"},
		{"negative duration", nil, `{"hit_id":"` + hit.ID + `","action":"cut","duration_ms":-5}`, http.StatusBadRequest, "duration_ms"},
		{"slate stream on mute", nil, `{"hit_id":"` + hit.ID + `","action":"mute","slate_stream":"live/slate"}`, http.StatusBadRequest, "slate_stream"},
		{"unknown field", nil, `{"hit_id":"` + hit.ID + `","action":"mute","extra":true}`, http.StatusBadRequest, "body"},
		{"trailing data", nil, `{"hit_id":"` + hit.ID + `","action":"mute"} {"x":1}`, http.StatusBadRequest, "body"},
		{"malformed json", nil, `{"hit_id":`, http.StatusBadRequest, "body"},
		{"stream offline", nil, `{"hit_id":"` + offlineHit.ID + `","action":"mute"}`, http.StatusConflict, "not publishing"},
		{"slate not configured", nil, `{"hit_id":"` + hit.ID + `","action":"slate"}`, http.StatusBadRequest, "slate stream is not configured"},
		{"slate source missing", nil, `{"hit_id":"` + hit.ID + `","action":"slate","slate_stream":"live/missing"}`, http.StatusConflict, "slate stream is not ready"},
		{"slug case-insensitive action", &core.Principal{Name: "alice"}, `{"hit_id":"` + hit.ID + `","action":" MUTE "}`, http.StatusOK, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := manualActionCall(m, tc.body, tc.principal)
			if w.Code != tc.want {
				t.Fatalf("status = %d want %d body=%s", w.Code, tc.want, w.Body.String())
			}
			if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				t.Fatalf("content type = %q, want application/json", ct)
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("cache control = %q", w.Header().Get("Cache-Control"))
			}
			if tc.want == http.StatusOK {
				return
			}
			var payload struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
				t.Fatalf("error body is not json: %v (%s)", err, w.Body.String())
			}
			if !strings.Contains(strings.ToLower(payload.Error), strings.ToLower(tc.wantError)) {
				t.Fatalf("error = %q, want substring %q", payload.Error, tc.wantError)
			}
		})
	}
	if status := m.status(); status.Slates != 0 || status.Kicks != 0 {
		t.Fatalf("rejected requests changed counters: %+v", status)
	}
	if target := stream.Publisher(); target == nil || target.ID() != "pub-1" {
		t.Fatal("rejected requests replaced the publisher")
	}
}

func TestManualActionRegistersWithReviewPermission(t *testing.T) {
	server := core.NewServer(config.Defaults())
	m := NewModule()
	if err := m.Init(server); err != nil {
		t.Fatal(err)
	}
	handler, ok := server.APIHandlers()["POST /api/v1/moderation/actions"]
	if !ok {
		t.Fatal("POST /api/v1/moderation/actions was not registered")
	}
	declared, ok := handler.(core.APIPermissionHandler)
	if !ok || declared.APIPermission() != "moderation:review" {
		t.Fatalf("permission = %v ok=%v, want moderation:review", declared, ok)
	}
}

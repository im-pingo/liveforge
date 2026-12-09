package moderation

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

type testPublisher struct {
	id     string
	closed atomic.Bool
}

func (p *testPublisher) ID() string { return p.id }
func (p *testPublisher) MediaInfo() *avframe.MediaInfo {
	return &avframe.MediaInfo{VideoCodec: avframe.CodecH264}
}
func (p *testPublisher) Close() error { p.closed.Store(true); return nil }

func moderationTestConfig() config.ModerationConfig {
	return config.ModerationConfig{
		Enabled:       true,
		StreamPattern: "*",
		Cooldown:      time.Minute,
		HistorySize:   8,
		Rules: []config.ModerationRule{
			{Type: "moderation", Label: "nsfw", MinScore: 0.8, Action: "event"},
		},
	}
}

func newTestModule(server *core.Server, cfg config.ModerationConfig) *Module {
	m := NewModule()
	m.server = server
	m.cfg.Store(&cfg)
	m.hits = newHitStore(cfg.HistorySize)
	return m
}

func analysisContext(events ...core.AnalysisEvent) *core.EventContext {
	return &core.EventContext{
		StreamKey:           "live/test",
		PublisherID:         "pub-1",
		PublisherGeneration: 1,
		Extra:               map[string]any{"events": events},
	}
}

func runAnalysis(t *testing.T, m *Module, ctx *core.EventContext) {
	t.Helper()
	if err := m.onAnalysisResult(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestMatchRule(t *testing.T) {
	rules := []config.ModerationRule{
		{Type: "moderation", Label: "nsfw", MinScore: 0.8},
		{Type: "label", Label: "", MinScore: 0},
	}
	for _, tc := range []struct {
		name  string
		event core.AnalysisEvent
		want  bool
		rule  string
	}{
		{"type mismatch", core.AnalysisEvent{Type: "transcript"}, false, ""},
		{"label missing", core.AnalysisEvent{Type: "moderation", Labels: []string{"safe"}}, false, ""},
		{"label case-insensitive", core.AnalysisEvent{Type: "moderation", Labels: []string{"NSFW"}, Confidence: 0.9}, true, "moderation"},
		{"score below", core.AnalysisEvent{Type: "moderation", Labels: []string{"nsfw"}, Confidence: 0.5}, false, ""},
		{"score at threshold", core.AnalysisEvent{Type: "moderation", Labels: []string{"nsfw"}, Confidence: 0.8}, true, "moderation"},
		{"empty label matches any", core.AnalysisEvent{Type: "label", Confidence: 0}, true, "label"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule, ok := matchRule(rules, tc.event)
			if ok != tc.want {
				t.Fatalf("matchRule() = %v, want %v", ok, tc.want)
			}
			if ok && rule.Type != tc.rule {
				t.Fatalf("matched rule %q, want %q", rule.Type, tc.rule)
			}
		})
	}
}

func TestMatchStreamPattern(t *testing.T) {
	if !matchStreamPattern("*", "live/test") || !matchStreamPattern("", "live/test") {
		t.Fatal("wildcard and empty patterns must match")
	}
	if !matchStreamPattern("live/*", "live/test") {
		t.Fatal("glob pattern did not match")
	}
	if matchStreamPattern("live/*", "vod/test") {
		t.Fatal("glob pattern matched an unrelated stream")
	}
}

func TestOnAnalysisResultRecordsHitAndEmitsEvent(t *testing.T) {
	server := core.NewServer(config.Defaults())
	captured := make(chan *core.EventContext, 1)
	server.GetEventBus().Register(core.HookRegistration{
		Event: core.EventModeration,
		Mode:  core.HookAsync,
		Handler: func(ctx *core.EventContext) error {
			captured <- ctx
			return nil
		},
	})

	cfg := moderationTestConfig()
	cfg.Cooldown = 0
	m := newTestModule(server, cfg)

	runAnalysis(t, m, analysisContext(core.AnalysisEvent{
		Type:       "moderation",
		Labels:     []string{"nsfw"},
		Confidence: 0.95,
		Text:       "explicit content",
	}))

	hits := m.hits.list("", "", 0)
	if len(hits) != 1 {
		t.Fatalf("retained %d hits, want 1", len(hits))
	}
	hit := hits[0]
	if hit.StreamKey != "live/test" || hit.PublisherID != "pub-1" || hit.Rule != "moderation" || hit.Label != "nsfw" {
		t.Fatalf("hit = %+v", hit)
	}
	if hit.Text != "explicit content" || hit.Action != "event" || hit.Kicked {
		t.Fatalf("hit action/text = %+v", hit)
	}

	select {
	case ctx := <-captured:
		if ctx.StreamKey != "live/test" || ctx.Protocol != "moderation" {
			t.Fatalf("event context = %+v", ctx)
		}
		if ctx.Extra["hit_id"] != hit.ID || ctx.Extra["rule"] != "moderation" || ctx.Extra["action"] != "event" {
			t.Fatalf("event extra = %+v", ctx.Extra)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no moderation event was emitted")
	}

	if status := m.status(); status.Hits != 1 || status.Kicks != 0 || status.Retained != 1 {
		t.Fatalf("status = %+v", status)
	}
}

func TestModerationCooldownSuppressesDuplicates(t *testing.T) {
	server := core.NewServer(config.Defaults())
	m := newTestModule(server, moderationTestConfig())

	event := core.AnalysisEvent{Type: "moderation", Labels: []string{"nsfw"}, Confidence: 0.9}
	runAnalysis(t, m, analysisContext(event))
	runAnalysis(t, m, analysisContext(event))

	if hits := m.hits.list("", "", 0); len(hits) != 1 {
		t.Fatalf("retained %d hits, want 1 after cooldown suppression", len(hits))
	}
	if status := m.status(); status.Suppressed != 1 {
		t.Fatalf("suppressed = %d, want 1", status.Suppressed)
	}
}

func TestModerationKickActionDisconnectsPublisher(t *testing.T) {
	server := core.NewServer(config.Defaults())
	stream, err := server.StreamHub().GetOrCreate("live/test")
	if err != nil {
		t.Fatal(err)
	}
	pub := &testPublisher{id: "pub-1"}
	if err = stream.SetPublisher(pub); err != nil {
		t.Fatal(err)
	}

	cfg := moderationTestConfig()
	cfg.Cooldown = 0
	cfg.Rules = []config.ModerationRule{{Type: "moderation", Action: "kick"}}
	m := newTestModule(server, cfg)

	runAnalysis(t, m, analysisContext(core.AnalysisEvent{Type: "moderation"}))

	if !pub.closed.Load() {
		t.Fatal("publisher was not closed on a kick match")
	}
	if stream.Publisher() != nil {
		t.Fatal("publisher remained attached after a kick match")
	}
	hits := m.hits.list("", "", 0)
	if len(hits) != 1 || !hits[0].Kicked || hits[0].Action != "kick" {
		t.Fatalf("hit = %+v", hits)
	}
	if status := m.status(); status.Kicks != 1 {
		t.Fatalf("kicks = %d, want 1", status.Kicks)
	}
}

func TestModerationKickSkipsReplacementPublisher(t *testing.T) {
	server := core.NewServer(config.Defaults())
	stream, err := server.StreamHub().GetOrCreate("live/test")
	if err != nil {
		t.Fatal(err)
	}
	replacement := &testPublisher{id: "pub-2"}
	if err = stream.SetPublisher(replacement); err != nil {
		t.Fatal(err)
	}

	cfg := moderationTestConfig()
	cfg.Cooldown = 0
	cfg.Rules = []config.ModerationRule{{Type: "moderation", Action: "kick"}}
	m := newTestModule(server, cfg)

	runAnalysis(t, m, analysisContext(core.AnalysisEvent{Type: "moderation"}))

	if replacement.closed.Load() {
		t.Fatal("moderation kicked a replacement publisher")
	}
	if stream.Publisher() == nil {
		t.Fatal("replacement publisher was detached")
	}
	if hits := m.hits.list("", "", 0); len(hits) != 1 || hits[0].Kicked {
		t.Fatalf("hit = %+v", hits)
	}
}

func TestModerationEndpointsExposeStatusAndHits(t *testing.T) {
	cfg := config.Defaults()
	cfg.Moderation = moderationTestConfig()
	server := core.NewServer(cfg)
	m := NewModule()
	if err := m.Init(server); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })

	if _, ok := server.APIHandlers()["GET "+apiPrefix+"/status"]; !ok {
		t.Fatal("moderation status route was not registered")
	}
	if _, ok := server.APIHandlers()["GET "+apiPrefix+"/events"]; !ok {
		t.Fatal("moderation events route was not registered")
	}

	runAnalysis(t, m, analysisContext(core.AnalysisEvent{Type: "moderation", Labels: []string{"nsfw"}, Confidence: 0.9}))

	eventsHandler := server.APIHandlers()["GET "+apiPrefix+"/events"]
	recorder := httptest.NewRecorder()
	eventsHandler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, apiPrefix+"/events?limit=10", nil))
	if recorder.Code != http.StatusOK || recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("events status=%d cache=%q", recorder.Code, recorder.Header().Get("Cache-Control"))
	}
	var hits []Hit
	if err := json.Unmarshal(recorder.Body.Bytes(), &hits); err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].StreamKey != "live/test" {
		t.Fatalf("hits = %+v", hits)
	}

	statusHandler := server.APIHandlers()["GET "+apiPrefix+"/status"]
	recorder = httptest.NewRecorder()
	statusHandler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, apiPrefix+"/status", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status endpoint code = %d", recorder.Code)
	}
	var status Status
	if err := json.Unmarshal(recorder.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if !status.Enabled || status.Rules != 1 || status.Hits != 1 {
		t.Fatalf("status = %+v", status)
	}
}

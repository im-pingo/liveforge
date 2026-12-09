package moderation

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func TestPolicyFor(t *testing.T) {
	cfg := config.Defaults().Moderation
	cfg.Enabled = true
	cfg.Rules = []config.ModerationRule{{Type: "default"}}
	cfg.Policies = []config.ModerationPolicy{
		{StreamPattern: "live/room-*", Rules: []config.ModerationRule{{Type: "room"}}},
		{StreamPattern: "live/*", Rules: []config.ModerationRule{{Type: "live"}}},
	}
	policy, ok := policyFor(&cfg, "live/room-1")
	if !ok || policy.Rules[0].Type != "room" {
		t.Fatalf("first matching policy = %+v ok=%v", policy, ok)
	}
	policy, ok = policyFor(&cfg, "live/cam")
	if !ok || policy.Rules[0].Type != "live" {
		t.Fatalf("second matching policy = %+v ok=%v", policy, ok)
	}
	policy, ok = policyFor(&cfg, "other/cam")
	if !ok || policy.Rules[0].Type != "default" {
		t.Fatalf("fallback policy = %+v ok=%v", policy, ok)
	}
	cfg.Rules = nil
	if _, ok := policyFor(&cfg, "other/cam"); ok {
		t.Fatal("policy matched without default rules")
	}
}

func TestAnalysisUsesRoomPolicy(t *testing.T) {
	server := core.NewServer(config.Defaults())
	cfg := moderationTestConfig()
	cfg.Cooldown = 0
	cfg.Rules = []config.ModerationRule{{Type: "moderation", Label: "nsfw"}}
	cfg.Policies = []config.ModerationPolicy{{
		StreamPattern: "live/room-*",
		Rules:         []config.ModerationRule{{Type: "moderation", Label: "spam"}},
	}}
	m := newTestModule(server, cfg)

	roomCtx := func(event core.AnalysisEvent) *core.EventContext {
		return &core.EventContext{
			StreamKey: "live/room-1",
			Extra:     map[string]any{"events": []core.AnalysisEvent{event}},
		}
	}
	runAnalysis(t, m, roomCtx(core.AnalysisEvent{Type: "moderation", Labels: []string{"nsfw"}, Confidence: 1}))
	if m.hits.len() != 0 {
		t.Fatal("default rule matched inside a room with its own policy")
	}
	runAnalysis(t, m, roomCtx(core.AnalysisEvent{Type: "moderation", Labels: []string{"spam"}, Confidence: 1}))
	hits := m.hits.list("", "", 0)
	if len(hits) != 1 || hits[0].Policy != "live/room-*" {
		t.Fatalf("room hit = %+v", hits)
	}
}

func seedReviewHits(m *Module) []Hit {
	return []Hit{
		m.hits.add(Hit{StreamKey: "live/a", Rule: "nsfw", Action: "event"}),
		m.hits.add(Hit{StreamKey: "live/b", Rule: "spam", Action: "event"}),
	}
}

func reviewRequest(handler http.HandlerFunc, method, target, body, hitID string, principal *core.Principal) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	if hitID != "" {
		r.SetPathValue("hit_id", hitID)
	}
	if principal != nil {
		r = r.WithContext(core.WithPrincipal(r.Context(), *principal))
	}
	w := httptest.NewRecorder()
	handler(w, r)
	return w
}

func TestReviewQueueLifecycle(t *testing.T) {
	m := newTestModule(core.NewServer(config.Defaults()), moderationTestConfig())
	hits := seedReviewHits(m)

	w := reviewRequest(m.handleReviews, http.MethodGet, "/api/v1/moderation/reviews", "", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("reviews status = %d", w.Code)
	}
	var queue []Hit
	if err := json.Unmarshal(w.Body.Bytes(), &queue); err != nil {
		t.Fatal(err)
	}
	if len(queue) != 2 || queue[0].Status != statusOpen {
		t.Fatalf("queue = %+v", queue)
	}

	principal := core.Principal{Name: "alice", Role: "operator"}
	w = reviewRequest(m.handleReviewUpdate, http.MethodPost,
		"/api/v1/moderation/reviews/"+hits[0].ID, `{"status":"acknowledged","note":"checking"}`, hits[0].ID, &principal)
	if w.Code != http.StatusOK {
		t.Fatalf("ack status = %d body=%s", w.Code, w.Body.String())
	}
	var hit Hit
	if err := json.Unmarshal(w.Body.Bytes(), &hit); err != nil {
		t.Fatal(err)
	}
	if hit.Status != statusAcknowledged || hit.Reviewer != "alice" || hit.Note != "checking" || hit.ReviewedAt == nil {
		t.Fatalf("ack hit = %+v", hit)
	}

	w = reviewRequest(m.handleReviews, http.MethodGet, "/api/v1/moderation/reviews", "", "", nil)
	if err := json.Unmarshal(w.Body.Bytes(), &queue); err != nil {
		t.Fatal(err)
	}
	if len(queue) != 1 || queue[0].ID != hits[1].ID {
		t.Fatalf("open queue = %+v", queue)
	}

	// Resolving without a new note keeps the acknowledgement note.
	w = reviewRequest(m.handleReviewUpdate, http.MethodPost,
		"/api/v1/moderation/reviews/"+hits[0].ID, `{"status":"resolved"}`, hits[0].ID, &principal)
	hit = Hit{}
	if err := json.Unmarshal(w.Body.Bytes(), &hit); err != nil {
		t.Fatal(err)
	}
	if hit.Status != statusResolved || hit.Note != "checking" || hit.Reviewer != "alice" {
		t.Fatalf("resolved hit = %+v", hit)
	}

	w = reviewRequest(m.handleReviewUpdate, http.MethodPost,
		"/api/v1/moderation/reviews/"+hits[0].ID, `{"status":"open"}`, hits[0].ID, &principal)
	hit = Hit{}
	if err := json.Unmarshal(w.Body.Bytes(), &hit); err != nil {
		t.Fatal(err)
	}
	if hit.Status != statusOpen || hit.Reviewer != "" || hit.Note != "" || hit.ReviewedAt != nil {
		t.Fatalf("reopened hit = %+v", hit)
	}

	status := m.status()
	if status.Open != 2 || status.Reviewed != 0 || status.Policies != 0 {
		t.Fatalf("status after reopen = %+v", status)
	}
}

func TestReviewQueueValidation(t *testing.T) {
	m := newTestModule(core.NewServer(config.Defaults()), moderationTestConfig())
	hits := seedReviewHits(m)

	cases := []struct {
		name   string
		target string
		hitID  string
		body   string
		want   int
	}{
		{"unknown hit", "/api/v1/moderation/reviews/999", "999", `{"status":"resolved"}`, http.StatusNotFound},
		{"invalid status", "/api/v1/moderation/reviews/" + hits[0].ID, hits[0].ID, `{"status":"maybe"}`, http.StatusBadRequest},
		{"missing status", "/api/v1/moderation/reviews/" + hits[0].ID, hits[0].ID, `{}`, http.StatusBadRequest},
		{"unknown field", "/api/v1/moderation/reviews/" + hits[0].ID, hits[0].ID, `{"status":"resolved","extra":1}`, http.StatusBadRequest},
		{"long note", "/api/v1/moderation/reviews/" + hits[0].ID, hits[0].ID, `{"status":"resolved","note":"` + strings.Repeat("a", 513) + `"}`, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := reviewRequest(m.handleReviewUpdate, http.MethodPost, tc.target, tc.body, tc.hitID, nil)
			if w.Code != tc.want {
				t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
			}
		})
	}

	w := reviewRequest(m.handleReviews, http.MethodGet, "/api/v1/moderation/reviews?status=maybe", "", "", nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid status filter = %d", w.Code)
	}
	w = reviewRequest(m.handleReviews, http.MethodGet, "/api/v1/moderation/reviews?status=all&limit=1", "", "", nil)
	var queue []Hit
	if err := json.Unmarshal(w.Body.Bytes(), &queue); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusOK || len(queue) != 1 {
		t.Fatalf("limited queue status=%d queue=%+v", w.Code, queue)
	}
}

func TestReviewDefaultsToAPIPrincipal(t *testing.T) {
	m := newTestModule(core.NewServer(config.Defaults()), moderationTestConfig())
	hit := m.hits.add(Hit{StreamKey: "live/a", Rule: "nsfw", Action: "event"})
	w := reviewRequest(m.handleReviewUpdate, http.MethodPost,
		"/api/v1/moderation/reviews/"+hit.ID, `{"status":"acknowledged"}`, hit.ID, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	updated, err := m.hits.update(hit.ID, func(*Hit) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if updated.Reviewer != "api" {
		t.Fatalf("reviewer = %q", updated.Reviewer)
	}
}

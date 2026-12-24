package api

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/im-pingo/liveforge/core"
)

type mcpFakeModule struct{ name string }

func (m mcpFakeModule) Name() string                   { return m.name }
func (m mcpFakeModule) Init(*core.Server) error        { return nil }
func (m mcpFakeModule) Hooks() []core.HookRegistration { return nil }
func (m mcpFakeModule) Close() error                   { return nil }

type mcpFakeAnalyze struct {
	mcpFakeModule
	sessions []core.AnalyzeSession
	started  []core.AnalyzeSessionRequest
	stopped  []string
	startErr error
	stopErr  error
}

func (f *mcpFakeAnalyze) AnalyzeSessions() []core.AnalyzeSession {
	return append([]core.AnalyzeSession(nil), f.sessions...)
}

func (f *mcpFakeAnalyze) StartAnalyzeSession(_ context.Context, req core.AnalyzeSessionRequest) (core.AnalyzeSession, error) {
	f.started = append(f.started, req)
	if f.startErr != nil {
		return core.AnalyzeSession{}, f.startErr
	}
	return core.AnalyzeSession{ID: "sess-1", StreamKey: req.StreamKey, Manual: true, State: "running"}, nil
}

func (f *mcpFakeAnalyze) StopAnalyzeSession(id string) error {
	f.stopped = append(f.stopped, id)
	return f.stopErr
}

type mcpFakeModeration struct {
	mcpFakeModule
	hits       []core.ModerationHit
	lastFilter core.ModerationReviewFilter
	lastReview string
	reviewErr  error
}

func (f *mcpFakeModeration) ModerationReviews(filter core.ModerationReviewFilter) ([]core.ModerationHit, error) {
	f.lastFilter = filter
	return f.hits, nil
}

func (f *mcpFakeModeration) ReviewModerationHit(hitID, status, note, reviewer string) (core.ModerationHit, error) {
	f.lastReview = hitID + "|" + status + "|" + note + "|" + reviewer
	if f.reviewErr != nil {
		return core.ModerationHit{}, f.reviewErr
	}
	return core.ModerationHit{ID: hitID, Status: status, Note: note, Reviewer: reviewer}, nil
}

type mcpFakeCapture struct {
	mcpFakeModule
	limit       int
	content     []byte
	contentMax  int64
	snapshotErr error
	contentErr  error
	snapshots   []string
	artifacts   map[string]core.CaptureArtifact
	last        core.CaptureArtifact
}

func (f *mcpFakeCapture) CaptureArtifacts(limit int) []core.CaptureArtifact {
	f.limit = limit
	return []core.CaptureArtifact{{ID: "cap_1", Kind: "snapshot", StreamKey: "live/test", State: "ready"}}
}

func (f *mcpFakeCapture) Snapshot(_ context.Context, streamKey string) (core.CaptureArtifact, error) {
	f.snapshots = append(f.snapshots, streamKey)
	if f.snapshotErr != nil {
		return core.CaptureArtifact{}, f.snapshotErr
	}
	f.last = core.CaptureArtifact{
		ID: "cap_snap", Kind: "snapshot", StreamKey: streamKey, State: "ready",
		ContentType: "image/jpeg", SizeBytes: int64(len(f.content)),
		ContentPath: "/api/v1/captures/cap_snap/content",
	}
	return f.last, nil
}

func (f *mcpFakeCapture) Clip(_ context.Context, _ string, _ time.Duration) (core.CaptureArtifact, error) {
	return core.CaptureArtifact{}, errors.New("clip not supported in fake")
}

func (f *mcpFakeCapture) CaptureContent(_ context.Context, id string, maxBytes int64) ([]byte, core.CaptureArtifact, error) {
	f.contentMax = maxBytes
	if f.contentErr != nil {
		return nil, core.CaptureArtifact{}, f.contentErr
	}
	if int64(len(f.content)) > maxBytes {
		return nil, core.CaptureArtifact{}, errors.New("capture content exceeds limit")
	}
	artifact := f.last
	if artifact.ID == "" {
		artifact = core.CaptureArtifact{
			ID: id, Kind: "snapshot", State: "ready", ContentType: "image/jpeg",
			SizeBytes: int64(len(f.content)),
		}
	}
	return f.content, artifact, nil
}

func (f *mcpFakeCapture) CaptureArtifact(id string) (core.CaptureArtifact, bool) {
	artifact, ok := f.artifacts[id]
	return artifact, ok
}

type mcpFakePrivacy struct {
	mcpFakeModule
	allowed   bool
	lastCheck string
}

func (f *mcpFakePrivacy) ConsentAllowed(streamKey string, purpose core.ConsentPurpose) bool {
	f.lastCheck = streamKey + "|" + string(purpose)
	return f.allowed
}

func (f *mcpFakePrivacy) ConsentRecord(streamKey string) core.ConsentRecord {
	status := core.ConsentStatusDenied
	if f.allowed {
		status = core.ConsentStatusGranted
	}
	return core.ConsentRecord{StreamKey: streamKey, Status: status}
}

type mcpFakeTranscript struct {
	mcpFakeModule
	result core.TranscriptResult
	err    error
}

func (f *mcpFakeTranscript) Transcript(streamKey string, _, _ int64, _ string, _ int) (core.TranscriptResult, error) {
	if f.err != nil {
		return core.TranscriptResult{}, f.err
	}
	out := f.result
	out.StreamKey = streamKey
	return out, nil
}

type mcpFakeVoice struct {
	mcpFakeModule
	dialed  []string
	hungUp  []string
	dialErr error
	hangErr error
}

func (f *mcpFakeVoice) VoiceCalls() []core.VoiceCall {
	return []core.VoiceCall{{StreamKey: "live/test", CallID: "call-1", Direction: "outbound", State: "connected"}}
}

func (f *mcpFakeVoice) DialVoiceCall(_ context.Context, target, streamKey string) (string, string, error) {
	f.dialed = append(f.dialed, target+"|"+streamKey)
	if f.dialErr != nil {
		return "", "", f.dialErr
	}
	return "call-2", "outbound/abc", nil
}

func (f *mcpFakeVoice) HangupVoiceCall(callID string) error {
	f.hungUp = append(f.hungUp, callID)
	return f.hangErr
}

type mcpFakeQuota struct {
	mcpFakeModule
	snapshot core.QuotaSnapshot
}

func (f *mcpFakeQuota) QuotaStatus() core.QuotaSnapshot { return f.snapshot }

func registerMCPViewModules(s *core.Server) (*mcpFakeAnalyze, *mcpFakeModeration, *mcpFakeVoice) {
	analyze := &mcpFakeAnalyze{mcpFakeModule: mcpFakeModule{name: "analyze"}}
	moderation := &mcpFakeModeration{mcpFakeModule: mcpFakeModule{name: "moderation"}}
	capture := &mcpFakeCapture{mcpFakeModule: mcpFakeModule{name: "capture"}}
	voice := &mcpFakeVoice{mcpFakeModule: mcpFakeModule{name: "voiceai"}}
	quota := &mcpFakeQuota{
		mcpFakeModule: mcpFakeModule{name: "quota"},
		snapshot: core.QuotaSnapshot{
			Enabled: true,
			Window:  "1h0m0s",
			Tenants: []core.QuotaTenantStatus{{Name: "default", StreamPattern: "*"}},
		},
	}
	s.RegisterModule(analyze)
	s.RegisterModule(moderation)
	s.RegisterModule(capture)
	s.RegisterModule(voice)
	s.RegisterModule(quota)
	return analyze, moderation, voice
}

func decodeToolOutput[T any](t *testing.T, res *mcp.CallToolResult) T {
	t.Helper()
	var out T
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structured content: %v", err)
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode structured content: %v", err)
	}
	return out
}

func callTool(t *testing.T, session *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	return res
}

func mcpAuditHas(audit *AuditStore, action, result string) bool {
	for _, entry := range audit.Entries() {
		if entry.Action == action && entry.Result == result {
			return true
		}
	}
	return false
}

var mcpViewToolNames = []string{
	"liveforge_list_analyze_sessions",
	"liveforge_list_moderation_reviews",
	"liveforge_list_captures",
	"liveforge_list_voice_calls",
	"liveforge_quota_status",
}

var mcpActionToolNames = []string{
	"liveforge_start_analysis_session",
	"liveforge_stop_analysis_session",
	"liveforge_review_moderation_hit",
	"liveforge_dial_voice_call",
	"liveforge_hangup_voice_call",
}

func TestMCPViewToolsAbsentWithoutModules(t *testing.T) {
	ts, _, _ := newMCPTestServer(t, mcpTestAuthConfig())
	session := connectMCP(t, ts.URL, "operator-token")
	names := mcpToolNames(t, session)
	for _, name := range append(append([]string{}, mcpViewToolNames...), mcpActionToolNames...) {
		if names[name] {
			t.Errorf("tool %q must not be advertised without its module", name)
		}
	}
}

func TestMCPViewerSeesReadViewsButNoActions(t *testing.T) {
	ts, s, _ := newMCPTestServer(t, mcpTestAuthConfig())
	registerMCPViewModules(s)
	session := connectMCP(t, ts.URL, "viewer-token")

	names := mcpToolNames(t, session)
	for _, name := range mcpViewToolNames {
		if !names[name] {
			t.Errorf("viewer tool set is missing %q", name)
		}
	}
	for _, name := range mcpActionToolNames {
		if names[name] {
			t.Errorf("viewer tool set must not advertise %q", name)
		}
	}
}

func TestMCPReadViewsReturnModuleState(t *testing.T) {
	ts, s, _ := newMCPTestServer(t, mcpTestAuthConfig())
	analyze, _, _ := registerMCPViewModules(s)
	analyze.sessions = []core.AnalyzeSession{{ID: "sess-1", StreamKey: "live/demo", State: "running"}}
	session := connectMCP(t, ts.URL, "viewer-token")

	sessions := decodeToolOutput[mcpListAnalyzeSessionsOutput](t, callTool(t, session, "liveforge_list_analyze_sessions", map[string]any{}))
	if sessions.Total != 1 || sessions.Sessions[0].ID != "sess-1" {
		t.Fatalf("unexpected analyze sessions: %+v", sessions)
	}

	captures := decodeToolOutput[mcpListCapturesOutput](t, callTool(t, session, "liveforge_list_captures", map[string]any{"limit": 500}))
	if captures.Total != 1 || captures.Artifacts[0].StreamKey != "live/test" {
		t.Fatalf("unexpected captures: %+v", captures)
	}

	calls := decodeToolOutput[mcpListVoiceCallsOutput](t, callTool(t, session, "liveforge_list_voice_calls", map[string]any{}))
	if calls.Total != 1 || calls.Calls[0].CallID != "call-1" {
		t.Fatalf("unexpected voice calls: %+v", calls)
	}

	quota := decodeToolOutput[core.QuotaSnapshot](t, callTool(t, session, "liveforge_quota_status", map[string]any{}))
	if !quota.Enabled || len(quota.Tenants) != 1 || quota.Tenants[0].Name != "default" {
		t.Fatalf("unexpected quota snapshot: %+v", quota)
	}
}

func TestMCPModerationReviewListDefaultsToOpen(t *testing.T) {
	ts, s, _ := newMCPTestServer(t, mcpTestAuthConfig())
	_, moderation, _ := registerMCPViewModules(s)
	moderation.hits = []core.ModerationHit{{ID: "hit-1", Status: "open"}}
	session := connectMCP(t, ts.URL, "viewer-token")

	out := decodeToolOutput[mcpListModerationReviewsOutput](t, callTool(t, session, "liveforge_list_moderation_reviews", map[string]any{"stream_key": "live/demo", "limit": 500}))
	if out.Total != 1 || out.Hits[0].ID != "hit-1" {
		t.Fatalf("unexpected reviews: %+v", out)
	}
	// An empty status is passed through; the moderation module defaults it to
	// the open queue.
	if moderation.lastFilter.Status != "" || moderation.lastFilter.StreamKey != "live/demo" {
		t.Fatalf("unexpected filter: %+v", moderation.lastFilter)
	}
	if moderation.lastFilter.Limit != mcpMaxViewLimit {
		t.Fatalf("limit = %d, want capped %d", moderation.lastFilter.Limit, mcpMaxViewLimit)
	}
}

func TestMCPOperatorActionsAreAudited(t *testing.T) {
	ts, s, audit := newMCPTestServer(t, mcpTestAuthConfig())
	analyze, moderation, voice := registerMCPViewModules(s)
	session := connectMCP(t, ts.URL, "operator-token")

	names := mcpToolNames(t, session)
	for _, name := range mcpActionToolNames {
		if !names[name] {
			t.Errorf("operator tool set is missing %q", name)
		}
	}

	started := decodeToolOutput[mcpStartAnalyzeSessionOutput](t, callTool(t, session, "liveforge_start_analysis_session", map[string]any{
		"stream_key":   "live/demo",
		"backend":      "vlm",
		"interval_ms":  2000,
		"sampling":     "fps:1",
		"format":       "jpeg",
		"audio_format": "pcm16k",
		"vad":          true,
		"duration_ms":  30000,
	}))
	if started.Session.ID != "sess-1" || len(analyze.started) != 1 {
		t.Fatalf("unexpected start result: %+v started=%+v", started, analyze.started)
	}
	req := analyze.started[0]
	if req.IntervalMS != 2000 || req.StreamKey != "live/demo" || req.Backend != "vlm" ||
		req.Sampling != "fps:1" || req.Format != "jpeg" || req.AudioFormat != "pcm16k" ||
		req.VAD == nil || !*req.VAD || req.DurationMS != 30000 {
		t.Fatalf("unexpected start request: %+v", req)
	}
	if !mcpAuditHas(audit, mcpPermissionAnalyzeWrite, "success") {
		t.Fatalf("missing analyze:write audit entry")
	}

	stopped := decodeToolOutput[mcpStopAnalyzeSessionOutput](t, callTool(t, session, "liveforge_stop_analysis_session", map[string]any{"session_id": "sess-1"}))
	if !stopped.Stopped || len(analyze.stopped) != 1 || analyze.stopped[0] != "sess-1" {
		t.Fatalf("unexpected stop result: %+v", analyze.stopped)
	}

	moderation.hits = []core.ModerationHit{{ID: "hit-1", Status: "open"}}
	hit := decodeToolOutput[core.ModerationHit](t, callTool(t, session, "liveforge_review_moderation_hit", map[string]any{
		"hit_id": "hit-1",
		"status": "resolved",
		"note":   "handled",
	}))
	if hit.ID != "hit-1" || hit.Status != "resolved" {
		t.Fatalf("unexpected review result: %+v", hit)
	}
	if moderation.lastReview != "hit-1|resolved|handled|operator" {
		t.Fatalf("reviewer or note not forwarded: %q", moderation.lastReview)
	}

	dial := decodeToolOutput[mcpDialVoiceCallOutput](t, callTool(t, session, "liveforge_dial_voice_call", map[string]any{
		"target": "sip:1001@example.com",
	}))
	if dial.CallID != "call-2" || dial.StreamKey != "outbound/abc" {
		t.Fatalf("unexpected dial result: %+v", dial)
	}
	if len(voice.dialed) != 1 || voice.dialed[0] != "sip:1001@example.com|" {
		t.Fatalf("unexpected dial request: %+v", voice.dialed)
	}

	hangup := decodeToolOutput[mcpHangupVoiceCallOutput](t, callTool(t, session, "liveforge_hangup_voice_call", map[string]any{"call_id": "call-2"}))
	if !hangup.HungUp || len(voice.hungUp) != 1 || voice.hungUp[0] != "call-2" {
		t.Fatalf("unexpected hangup result: %+v", voice.hungUp)
	}

	for _, permission := range []string{mcpPermissionAnalyzeWrite, mcpPermissionModerationReview, mcpPermissionVoiceAICall} {
		if !mcpAuditHas(audit, permission, "success") {
			t.Errorf("missing successful %s audit entry", permission)
		}
	}
}

func TestMCPActionErrorsReturnToolErrorAndAudit(t *testing.T) {
	ts, s, audit := newMCPTestServer(t, mcpTestAuthConfig())
	analyze, moderation, voice := registerMCPViewModules(s)
	analyze.startErr = errors.New("stream not found")
	moderation.reviewErr = errors.New("moderation hit not found")
	voice.dialErr = errors.New("voiceai is disabled")
	session := connectMCP(t, ts.URL, "operator-token")

	cases := []struct {
		name string
		args map[string]any
	}{
		{"liveforge_start_analysis_session", map[string]any{"stream_key": "live/missing"}},
		{"liveforge_review_moderation_hit", map[string]any{"hit_id": "nope", "status": "resolved"}},
		{"liveforge_dial_voice_call", map[string]any{"target": "sip:1001@example.com"}},
	}
	for _, tc := range cases {
		res := callTool(t, session, tc.name, tc.args)
		if !res.IsError {
			t.Errorf("%s: expected a tool error", tc.name)
		}
	}

	for _, permission := range []string{mcpPermissionAnalyzeWrite, mcpPermissionModerationReview, mcpPermissionVoiceAICall} {
		if !mcpAuditHas(audit, permission, "error") {
			t.Errorf("missing failed %s audit entry", permission)
		}
	}
}

func TestMCPVoiceCallToolsDeclineConfirmation(t *testing.T) {
	ts, s, audit := newMCPTestServer(t, mcpTestAuthConfig())
	_, _, voice := registerMCPViewModules(s)
	session := connectMCPWithOptions(t, ts.URL, "operator-token", &mcp.ClientOptions{
		ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			return &mcp.ElicitResult{Action: "decline"}, nil
		},
	})

	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"liveforge_dial_voice_call", map[string]any{"target": "sip:1001@example.com"}},
		{"liveforge_hangup_voice_call", map[string]any{"call_id": "call-2"}},
	} {
		res := callTool(t, session, tc.name, tc.args)
		if !res.IsError {
			t.Errorf("%s: declined confirmation: expected a tool error", tc.name)
		}
		if !strings.Contains(toolResultText(res), errMCPConfirmationDeclined.Error()) {
			t.Errorf("%s: error = %q, want confirmation declined", tc.name, toolResultText(res))
		}
	}
	if len(voice.dialed) != 0 || len(voice.hungUp) != 0 {
		t.Fatalf("declined tools reached the voice controller: dialed=%v hungUp=%v", voice.dialed, voice.hungUp)
	}
	if mcpAuditHas(audit, mcpPermissionVoiceAICall, "success") || mcpAuditHas(audit, mcpPermissionVoiceAICall, "error") {
		t.Fatal("declined tools must not be audited as executed actions")
	}
}

func toolResultText(res *mcp.CallToolResult) string {
	var parts []string
	for _, content := range res.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			parts = append(parts, text.Text)
		}
	}
	return strings.Join(parts, " ")
}

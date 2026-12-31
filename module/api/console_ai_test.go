package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"golang.org/x/net/html"
)

func TestConsoleAIWorkspaceContract(t *testing.T) {
	doc, script := consoleDocument(t)
	elements := consoleElementsByID(doc)
	workspace := elements["ai-workspace"]
	if workspace == nil {
		t.Fatal("console is missing ai-workspace")
	}
	view := elements["view-ai"]
	if view == nil {
		t.Fatal("console is missing the AI view panel")
	}
	if !consoleHasAttribute(view, "hidden") {
		t.Error("the AI view must start hidden because Streams is the default tab")
	}
	if consoleAttribute(view, "role") != "tabpanel" || consoleAttribute(view, "aria-labelledby") != "tab-ai" {
		t.Error("the AI view must be a tabpanel labelled by tab-ai")
	}
	if !consoleHasClass(view, "console-view") {
		t.Error("the AI view must use the shared console-view class")
	}
	tabs := 0
	walk := func(*html.Node) {}
	walk = func(node *html.Node) {
		if node.Type == html.ElementNode && node.Data == "button" && consoleAttribute(node, "data-view") == "ai" {
			tabs++
			if consoleAttribute(node, "id") != "tab-ai" {
				t.Errorf("AI navigation tab id = %q, want tab-ai", consoleAttribute(node, "id"))
			}
			if consoleAttribute(node, "aria-controls") != "view-ai" {
				t.Errorf("AI navigation tab aria-controls = %q, want view-ai", consoleAttribute(node, "aria-controls"))
			}
			if consoleAttribute(node, "hidden") == "" && consoleHasAttribute(node, "hidden") {
				t.Error("AI navigation tab must not be hidden")
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(doc)
	if tabs != 1 {
		t.Errorf("console navigation has %d AI tabs, want exactly 1", tabs)
	}
	insideView := false
	for node := workspace.Parent; node != nil; node = node.Parent {
		if node == view {
			insideView = true
			break
		}
	}
	if !insideView {
		t.Error("ai-workspace must live inside view-ai")
	}
	for _, id := range []string{
		"btn-ai-workspace",
		"ai-refresh",
		"ai-error",
		"ai-ops-section",
		"ai-ops-streams",
		"ai-ops-viewers",
		"ai-ops-unique",
		"ai-ops-rebuffer",
		"ai-ops-startup",
		"ai-ops-events",
		"ai-ops-window",
		"ai-ops-first-frame",
		"ai-ops-errors",
		"ai-ops-reports",
		"ai-ops-rejects",
		"ai-ops-usage",
		"ai-ops-event-mix",
		"ai-ops-qoe-streams",
		"ai-ops-tbody",
		"ai-ops-empty",
		"ai-ops-qoe-tbody",
		"ai-ops-qoe-empty",
		"ai-moderation-filter",
		"ai-moderation-status",
		"ai-moderation-stream",
		"ai-moderation-note",
		"ai-moderation-tbody",
		"ai-moderation-empty",
		"ai-captures-tbody",
		"ai-captures-empty",
		"ai-highlights-section",
		"ai-highlights-triggered",
		"ai-highlights-ready",
		"ai-highlights-queue",
		"ai-highlights-skipped",
		"ai-highlights-enabled",
		"ai-highlights-events",
		"ai-highlights-rewind",
		"ai-highlights-pattern",
		"ai-highlights-filter",
		"ai-highlights-stream",
		"ai-highlights-state",
		"ai-highlights-tbody",
		"ai-highlights-empty",
		"ai-highlights-note",
		"ai-transcript-form",
		"ai-transcript-stream",
		"ai-transcript-follow",
		"ai-transcript-tbody",
		"ai-transcript-empty",
		"ai-transcript-note",
		"ai-transcript-search-form",
		"ai-transcript-search-q",
		"ai-transcript-search-tbody",
		"ai-transcript-search-empty",
		"ai-transcript-search-note",
		"ai-analyze-form",
		"ai-analyze-stream",
		"ai-analyze-backend",
		"ai-analyze-backends",
		"ai-analyze-mode",
		"ai-analyze-duration",
		"ai-analyze-start",
		"ai-analyze-tbody",
		"ai-analyze-empty",
		"ai-voice-dial-form",
		"ai-voice-target",
		"ai-voice-stream",
		"ai-voice-dial",
		"ai-voice-tbody",
		"ai-voice-empty",
		"ai-quota-tbody",
		"ai-quota-empty",
		"ai-privacy-form",
		"ai-privacy-stream",
		"ai-privacy-status",
		"ai-privacy-purposes",
		"ai-privacy-note",
		"ai-privacy-load",
		"ai-privacy-save",
		"ai-privacy-record",
		"ai-privacy-tbody",
		"ai-privacy-empty",
		"ai-privacy-erase-all",
	} {
		if elements[id] == nil {
			t.Errorf("AI workspace is missing element %q", id)
		}
	}
	for _, id := range []string{"ai-analyze-start", "ai-voice-dial", "ai-privacy-save", "ai-privacy-erase-all"} {
		if elements[id] != nil && consoleAttribute(elements[id], "data-permission") != "operator" {
			t.Errorf("AI control %q must require the operator role", id)
		}
	}
	for _, call := range []string{
		`apiFetch("/api/v1/security/status"`,
		`apiFetch("/api/v1/streams"`,
		`apiFetch("/api/v1/qoe/summary"`,
		`apiFetch("/api/v1/events/timeline"`,
		`apiFetch("/api/v1/moderation/status"`,
		`apiFetch("/api/v1/moderation/reviews"`,
		`apiFetch("/api/v1/moderation/reviews/"`,
		`apiFetch("/api/v1/moderation/actions"`,
		`apiFetch("/api/v1/captures"`,
		`apiFetch("/api/v1/captures/snapshot/"`,
		`apiFetch("/api/v1/captures/clips/"`,
		`apiFetch("/api/v1/transcripts/status"`,
		`apiFetch("/api/v1/transcripts/"`,
		`apiFetch("/api/v1/analyze/status"`,
		`apiFetch("/api/v1/analyze/sessions"`,
		`apiFetch("/api/v1/analyze/sessions/"`,
		`apiFetch("/api/v1/voiceai/status"`,
		`apiFetch("/api/v1/voiceai/calls"`,
		`apiFetch("/api/v1/voiceai/calls/"`,
		`apiFetch("/api/v1/quota/status"`,
		`apiFetch("/api/v1/privacy/status"`,
		`apiFetch("/api/v1/privacy/consent"`,
		`apiFetch("/api/v1/privacy/consent/"`,
	} {
		if !strings.Contains(script, call) {
			t.Errorf("AI workspace endpoint does not use apiFetch: %s", call)
		}
	}
	for _, action := range []string{
		"ai-mod-ack", "ai-mod-resolve", "ai-mod-reopen", "ai-mod-snapshot", "ai-mod-clip", "ai-mod-erase",
		"ai-mod-mute", "ai-mod-cut", "ai-mod-slate",
		"ai-analyze-stop", "ai-voice-hangup", "ai-privacy-withdraw", "ai-privacy-erase",
	} {
		if !strings.Contains(script, `"`+action+`"`) {
			t.Errorf("AI workspace dynamic action %q is not registered", action)
		}
	}
	for _, function := range []string{"renderAIModeration", "renderAICaptures", "renderAIAnalyzeSessions", "renderAIVoiceCalls", "renderAIPrivacyRecords"} {
		if strings.Contains(consoleFunctionSource(t, script, function), "onclick=") {
			t.Errorf("%s constructs inline click handlers", function)
		}
	}
	if strings.Contains(script, `classList.add("ai-route")`) || strings.Contains(script, `contains("ai-route")`) {
		t.Error("AI workspace must be selected through the shared tab router, not a separate ai-route body class")
	}
	if !strings.Contains(script, `switchTab(location.pathname === "/console/ai" ? "ai" : "streams")`) {
		t.Error("console init must select the AI tab on /console/ai")
	}
	refreshers := consoleFunctionSource(t, script, "refreshActiveView")
	_ = refreshers
	if !strings.Contains(consoleFunctionSource(t, script, "refreshAIWorkspace"), "refreshAIOps(signal)") {
		t.Error("the AI workspace refresh must load the operations overview")
	}
	if !strings.Contains(script, `ai: function(signal) { return refreshAIWorkspace(signal); }`) {
		t.Error("active view refreshers must refresh the AI workspace when the AI tab is active")
	}
	initStart := strings.Index(script, "/* === Init === */")
	if initStart < 0 || !strings.Contains(script[initStart:], "initializeConsoleAI();") {
		t.Error("console init must wire the AI workspace controls on every console view")
	}
	openAI := consoleFunctionSource(t, script, "openAIWorkspace")
	if !strings.Contains(openAI, `switchTab("ai")`) {
		t.Error("the topbar AI shortcut must switch to the AI tab")
	}
	if !strings.Contains(openAI, `location.href = "/console/ai"`) {
		t.Error("the topbar AI shortcut must keep the /console/ai fallback")
	}
	if strings.Contains(script, "startAIPolling") || strings.Contains(script, "stopAIPolling") {
		t.Error("AI workspace polling must use the shared active view polling")
	}
	if strings.Contains(script, "sessionStorage") || strings.Contains(script, "Authorization") {
		t.Error("AI workspace script must not persist or render bearer credentials")
	}
}

type consoleAIStub struct {
	mu         sync.Mutex
	role       string
	hitStatus  string
	captures   []map[string]any
	requests   []string
	requestRaw map[string]string
}

func newConsoleAIStub(role string) *consoleAIStub {
	return &consoleAIStub{role: role, hitStatus: "open", requestRaw: map[string]string{}}
}

func (s *consoleAIStub) hasRequest(method, path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, request := range s.requests {
		if request == method+" "+path {
			return true
		}
	}
	return false
}

func (s *consoleAIStub) bodyOf(method, path string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requestRaw[method+" "+path]
}

func (s *consoleAIStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/console" || r.URL.Path == "/console/ai" || r.URL.Path == "/console/publish":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(consoleHTML)
		return
	case strings.HasPrefix(r.URL.Path, "/console/static/"):
		if strings.HasPrefix(r.URL.Path, "/console/static/console-") || strings.HasSuffix(r.URL.Path, "/yaml.min.js") {
			staticHandler().ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		return
	}
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	key := r.Method + " " + r.URL.Path
	s.requests = append(s.requests, key)
	if len(body) > 0 {
		s.requestRaw[key] = string(body)
	}
	w.Header().Set("Content-Type", "application/json")
	write := func(data any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}
	switch {
	case r.URL.Path == "/api/v1/security/status":
		write(map[string]any{"console_role": s.role})
	case r.URL.Path == "/api/v1/server/info":
		write(map[string]any{"version": "test", "endpoints": map[string]any{}})
	case r.URL.Path == "/api/v1/server/stats":
		write(map[string]any{"connections": 0})
	case r.URL.Path == "/api/v1/moderation/status":
		open, reviewed := 1, 0
		if s.hitStatus != "open" {
			open, reviewed = 0, 1
		}
		write(map[string]any{"enabled": true, "open": open, "retained": 1, "kicks": 1, "mutes": 0, "cuts": 0, "reviewed": reviewed})
	case r.URL.Path == "/api/v1/moderation/reviews":
		write([]map[string]any{{
			"id": "42", "time": "2026-12-24T10:00:00Z", "stream_key": "live/test", "rule": "adult",
			"label": "nsfw", "confidence": 0.91, "text": "bad text", "action": "kick", "kicked": true,
			"window_start_ms": 1000, "window_end_ms": 4000, "status": s.hitStatus,
		}})
	case r.URL.Path == "/api/v1/moderation/reviews/42" && r.Method == http.MethodPost:
		s.hitStatus = "acknowledged"
		write(map[string]any{"id": "42", "status": s.hitStatus})
	case r.URL.Path == "/api/v1/moderation/actions" && r.Method == http.MethodPost:
		var request struct {
			HitID      string `json:"hit_id"`
			Action     string `json:"action"`
			DurationMS int64  `json:"duration_ms"`
		}
		_ = json.Unmarshal(body, &request)
		write(map[string]any{
			"hit_id": "42", "stream_key": "live/test", "action": request.Action, "applied": true,
			"kicked": request.Action == "slate", "duration_ms": request.DurationMS, "manual": true, "operator": s.role,
		})
	case r.URL.Path == "/api/v1/captures":
		write(map[string]any{"captures": s.captures})
	case r.URL.Path == "/api/v1/captures/snapshot/live/test" && r.Method == http.MethodPost:
		artifact := map[string]any{"id": "cap-snap", "kind": "snapshot", "stream_key": "live/test", "state": "ready", "size_bytes": 2048, "created_at": "2026-12-24T10:00:01Z", "content_path": "/api/v1/captures/cap-snap/content"}
		s.captures = append([]map[string]any{artifact}, s.captures...)
		write(artifact)
	case r.URL.Path == "/api/v1/captures/clips/live/test" && r.Method == http.MethodPost:
		artifact := map[string]any{"id": "cap-clip", "kind": "clip", "stream_key": "live/test", "state": "pending", "size_bytes": 0, "duration_ms": 3000, "created_at": "2026-12-24T10:00:02Z"}
		s.captures = append([]map[string]any{artifact}, s.captures...)
		write(artifact)
	case r.URL.Path == "/api/v1/transcripts/status":
		write(map[string]any{"enabled": true, "streams": 1, "segments": 1, "accepted": 1, "dropped": 0, "from_analysis": true})
	case r.URL.Path == "/api/v1/transcripts/live/test":
		write(map[string]any{"stream_key": "live/test", "total": 1, "segments": []map[string]any{{"id": "s1", "start_ms": 0, "end_ms": 1500, "text": "hello world", "speaker": "spk", "confidence": 0.9, "source": "analysis"}}})
	case r.URL.Path == "/api/v1/analyze/status":
		write(map[string]any{"enabled": true, "backends": []string{"vision"}, "active_sessions": 1, "jobs_sent": 3, "jobs_failed": 0, "events_emitted": 2, "consent_skips": 0, "quota_rejects": 0})
	case r.URL.Path == "/api/v1/analyze/sessions" && r.Method == http.MethodGet:
		write(map[string]any{"sessions": []map[string]any{{"id": "sess-1", "stream_key": "live/test", "backend": "vision", "trigger": "manual", "mode": "video", "state": "running", "windows_sent": 2, "started_at": "2026-12-24T10:00:00Z"}}})
	case r.URL.Path == "/api/v1/voiceai/status":
		write(map[string]any{"enabled": true, "endpoint": "ws://ai.local/ws", "protocol": "twilio", "sample_rate": 8000, "outbound_enabled": true, "active_calls": 1, "frames_sent": 50, "barge_ins": 1, "clears": 0, "reconnects": 0})
	case r.URL.Path == "/api/v1/voiceai/calls":
		write(map[string]any{"calls": []map[string]any{{"stream_key": "live/voice", "call_id": "call-1", "direction": "outbound", "state": "active", "started_at": "2026-12-24T10:00:00Z", "reconnects": 0, "frames_sent": 10}}})
	case r.URL.Path == "/api/v1/streams":
		write(map[string]any{"streams": []map[string]any{
			{"key": "live/test", "state": "publishing", "subscribers": map[string]any{"rtmp": 2}},
			{"key": "live/other", "state": "idle"},
		}})
	case r.URL.Path == "/api/v1/qoe/summary":
		write(map[string]any{
			"total_reports": 12,
			"streams": []map[string]any{
				{"stream_key": "live/test", "tenant": "default", "active_sessions": 3, "unique_viewers": 5, "sessions": 10, "first_frames": 9, "first_frame_rate": 0.9, "startup_ms_avg": 850, "startup_samples": 8, "startup_ms_total": 6800, "rebuffer_ms_total": 4000, "watch_ms_total": 96000, "rebuffer_ratio": 0.04, "errors": 2, "stall_count": 1},
				{"stream_key": "live/other", "tenant": "acme", "active_sessions": 1, "unique_viewers": 2, "sessions": 4, "first_frames": 4, "first_frame_rate": 1.0, "startup_ms_avg": 700, "startup_samples": 4, "startup_ms_total": 2800, "rebuffer_ms_total": 0, "watch_ms_total": 50000, "rebuffer_ratio": 0, "errors": 0, "stall_count": 0},
			},
		})
	case r.URL.Path == "/api/v1/events/timeline":
		now := time.Now().UTC()
		write(map[string]any{"events": []map[string]any{
			{"seq": 1, "time": now.Add(-2 * time.Minute).Format(time.RFC3339), "event": "on_analysis", "stream_key": "live/test"},
			{"seq": 2, "time": now.Add(-3 * time.Minute).Format(time.RFC3339), "event": "on_moderation", "stream_key": "live/test"},
			{"seq": 3, "time": now.Add(-3 * time.Minute).Format(time.RFC3339), "event": "on_analysis", "stream_key": "live/other"},
			{"seq": 4, "time": now.Add(-2 * time.Hour).Format(time.RFC3339), "event": "on_analysis", "stream_key": "live/test"},
			{"seq": 5, "time": now.Add(-1 * time.Minute).Format(time.RFC3339), "event": "on_alarm", "stream_key": "live/test"},
		}, "count": 5, "limit": 500})
	case r.URL.Path == "/api/v1/quota/status":
		write(map[string]any{
			"enabled": true, "window": "1h",
			"tenants": []map[string]any{{
				"name": "default", "stream_pattern": "*",
				"limits":   map[string]any{"max_publishers": 10, "max_subscribers": 20, "max_analyze_sessions": 2, "max_voice_calls": 2, "max_capture_bytes": 1048576},
				"usage":    map[string]any{"publishers": 1, "subscribers": 2, "analyze_sessions": 1, "voice_calls": 1, "capture_bytes": 512, "analyze_bytes": 1024, "voice_seconds": 5},
				"counters": map[string]any{"admitted_publishers": 3, "admitted_subscribers": 4, "rejected_publishers": 1},
			}},
			"totals": map[string]any{"rejected_publishers": 1, "rejected_subscribers": 0, "rejected_analyze": 0, "rejected_voice": 0, "rejected_capture": 0},
		})
	case r.URL.Path == "/api/v1/privacy/status":
		write(map[string]any{"enabled": true, "redaction_enabled": true, "patterns": []string{"email"}, "custom_patterns": 0, "consent_default": "deny", "consent_records": 1})
	case r.URL.Path == "/api/v1/privacy/consent":
		if s.role != "operator" && s.role != "admin" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"forbidden"}`))
			return
		}
		write(map[string]any{"count": 1, "records": []map[string]any{{"stream_key": "live/test", "status": "granted", "purposes": []string{"analyze"}, "updated_at": "2026-12-24T10:00:00Z", "updated_by": "operator", "note": "ok"}}})
	default:
		write(map[string]any{})
	}
}

func withConsoleAIBrowser(t *testing.T, role string, run func(context.Context, *consoleAIStub)) {
	t.Helper()
	if testing.Short() {
		if os.Getenv("LIVEFORGE_REQUIRE_BROWSER") == "1" {
			t.Fatal("LIVEFORGE_REQUIRE_BROWSER=1 cannot be combined with -short")
		}
		t.Skip("skipping AI workspace browser behavior in short mode")
	}
	stub := newConsoleAIStub(role)
	server := httptest.NewServer(stub)
	defer server.Close()

	allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(os.Getenv("CHROME_BIN")),
		chromedp.Flag("headless", true),
		chromedp.Flag("disable-gpu", true),
		chromedp.Flag("no-sandbox", true),
		chromedp.Flag("disable-dev-shm-usage", true),
	)...)
	defer allocCancel()
	browserCtx, browserCancel := chromedp.NewContext(allocCtx)
	defer browserCancel()
	if err := chromedp.Run(browserCtx, chromedp.Navigate(server.URL+"/console/ai"), chromedp.WaitReady("body")); err != nil {
		if strings.Contains(err.Error(), "websocket url timeout") || strings.Contains(err.Error(), "executable file not found") {
			if os.Getenv("LIVEFORGE_REQUIRE_BROWSER") == "1" {
				t.Fatalf("required headless Chrome unavailable: %v", err)
			}
			t.Skipf("headless Chrome unavailable: %v", err)
		}
		t.Fatalf("open AI workspace: %v", err)
	}
	if err := chromedp.Run(browserCtx, consoleAwait(`(async function(){ stopActiveViewPolling(); await refreshAIWorkspace(); return true; })()`, nil)); err != nil {
		t.Fatalf("refresh AI workspace: %v", err)
	}
	run(browserCtx, stub)
}

func TestConsoleAIWorkspaceBrowserBehavior(t *testing.T) {
	withConsoleAIBrowser(t, "operator", func(browserCtx context.Context, stub *consoleAIStub) {
		var initial struct {
			TabSelected    bool   `json:"tabSelected"`
			Visible        bool   `json:"visible"`
			NavVisible     bool   `json:"navVisible"`
			StreamsHidden  bool   `json:"streamsHidden"`
			ModOpen        string `json:"modOpen"`
			ModRows        int    `json:"modRows"`
			CaptureRows    int    `json:"captureRows"`
			AnalyzeRows    int    `json:"analyzeRows"`
			VoiceRows      int    `json:"voiceRows"`
			QuotaRows      int    `json:"quotaRows"`
			PrivacyRows    int    `json:"privacyRows"`
			TranscriptNote string `json:"transcriptNote"`
			OpsStreams     string `json:"opsStreams"`
			OpsViewers     string `json:"opsViewers"`
			OpsUnique      string `json:"opsUnique"`
			OpsRebuffer    string `json:"opsRebuffer"`
			OpsStartup     string `json:"opsStartup"`
			OpsEvents      string `json:"opsEvents"`
			OpsErrors      string `json:"opsErrors"`
			OpsRejects     string `json:"opsRejects"`
			OpsMix         string `json:"opsMix"`
			OpsUsage       string `json:"opsUsage"`
			OpsQoERows     int    `json:"opsQoERows"`
			OpsTenantRows  int    `json:"opsTenantRows"`
		}
		if err := chromedp.Run(browserCtx, consoleAwait(`(function(){
			return {
				tabSelected: document.getElementById("tab-ai").getAttribute("aria-selected") === "true",
				visible: document.getElementById("view-ai").getClientRects().length > 0,
				navVisible: getComputedStyle(document.getElementById("nav-tabs")).display !== "none",
				streamsHidden: document.getElementById("view-streams").hidden,
				modOpen: document.getElementById("ai-mod-open").textContent,
				modRows: document.querySelectorAll("#ai-moderation-tbody tr").length,
				captureRows: document.querySelectorAll("#ai-captures-tbody tr").length,
				analyzeRows: document.querySelectorAll("#ai-analyze-tbody tr").length,
				voiceRows: document.querySelectorAll("#ai-voice-tbody tr").length,
				quotaRows: document.querySelectorAll("#ai-quota-tbody tr").length,
				privacyRows: document.querySelectorAll("#ai-privacy-tbody tr").length,
				transcriptNote: document.getElementById("ai-transcript-note").textContent,
				opsStreams: document.getElementById("ai-ops-streams").textContent,
				opsViewers: document.getElementById("ai-ops-viewers").textContent,
				opsUnique: document.getElementById("ai-ops-unique").textContent,
				opsRebuffer: document.getElementById("ai-ops-rebuffer").textContent,
				opsStartup: document.getElementById("ai-ops-startup").textContent,
				opsEvents: document.getElementById("ai-ops-events").textContent,
				opsErrors: document.getElementById("ai-ops-errors").textContent,
				opsRejects: document.getElementById("ai-ops-rejects").textContent,
				opsMix: document.getElementById("ai-ops-event-mix").textContent,
				opsUsage: document.getElementById("ai-ops-usage").textContent,
				opsQoERows: document.querySelectorAll("#ai-ops-qoe-tbody tr").length,
				opsTenantRows: document.querySelectorAll("#ai-ops-tbody tr").length
			};
		})()`, &initial)); err != nil {
			t.Fatalf("probe AI workspace render: %v", err)
		}
		if !initial.TabSelected || !initial.Visible || !initial.NavVisible || !initial.StreamsHidden {
			t.Errorf("AI tab state = %#v", initial)
		}
		if initial.ModOpen != "1" || initial.ModRows != 1 || initial.CaptureRows != 0 || initial.AnalyzeRows != 1 || initial.VoiceRows != 1 || initial.QuotaRows != 1 || initial.PrivacyRows != 1 {
			t.Errorf("AI workspace rows = %#v", initial)
		}
		if initial.OpsStreams != "1" || initial.OpsViewers != "4" || initial.OpsUnique != "7" ||
			initial.OpsRebuffer != "2.67%" || initial.OpsStartup != "800 ms" || initial.OpsEvents != "4" ||
			initial.OpsErrors != "2 / 1" || initial.OpsRejects != "1" ||
			initial.OpsMix != "on_analysis 2, on_alarm 1, on_moderation 1" ||
			!strings.Contains(initial.OpsUsage, "1.0 KiB") || !strings.Contains(initial.OpsUsage, "5 s") ||
			initial.OpsQoERows != 2 || initial.OpsTenantRows != 1 {
			t.Errorf("AI operations overview = %#v", initial)
		}

		var switching struct {
			StreamsVisible bool `json:"streamsVisible"`
			AIHidden       bool `json:"aiHidden"`
			AIVisible      bool `json:"aiVisible"`
			StreamsHidden  bool `json:"streamsHidden"`
			TabSelected    bool `json:"tabSelected"`
		}
		if err := chromedp.Run(browserCtx, consoleAwait(`(function(){
			switchTab("streams");
			const streamsVisible = !document.getElementById("view-streams").hidden;
			const aiHidden = document.getElementById("view-ai").hidden;
			document.getElementById("tab-ai").click();
			const result = {
				streamsVisible: streamsVisible,
				aiHidden: aiHidden,
				aiVisible: !document.getElementById("view-ai").hidden && document.getElementById("view-ai").getClientRects().length > 0,
				streamsHidden: document.getElementById("view-streams").hidden,
				tabSelected: document.getElementById("tab-ai").getAttribute("aria-selected") === "true"
			};
			stopActiveViewPolling();
			return result;
		})()`, &switching)); err != nil {
			t.Fatalf("switch console tabs to and from AI: %v", err)
		}
		if !switching.StreamsVisible || !switching.AIHidden || !switching.AIVisible || !switching.StreamsHidden || !switching.TabSelected {
			t.Errorf("AI tab switching = %#v", switching)
		}

		var transcriptText string
		if err := chromedp.Run(browserCtx, consoleAwait(`(async function(){
			document.getElementById("ai-transcript-stream").value = "live/test";
			document.getElementById("ai-transcript-form").dispatchEvent(new Event("submit", {cancelable:true, bubbles:true}));
			for (var i = 0; i < 100 && document.querySelectorAll("#ai-transcript-tbody tr").length === 0; i++) {
				await new Promise(function(resolve) { setTimeout(resolve, 25); });
			}
			return document.getElementById("ai-transcript-tbody").textContent + "|" + document.getElementById("ai-transcript-note").textContent;
		})()`, &transcriptText)); err != nil {
			t.Fatalf("load transcript live view: %v", err)
		}
		if !strings.Contains(transcriptText, "hello world") || !strings.Contains(transcriptText, "00:01.5") || !strings.Contains(transcriptText, "live/test: 1 segment") {
			t.Errorf("transcript live view = %q", transcriptText)
		}

		var ackStatus string
		if err := chromedp.Run(browserCtx, consoleAwait(`(async function(){
			document.querySelector('[data-action="ai-mod-ack"]').click();
			for (var i = 0; i < 100; i++) {
				var statusCell = document.querySelector("#ai-moderation-tbody tr td:nth-child(6)");
				if (statusCell && statusCell.textContent === "acknowledged") return statusCell.textContent;
				await new Promise(function(resolve) { setTimeout(resolve, 25); });
			}
			return "";
		})()`, &ackStatus)); err != nil {
			t.Fatalf("acknowledge moderation hit: %v", err)
		}
		if ackStatus != "acknowledged" {
			t.Errorf("acknowledged hit status = %q", ackStatus)
		}

		var capturesText string
		if err := chromedp.Run(browserCtx, consoleAwait(`(async function(){
			document.querySelector('[data-action="ai-mod-snapshot"]').click();
			for (var i = 0; i < 100 && document.querySelectorAll("#ai-captures-tbody tr").length < 1; i++) {
				await new Promise(function(resolve) { setTimeout(resolve, 25); });
			}
			document.querySelector('[data-action="ai-mod-clip"]').click();
			for (var i = 0; i < 100 && document.querySelectorAll("#ai-captures-tbody tr").length < 2; i++) {
				await new Promise(function(resolve) { setTimeout(resolve, 25); });
			}
			return document.getElementById("ai-captures-tbody").textContent;
		})()`, &capturesText)); err != nil {
			t.Fatalf("capture snapshot and clip from moderation hit: %v", err)
		}
		if !strings.Contains(capturesText, "snapshot") || !strings.Contains(capturesText, "clip") {
			t.Errorf("capture rows = %q", capturesText)
		}

		var thumbnail struct {
			Count int    `json:"count"`
			Src   string `json:"src"`
			Href  string `json:"href"`
			Alt   string `json:"alt"`
		}
		if err := chromedp.Run(browserCtx, consoleAwait(`(async function(){
			for (var i = 0; i < 100; i++) {
				var img = document.querySelector("#ai-moderation-tbody img.ai-snapshot-thumb");
				if (img) {
					var link = img.closest("a");
					return {
						count: document.querySelectorAll("#ai-moderation-tbody img.ai-snapshot-thumb").length,
						src: img.getAttribute("src"),
						href: link ? link.getAttribute("href") : "",
						alt: img.getAttribute("alt")
					};
				}
				await new Promise(function(resolve) { setTimeout(resolve, 25); });
			}
			return {count: 0};
		})()`, &thumbnail)); err != nil {
			t.Fatalf("probe moderation snapshot thumbnail: %v", err)
		}
		if thumbnail.Count != 1 || !strings.HasSuffix(thumbnail.Src, "/api/v1/captures/cap-snap/content") || !strings.HasSuffix(thumbnail.Href, "/api/v1/captures/cap-snap/content") || thumbnail.Alt != "Snapshot preview" {
			t.Errorf("moderation snapshot thumbnail = %#v", thumbnail)
		}

		manualActions := []struct {
			action   string
			message  string
			bodyWant []string
			bodyGone []string
		}{
			{"mute", `Mute stream "live/test" for 5 seconds?`, []string{`"action":"mute"`, `"duration_ms":5000`}, nil},
			{"cut", `Cut stream "live/test" for 5 seconds?`, []string{`"action":"cut"`, `"duration_ms":5000`}, nil},
			{"slate", `Switch stream "live/test" to the configured slate stream?`, []string{`"action":"slate"`}, []string{`"duration_ms"`}},
		}
		for _, manual := range manualActions {
			var message string
			probe := `(async function(){
				document.querySelector('[data-action="ai-mod-` + manual.action + `"]').click();
				var message = document.getElementById("modal-msg").textContent;
				document.getElementById("modal-confirm").click();
				for (var i = 0; i < 200; i++) {
					if (!document.getElementById("modal").classList.contains("active")) return message;
					await new Promise(function(resolve) { setTimeout(resolve, 25); });
				}
				return message + "|timeout";
			})()`
			if err := chromedp.Run(browserCtx, consoleAwait(probe, &message)); err != nil {
				t.Fatalf("apply moderation %s action: %v", manual.action, err)
			}
			if message != manual.message {
				t.Errorf("moderation %s confirmation = %q, want %q", manual.action, message, manual.message)
			}
			body := stub.bodyOf("POST", "/api/v1/moderation/actions")
			for _, want := range manual.bodyWant {
				if !strings.Contains(body, want) {
					t.Errorf("moderation %s request body = %q, want %s", manual.action, body, want)
				}
			}
			for _, gone := range manual.bodyGone {
				if strings.Contains(body, gone) {
					t.Errorf("moderation %s request body = %q, must not contain %s", manual.action, body, gone)
				}
			}
		}

		for _, want := range [][2]string{
			{"POST", "/api/v1/moderation/reviews/42"},
			{"POST", "/api/v1/moderation/actions"},
			{"POST", "/api/v1/captures/snapshot/live/test"},
			{"POST", "/api/v1/captures/clips/live/test"},
			{"GET", "/api/v1/transcripts/live/test"},
			{"GET", "/api/v1/streams"},
			{"GET", "/api/v1/qoe/summary"},
			{"GET", "/api/v1/events/timeline"},
		} {
			if !stub.hasRequest(want[0], want[1]) {
				t.Errorf("AI workspace did not send %s %s", want[0], want[1])
			}
		}
		if body := stub.bodyOf("POST", "/api/v1/captures/clips/live/test"); !strings.Contains(body, `"from":1000`) || !strings.Contains(body, `"to":4000`) {
			t.Errorf("clip request body = %q, want moderation window", body)
		}
		if body := stub.bodyOf("POST", "/api/v1/moderation/reviews/42"); !strings.Contains(body, `"status":"acknowledged"`) {
			t.Errorf("review request body = %q", body)
		}
	})
}

func TestConsoleAIWorkspaceViewerIsReadOnly(t *testing.T) {
	withConsoleAIBrowser(t, "viewer", func(browserCtx context.Context, stub *consoleAIStub) {
		var probe struct {
			AnalyzeDisabled   bool   `json:"analyzeDisabled"`
			VoiceDisabled     bool   `json:"voiceDisabled"`
			PrivacyDisabled   bool   `json:"privacyDisabled"`
			EraseDisabled     bool   `json:"eraseDisabled"`
			ModerationActions int    `json:"moderationActions"`
			PrivacyEmpty      string `json:"privacyEmpty"`
		}
		if err := chromedp.Run(browserCtx, consoleAwait(`(function(){
			return {
				analyzeDisabled: document.getElementById("ai-analyze-start").disabled,
				voiceDisabled: document.getElementById("ai-voice-dial").disabled,
				privacyDisabled: document.getElementById("ai-privacy-save").disabled,
				eraseDisabled: document.getElementById("ai-privacy-erase-all").disabled,
				moderationActions: document.querySelectorAll("#ai-moderation-tbody [data-action]").length,
				privacyEmpty: document.querySelector("#ai-privacy-empty .empty-sub").textContent
			};
		})()`, &probe)); err != nil {
			t.Fatalf("probe viewer AI workspace: %v", err)
		}
		if !probe.AnalyzeDisabled || !probe.VoiceDisabled || !probe.PrivacyDisabled || !probe.EraseDisabled {
			t.Errorf("viewer write controls must be disabled: %#v", probe)
		}
		if probe.ModerationActions != 0 {
			t.Errorf("viewer moderation row actions = %d, want 0", probe.ModerationActions)
		}
		if probe.PrivacyEmpty != "Operator role required to list consent decisions" {
			t.Errorf("viewer consent list hint = %q", probe.PrivacyEmpty)
		}
		if stub.hasRequest("GET", "/api/v1/privacy/consent") {
			t.Error("viewer must not request the operator-only consent list")
		}
	})
}

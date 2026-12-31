package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// grafanaMetricRef matches metric identifiers referenced by dashboard and
// alert PromQL expressions.
var grafanaMetricRef = regexp.MustCompile(`\b(?:liveforge|gen_ai)_[a-z0-9_]+\b`)

// grafanaKnownMetrics mirrors the metric families exported by module/metrics,
// the QoE collector, analysis, voice AI, and optional GenAI collectors.
var grafanaKnownMetrics = map[string]bool{
	"liveforge_server_streams_active":             true,
	"liveforge_server_connections_active":         true,
	"liveforge_server_uptime_seconds":             true,
	"liveforge_config_consecutive_failures":       true,
	"liveforge_config_pending_restart":            true,
	"liveforge_config_callback_failures":          true,
	"liveforge_config_callbacks_dropped":          true,
	"liveforge_config_changes_total":              true,
	"liveforge_api_authentication_failures_total": true,
	"liveforge_api_authorization_failures_total":  true,
	"liveforge_api_rate_limit_denials_total":      true,
	"liveforge_api_audit_events_total":            true,
	"liveforge_stream_bytes_in_total":             true,
	"liveforge_stream_video_frames_total":         true,
	"liveforge_stream_audio_frames_total":         true,
	"liveforge_stream_bitrate_kbps":               true,
	"liveforge_stream_fps":                        true,
	"liveforge_stream_uptime_seconds":             true,
	"liveforge_stream_subscribers":                true,
	"liveforge_stream_gop_cache_frames":           true,
	"liveforge_qoe_reports_total":                 true,
	"liveforge_qoe_cmcd_reports_total":            true,
	"liveforge_qoe_sessions_total":                true,
	"liveforge_qoe_first_frames_total":            true,
	"liveforge_qoe_stalls_total":                  true,
	"liveforge_qoe_errors_total":                  true,
	"liveforge_qoe_watch_ms_total":                true,
	"liveforge_qoe_rebuffer_ms_total":             true,
	"liveforge_qoe_startup_ms_total":              true,
	"liveforge_qoe_startup_samples_total":         true,
	"liveforge_qoe_window_active_sessions":        true,
	"liveforge_qoe_window_unique_viewers":         true,
	"liveforge_qoe_window_first_frame_rate":       true,
	"liveforge_qoe_window_startup_ms_avg":         true,
	"liveforge_qoe_window_rebuffer_ratio":         true,
	"liveforge_qoe_window_latency_ms_avg":         true,
	"liveforge_stream_qoe_active_sessions":        true,
	"liveforge_stream_qoe_unique_viewers":         true,
	"liveforge_stream_qoe_rebuffer_ratio":         true,
	"liveforge_stream_qoe_startup_ms_avg":         true,
	"liveforge_stream_qoe_errors":                 true,
	"liveforge_analyze_roundtrip_seconds":         true,
	"liveforge_voiceai_turn_seconds":              true,
	"liveforge_voiceai_bargein_seconds":           true,
	"liveforge_voiceai_asr_seconds":               true,
	"gen_ai_client_operation_duration_seconds":    true,
	"gen_ai_client_token_usage":                   true,
}

// grafanaGenAILabels are label names that share the gen_ai_ prefix with
// GenAI metrics and must not be treated as metric references.
var grafanaGenAILabels = map[string]bool{
	"gen_ai_operation_name":   true,
	"gen_ai_provider_name":    true,
	"gen_ai_request_model":    true,
	"gen_ai_response_model":   true,
	"gen_ai_token_type":       true,
	"gen_ai_client_operation": true,
}

func checkGrafanaExprMetrics(t *testing.T, origin, expr string) {
	t.Helper()
	if strings.TrimSpace(expr) == "" {
		t.Fatalf("%s has an empty PromQL expression", origin)
	}
	for _, ref := range grafanaMetricRef.FindAllString(expr, -1) {
		if grafanaGenAILabels[ref] {
			continue
		}
		base := ref
		for _, suffix := range []string{"_bucket", "_sum", "_count"} {
			if strings.HasSuffix(base, suffix) {
				base = strings.TrimSuffix(base, suffix)
				break
			}
		}
		if !grafanaKnownMetrics[base] {
			t.Errorf("%s references unknown metric %q", origin, ref)
		}
	}
}

func TestGrafanaOverviewDashboard(t *testing.T) {
	path := filepath.Join("..", "deploy", "grafana", "liveforge-overview.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var dashboard struct {
		Title         string `json:"title"`
		UID           string `json:"uid"`
		SchemaVersion int    `json:"schemaVersion"`
		Templating    struct {
			List []struct {
				Name string `json:"name"`
			} `json:"list"`
		} `json:"templating"`
		Panels []struct {
			ID      int    `json:"id"`
			Type    string `json:"type"`
			Title   string `json:"title"`
			Targets []struct {
				Expr string `json:"expr"`
			} `json:"targets"`
		} `json:"panels"`
	}
	if err := json.Unmarshal(raw, &dashboard); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	if dashboard.Title != "LiveForge Overview" {
		t.Errorf("dashboard title = %q, want LiveForge Overview", dashboard.Title)
	}
	if dashboard.UID != "liveforge-overview" {
		t.Errorf("dashboard uid = %q, want liveforge-overview", dashboard.UID)
	}
	if dashboard.SchemaVersion < 39 {
		t.Errorf("dashboard schemaVersion = %d, want at least 39", dashboard.SchemaVersion)
	}
	hasDatasourceInput := false
	for _, variable := range dashboard.Templating.List {
		if variable.Name == "DS_PROMETHEUS" {
			hasDatasourceInput = true
		}
	}
	if !hasDatasourceInput {
		t.Error("dashboard is missing the DS_PROMETHEUS datasource input")
	}

	ids := make(map[int]bool)
	contentPanels := 0
	for _, panel := range dashboard.Panels {
		if ids[panel.ID] {
			t.Errorf("duplicate panel id %d", panel.ID)
		}
		ids[panel.ID] = true
		if panel.Type == "row" {
			continue
		}
		contentPanels++
		if panel.Title == "" {
			t.Errorf("panel %d has no title", panel.ID)
		}
		if len(panel.Targets) == 0 {
			t.Errorf("panel %d (%s) has no targets", panel.ID, panel.Title)
		}
		for _, target := range panel.Targets {
			checkGrafanaExprMetrics(t, panel.Title, target.Expr)
		}
	}
	if contentPanels < 20 {
		t.Errorf("dashboard has %d content panels, want at least 20", contentPanels)
	}
	for _, required := range []string{
		"liveforge_qoe_window_rebuffer_ratio",
		"liveforge_qoe_window_startup_ms_avg",
		"liveforge_stream_qoe_active_sessions",
		"liveforge_analyze_roundtrip_seconds_bucket",
		"liveforge_voiceai_turn_seconds_bucket",
	} {
		if !strings.Contains(string(raw), required) {
			t.Errorf("dashboard does not reference %q", required)
		}
	}
}

func TestGrafanaAlertRules(t *testing.T) {
	path := filepath.Join("..", "deploy", "grafana", "liveforge-alerts.yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var rules struct {
		Groups []struct {
			Name  string `yaml:"name"`
			Rules []struct {
				Alert       string            `yaml:"alert"`
				Expr        string            `yaml:"expr"`
				For         string            `yaml:"for"`
				Labels      map[string]string `yaml:"labels"`
				Annotations map[string]string `yaml:"annotations"`
			} `yaml:"rules"`
		} `yaml:"groups"`
	}
	if err := yaml.Unmarshal(raw, &rules); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	if len(rules.Groups) == 0 {
		t.Fatal("alert rules file has no groups")
	}
	seen := make(map[string]bool)
	var exprs strings.Builder
	for _, group := range rules.Groups {
		if group.Name == "" {
			t.Error("alert group has no name")
		}
		for _, rule := range group.Rules {
			if rule.Alert == "" || !strings.HasPrefix(rule.Alert, "LiveForge") {
				t.Errorf("alert %q must start with LiveForge", rule.Alert)
			}
			if seen[rule.Alert] {
				t.Errorf("duplicate alert %q", rule.Alert)
			}
			seen[rule.Alert] = true
			if rule.For == "" {
				t.Errorf("alert %q has no for duration", rule.Alert)
			}
			switch rule.Labels["severity"] {
			case "critical", "warning", "info":
			default:
				t.Errorf("alert %q has invalid severity %q", rule.Alert, rule.Labels["severity"])
			}
			if rule.Annotations["summary"] == "" {
				t.Errorf("alert %q has no summary annotation", rule.Alert)
			}
			checkGrafanaExprMetrics(t, rule.Alert, rule.Expr)
			exprs.WriteString(rule.Expr)
			exprs.WriteString("\n")
		}
	}
	for _, required := range []string{
		"LiveForgeTargetDown",
		"LiveForgeQoERebufferHigh",
		"LiveForgeQoEStartupSlow",
		"LiveForgeAnalyzeBackendErrors",
		"LiveForgeVoiceTurnSlow",
		"LiveForgeConfigPendingRestart",
	} {
		if !seen[required] {
			t.Errorf("missing required alert %q", required)
		}
	}
	combined := exprs.String()
	for _, metric := range []string{
		"liveforge_qoe_window_rebuffer_ratio",
		"liveforge_analyze_roundtrip_seconds_bucket",
		"liveforge_voiceai_turn_seconds_bucket",
	} {
		if !strings.Contains(combined, metric) {
			t.Errorf("alert rules do not reference %q", metric)
		}
	}
}

func TestGrafanaReadmeReferencesAssets(t *testing.T) {
	path := filepath.Join("..", "deploy", "grafana", "README.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	text := string(raw)
	for _, want := range []string{
		"liveforge-overview.json",
		"liveforge-alerts.yaml",
		"metrics.stream_detail",
		"metrics.otel_genai",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("README does not mention %q", want)
		}
	}
}

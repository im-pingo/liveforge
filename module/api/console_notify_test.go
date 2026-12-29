package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

func TestConsoleNotificationsMarkupScriptAndDictionary(t *testing.T) {
	htmlText := string(consoleHTML)
	for _, fragment := range []string{
		`id="config-notifications"`,
		`id="config-notify-enabled"`,
		`data-config-path="notify.http.enabled"`,
		`id="config-notify-tbody"`,
		`id="config-notify-empty"`,
		`id="config-notify-form"`,
		`id="config-notify-format"`,
		`<option value="json">Generic JSON</option>`,
		`<option value="slack">Slack</option>`,
		`<option value="feishu">Feishu</option>`,
		`<option value="dingtalk">DingTalk</option>`,
		`<option value="wecom">WeCom</option>`,
		`id="config-notify-events"`,
		`id="config-notify-secret"`,
		`id="config-notify-retry"`,
		`id="config-notify-timeout"`,
		`id="config-notify-test"`,
		`id="config-notify-add"`,
		`id="config-notify-test-result"`,
		`id="config-alarm-rules"`,
		`Saving endpoints writes notify.http.endpoints through the configuration apply workflow.`,
		`<option value="on_moderation"></option>`,
		`format: dingtalk`,
		`secret: ${DINGTALK_BOT_SECRET}`,
	} {
		if !strings.Contains(htmlText, fragment) {
			t.Errorf("console config view is missing %q", fragment)
		}
	}
	script := string(staticFile(t, "console-config.js"))
	for _, fn := range []string{
		"function renderConfigNotifyEndpoints(",
		"function updateNotifyEndpoints(",
		"function addNotifyEndpoint(",
		"function removeNotifyEndpoint(",
		"function testNotifyEndpointForm(",
		"function testNotifyEndpointRow(",
		"function runNotifyTest(",
		"function configNotifyEndpointIsRedacted(",
		"function configNotifyFormatLabel(",
	} {
		if !strings.Contains(script, fn) {
			t.Errorf("console config script is missing %q", fn)
		}
	}
	initScript := string(staticFile(t, "console-init.js"))
	for _, fragment := range []string{`addNotifyEndpoint()`, `testNotifyEndpointForm`} {
		if !strings.Contains(initScript, fragment) {
			t.Errorf("console init script is missing %q", fragment)
		}
	}
	dictionary := consoleLanguageDictionary(t)
	for _, key := range []string{
		"Notifications", "Webhook endpoints", "Add endpoint", "Generic JSON", "All events",
		"Secret", "Retry", "Timeout", "Test", "Testing...", "Test webhook delivered",
		"Test webhook failed", "No webhook endpoints configured", "Webhook sent as",
		"Alarm rules", "Alarm rule", "Template", "Endpoint URL", "Remove", "Event filter",
		"HTTP webhooks enabled", "Slack", "Feishu", "DingTalk", "WeCom",
		"Endpoint URL is required", "Endpoint added to the draft", "Endpoint removed from the draft",
	} {
		if dictionary[key] == "" {
			t.Errorf("zh-CN dictionary is missing key %q", key)
		}
	}
}

func TestConsoleNotificationsRenderAddTestAndRemove(t *testing.T) {
	desired := `server:
  name: demo
# keep comment
notify:
  http:
    enabled: true
    endpoints:
      - url: https://hooks.slack.com/__liveforge_redacted_path__/0123456789abcdef0123456789abcdef
        format: slack
        events:
          - on_publish_stop
        secret: "[REDACTED]"
        retry: 2
        timeout: 5s
`
	desiredJSON, err := json.Marshal(desired)
	if err != nil {
		t.Fatal(err)
	}
	expression := fmt.Sprintf(`(async function() {
		var oldApiFetch = apiFetch;
		var oldToast = showToast;
		managementRole = "admin";
		window.__desired = %s;
		window.__notifyCalls = [];
		window.__notifyResponses = [
			{delivered:true, status:200, latency_ms:12, format:"slack", target:"https://hooks.slack.com"},
			{delivered:false, status:200, latency_ms:5, format:"feishu", target:"https://hooks.example.test", error:"feishu returned code 19021: sign match fail"},
			{delivered:true, status:200, latency_ms:7, format:"feishu", target:"https://hooks.example.test"}
		];
		apiFetch = function(url, options) {
			if (url === "/api/v1/server/config") return Promise.resolve({enabled:true, source:"file", active_hash:"effective-1", document_revision:"revision-1"});
			if (url === "/api/v1/server/config/document") return Promise.resolve({desired_document:__desired, effective_document:__desired, writable:true, document_revision:"revision-1"});
			if (url === "/api/v1/server/config/schema") return Promise.resolve({$id:"config-v1"});
			if (url === "/api/v1/notify/test") {
				__notifyCalls.push(JSON.parse(options.body));
				return Promise.resolve(__notifyResponses[__notifyCalls.length - 1]);
			}
			return Promise.resolve({});
		};
		function rows() { return Array.from(document.querySelectorAll("#config-notify-tbody tr")); }
		function rowData() { return rows().map(function(tr) { return Array.from(tr.children).map(function(td) { return td.textContent; }); }); }
		function waitTick() { return new Promise(function(resolve) { setTimeout(resolve, 25); }); }
		var result = {};
		try {
			await refreshRuntimeConfig();
			switchTab("config");
			stopActiveViewPolling();
			result.initialRows = rowData();
			result.initialCount = document.getElementById("config-notify-count").textContent;
			result.initialEmptyHidden = document.getElementById("config-notify-empty").style.display === "none";
			result.enabledChecked = document.getElementById("config-notify-enabled").checked;
			result.formEnabled = !document.getElementById("config-notify-url").disabled;
			var rowTest = rows()[0].querySelector("button");
			result.rowTestDisabled = rowTest.disabled;
			rowTest.click();
			await waitTick();
			result.indexCall = __notifyCalls[0];
			result.indexStatus = document.getElementById("config-notify-test-result").textContent;
			result.indexStatusClass = document.getElementById("config-notify-test-result").className;
			result.rowTestRestored = rowTest.textContent === "Test" && !rowTest.disabled;

			document.getElementById("config-notify-test").click();
			result.emptyUrlStatus = document.getElementById("config-notify-test-result").textContent;

			document.getElementById("config-notify-url").value = "https://hooks.example.test/notify";
			document.getElementById("config-notify-format").value = "feishu";
			document.getElementById("config-notify-events").value = "on_alarm, on_aigc";
			document.getElementById("config-notify-secret").value = "feishu-secret";
			document.getElementById("config-notify-retry").value = "3";
			document.getElementById("config-notify-timeout").value = "4s";
			document.getElementById("config-notify-test").click();
			await waitTick();
			result.formCall = __notifyCalls[1];
			result.formStatus = document.getElementById("config-notify-test-result").textContent;
			result.formStatusClass = document.getElementById("config-notify-test-result").className;

			document.getElementById("config-notify-add").click();
			await waitTick();
			var doc = LiveForgeYAML.parseDocument(document.getElementById("config-editor").value, {uniqueKeys:true});
			result.editorEndpoints = doc.getIn(["notify","http","endpoints"]).toJSON();
			result.editorText = document.getElementById("config-editor").value;
			result.rowsAfterAdd = rowData();
			result.formCleared = document.getElementById("config-notify-url").value === "" && document.getElementById("config-notify-secret").value === "" && document.getElementById("config-notify-events").value === "";
			var rowButtons = rows().map(function(tr) { return Array.from(tr.querySelectorAll("button")).map(function(b) { return b.disabled; }); });
			result.rowButtonsAfterAdd = rowButtons;
			result.redactedRowTitle = rows()[0].querySelector("button").title;

			var secondRowTest = rows()[1].querySelector("button");
			result.secondRowTestDisabled = secondRowTest.disabled;
			secondRowTest.click();
			await waitTick();
			result.rowRawCall = __notifyCalls[2];
			result.rowRawStatus = document.getElementById("config-notify-test-result").textContent;

			rows()[0].querySelectorAll("button")[1].click();
			await waitTick();
			var afterRemove = LiveForgeYAML.parseDocument(document.getElementById("config-editor").value, {uniqueKeys:true});
			result.endpointsAfterRemove = afterRemove.getIn(["notify","http","endpoints"]).toJSON();
			result.rowsAfterRemove = rows().length;

			var enabled = document.getElementById("config-notify-enabled");
			enabled.checked = false;
			enabled.dispatchEvent(new Event("change"));
			var afterToggle = LiveForgeYAML.parseDocument(document.getElementById("config-editor").value, {uniqueKeys:true});
			result.enabledAfterToggle = afterToggle.getIn(["notify","http","enabled"]);
			result.commentPreserved = document.getElementById("config-editor").value.indexOf("# keep comment") >= 0;

			document.getElementById("config-notify-url").value = "https://hooks.example.test/bad";
			document.getElementById("config-notify-timeout").value = "soon";
			document.getElementById("config-notify-add").click();
			var afterBadAdd = LiveForgeYAML.parseDocument(document.getElementById("config-editor").value, {uniqueKeys:true});
			result.badAddCount = afterBadAdd.getIn(["notify","http","endpoints"]).toJSON().length;
			result.badAddToast = document.getElementById("toast").textContent;
		} finally {
			apiFetch = oldApiFetch;
			showToast = oldToast;
		}
		return result;
	})()`, desiredJSON)
	var result struct {
		InitialRows          [][]string `json:"initialRows"`
		InitialCount         string     `json:"initialCount"`
		InitialEmptyHidden   bool       `json:"initialEmptyHidden"`
		EnabledChecked       bool       `json:"enabledChecked"`
		FormEnabled          bool       `json:"formEnabled"`
		RowTestDisabled      bool       `json:"rowTestDisabled"`
		IndexCall            map[string]any `json:"indexCall"`
		IndexStatus          string     `json:"indexStatus"`
		IndexStatusClass     string     `json:"indexStatusClass"`
		RowTestRestored      bool       `json:"rowTestRestored"`
		EmptyURLStatus       string     `json:"emptyUrlStatus"`
		FormCall             map[string]any `json:"formCall"`
		FormStatus           string     `json:"formStatus"`
		FormStatusClass      string     `json:"formStatusClass"`
		EditorEndpoints      []map[string]any `json:"editorEndpoints"`
		EditorText           string     `json:"editorText"`
		RowsAfterAdd         [][]string `json:"rowsAfterAdd"`
		FormCleared          bool       `json:"formCleared"`
		RowButtonsAfterAdd   [][]bool   `json:"rowButtonsAfterAdd"`
		RedactedRowTitle     string     `json:"redactedRowTitle"`
		SecondRowTestDisabled bool      `json:"secondRowTestDisabled"`
		RowRawCall           map[string]any `json:"rowRawCall"`
		RowRawStatus         string     `json:"rowRawStatus"`
		EndpointsAfterRemove []map[string]any `json:"endpointsAfterRemove"`
		RowsAfterRemove      int        `json:"rowsAfterRemove"`
		EnabledAfterToggle   *bool      `json:"enabledAfterToggle"`
		CommentPreserved     bool       `json:"commentPreserved"`
		BadAddCount          int        `json:"badAddCount"`
		BadAddToast          string     `json:"badAddToast"`
	}
	withConsoleBrowserRole(t, "admin", func(ctx context.Context) {
		if err := chromedp.Run(ctx, consoleAwait(expression, &result)); err != nil {
			t.Fatal(err)
		}
	})

	if len(result.InitialRows) != 1 {
		t.Fatalf("initial rows = %#v", result.InitialRows)
	}
	row := result.InitialRows[0]
	if len(row) != 6 || row[0] != "https://hooks.slack.com/__liveforge_redacted_path__/0123456789abcdef0123456789abcdef" || row[1] != "Slack" || row[2] != "on_publish_stop" || row[3] != "2" || row[4] != "5s" {
		t.Fatalf("initial row = %#v", row)
	}
	if result.InitialCount != "1" || !result.InitialEmptyHidden || !result.EnabledChecked || !result.FormEnabled {
		t.Fatalf("initial notify state unexpected: count=%q emptyHidden=%v enabled=%v formEnabled=%v", result.InitialCount, result.InitialEmptyHidden, result.EnabledChecked, result.FormEnabled)
	}
	if result.RowTestDisabled {
		t.Fatal("configured endpoint test button is disabled on a clean draft")
	}
	if len(result.IndexCall) != 1 || result.IndexCall["index"] != float64(0) {
		t.Fatalf("row test request = %#v, want index 0", result.IndexCall)
	}
	if !strings.Contains(result.IndexStatus, "Test webhook delivered") || !strings.Contains(result.IndexStatus, "Slack") || !strings.Contains(result.IndexStatus, "HTTP 200") || !strings.Contains(result.IndexStatus, "12 ms") {
		t.Fatalf("row test status = %q", result.IndexStatus)
	}
	if !strings.Contains(result.IndexStatusClass, "health-good") || !result.RowTestRestored {
		t.Fatalf("row test status class = %q restored = %v", result.IndexStatusClass, result.RowTestRestored)
	}
	if !strings.Contains(result.EmptyURLStatus, "Endpoint URL is required") {
		t.Fatalf("empty url status = %q", result.EmptyURLStatus)
	}
	if result.FormCall["url"] != "https://hooks.example.test/notify" || result.FormCall["format"] != "feishu" || result.FormCall["secret"] != "feishu-secret" || result.FormCall["timeout"] != "4s" {
		t.Fatalf("form test request = %#v", result.FormCall)
	}
	if _, ok := result.FormCall["retry"]; ok {
		t.Fatalf("form test request should not include retry: %#v", result.FormCall)
	}
	if !strings.Contains(result.FormStatus, "Test webhook failed") || !strings.Contains(result.FormStatus, "19021") || !strings.Contains(result.FormStatusClass, "health-bad") {
		t.Fatalf("form test status = %q class = %q", result.FormStatus, result.FormStatusClass)
	}
	if len(result.EditorEndpoints) != 2 {
		t.Fatalf("editor endpoints = %#v", result.EditorEndpoints)
	}
	added := result.EditorEndpoints[1]
	if added["url"] != "https://hooks.example.test/notify" || added["format"] != "feishu" || added["secret"] != "feishu-secret" || added["retry"] != float64(3) || added["timeout"] != "4s" {
		t.Fatalf("added endpoint = %#v", added)
	}
	events, _ := added["events"].([]any)
	if len(events) != 2 || events[0] != "on_alarm" || events[1] != "on_aigc" {
		t.Fatalf("added events = %#v", added["events"])
	}
	if !strings.Contains(result.EditorText, "# keep comment") || len(result.RowsAfterAdd) != 2 || !result.FormCleared {
		t.Fatalf("draft update failed: comment=%v rows=%d cleared=%v", strings.Contains(result.EditorText, "# keep comment"), len(result.RowsAfterAdd), result.FormCleared)
	}
	if len(result.RowButtonsAfterAdd) != 2 || !result.RowButtonsAfterAdd[0][0] || result.RowButtonsAfterAdd[0][1] || result.RowButtonsAfterAdd[1][0] || result.RowButtonsAfterAdd[1][1] {
		t.Fatalf("row button disabled states after add = %#v", result.RowButtonsAfterAdd)
	}
	if result.RedactedRowTitle != "Apply changes before testing configured endpoints" {
		t.Fatalf("redacted row test title = %q", result.RedactedRowTitle)
	}
	if result.SecondRowTestDisabled {
		t.Fatal("newly added endpoint test button is disabled")
	}
	if result.RowRawCall["url"] != "https://hooks.example.test/notify" || result.RowRawCall["format"] != "feishu" || result.RowRawCall["secret"] != "feishu-secret" || result.RowRawCall["timeout"] != "4s" {
		t.Fatalf("new row test request = %#v", result.RowRawCall)
	}
	if !strings.Contains(result.RowRawStatus, "Test webhook delivered") || !strings.Contains(result.RowRawStatus, "Feishu") {
		t.Fatalf("new row test status = %q", result.RowRawStatus)
	}
	if len(result.EndpointsAfterRemove) != 1 || result.EndpointsAfterRemove[0]["url"] != "https://hooks.example.test/notify" || result.RowsAfterRemove != 1 {
		t.Fatalf("remove failed: %#v rows=%d", result.EndpointsAfterRemove, result.RowsAfterRemove)
	}
	if result.EnabledAfterToggle == nil || *result.EnabledAfterToggle || !result.CommentPreserved {
		t.Fatalf("enabled toggle failed: %v comment=%v", result.EnabledAfterToggle, result.CommentPreserved)
	}
	if result.BadAddCount != 1 || !strings.Contains(result.BadAddToast, "Timeout must be a duration") {
		t.Fatalf("invalid timeout add: count=%d toast=%q", result.BadAddCount, result.BadAddToast)
	}
}

func TestConsoleNotificationsViewerControlsDisabled(t *testing.T) {
	desired := `notify:
  http:
    endpoints:
      - url: https://hooks.slack.com/__liveforge_redacted_path__/0123456789abcdef0123456789abcdef
        format: slack
`
	desiredJSON, err := json.Marshal(desired)
	if err != nil {
		t.Fatal(err)
	}
	expression := fmt.Sprintf(`(async function() {
		var oldApiFetch = apiFetch;
		window.__desired = %s;
		apiFetch = function(url) {
			if (url === "/api/v1/server/config") return Promise.resolve({enabled:true, source:"file", active_hash:"effective-1", document_revision:"revision-1"});
			if (url === "/api/v1/server/config/document") return Promise.resolve({desired_document:__desired, effective_document:__desired, writable:true, document_revision:"revision-1"});
			if (url === "/api/v1/server/config/schema") return Promise.resolve({$id:"config-v1"});
			return Promise.resolve({});
		};
		try {
			await refreshRuntimeConfig();
			switchTab("config");
			stopActiveViewPolling();
			var rowButtons = Array.from(document.querySelectorAll("#config-notify-tbody tr button")).map(function(b) { return b.disabled; });
			return {
				role: managementRole,
				rowButtons: rowButtons,
				formDisabled: document.getElementById("config-notify-url").disabled && document.getElementById("config-notify-format").disabled && document.getElementById("config-notify-secret").disabled,
				testDisabled: document.getElementById("config-notify-test").disabled,
				addDisabled: document.getElementById("config-notify-add").disabled,
				enabledDisabled: document.getElementById("config-notify-enabled").disabled,
				rows: document.querySelectorAll("#config-notify-tbody tr").length
			};
		} finally {
			apiFetch = oldApiFetch;
		}
	})()`, desiredJSON)
	var result struct {
		Role           string `json:"role"`
		RowButtons     []bool `json:"rowButtons"`
		FormDisabled   bool   `json:"formDisabled"`
		TestDisabled   bool   `json:"testDisabled"`
		AddDisabled    bool   `json:"addDisabled"`
		EnabledDisabled bool  `json:"enabledDisabled"`
		Rows           int    `json:"rows"`
	}
	withConsoleBrowserRole(t, "viewer", func(ctx context.Context) {
		if err := chromedp.Run(ctx, consoleAwait(expression, &result)); err != nil {
			t.Fatal(err)
		}
	})
	if result.Role != "viewer" || result.Rows != 1 {
		t.Fatalf("viewer probe = %#v", result)
	}
	if len(result.RowButtons) != 2 || !result.RowButtons[0] || !result.RowButtons[1] {
		t.Fatalf("viewer row buttons = %#v", result.RowButtons)
	}
	if !result.FormDisabled || !result.TestDisabled || !result.AddDisabled || !result.EnabledDisabled {
		t.Fatalf("viewer controls not disabled: %#v", result)
	}
}

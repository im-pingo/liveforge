package notify

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

const testWebhookAPIPattern = "POST /api/v1/notify/test"

func newNotifyTestHandler(t *testing.T, cfg *config.Config) http.Handler {
	t.Helper()
	if cfg == nil {
		cfg = config.Defaults()
	}
	server := core.NewServer(cfg)
	m := NewModule()
	if err := m.Init(server); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	handler, ok := server.APIHandlers()[testWebhookAPIPattern]
	if !ok {
		t.Fatalf("notify module did not register %q", testWebhookAPIPattern)
	}
	return handler
}

func postWebhookTest(t *testing.T, handler http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/notify/test", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func decodeWebhookTestResult(t *testing.T, rec *httptest.ResponseRecorder) WebhookTestResult {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var result WebhookTestResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode result: %v (%s)", err, rec.Body.String())
	}
	return result
}

func TestWebhookTestHandlerRequiresConfigReloadPermission(t *testing.T) {
	handler := newNotifyTestHandler(t, nil)
	permissioned, ok := handler.(core.APIPermissionHandler)
	if !ok {
		t.Fatalf("handler %T does not declare an API permission", handler)
	}
	if got := permissioned.APIPermission(); got != "config:reload" {
		t.Fatalf("permission = %q, want config:reload", got)
	}
}

func TestWebhookTestHandlerURLModeWithFormatAndSecret(t *testing.T) {
	var mu struct {
		body []byte
		url  *url.URL
		sig  string
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.body = body
		mu.url = r.URL
		mu.sig = r.Header.Get("X-Signature")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer ts.Close()

	handler := newNotifyTestHandler(t, nil)
	payload := fmt.Sprintf(`{"url":%q,"format":"dingtalk","secret":"ding-secret","timeout":"3s"}`, ts.URL+"/robot/send?access_token=tok")
	rec := postWebhookTest(t, handler, payload)
	result := decodeWebhookTestResult(t, rec)
	if !result.Delivered || result.Status != http.StatusOK || result.Format != "dingtalk" || result.Target != ts.URL {
		t.Fatalf("result = %#v", result)
	}
	if result.LatencyMS < 0 {
		t.Fatalf("latency = %d", result.LatencyMS)
	}
	if mu.url == nil || mu.url.Query().Get("access_token") != "tok" {
		t.Fatalf("query token lost: %v", mu.url)
	}
	query := mu.url.Query()
	if query.Get("timestamp") == "" || query.Get("sign") == "" {
		t.Fatalf("dingtalk signature params missing: %v", query)
	}
	wantSign := testHMACSHA256Base64("ding-secret", query.Get("timestamp")+"\nding-secret")
	if query.Get("sign") != wantSign {
		t.Fatalf("dingtalk sign = %q, want %q", query.Get("sign"), wantSign)
	}
	body := decodeWebhookBody(t, mu.body)
	if body["msgtype"] != "text" {
		t.Fatalf("body = %s", mu.body)
	}
	if mu.sig != computeHMAC(mu.body, "ding-secret") {
		t.Fatalf("X-Signature = %q, want HMAC of body", mu.sig)
	}
}

func TestWebhookTestHandlerURLModeDefaultsToJSON(t *testing.T) {
	var body []byte
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	handler := newNotifyTestHandler(t, nil)
	rec := postWebhookTest(t, handler, fmt.Sprintf(`{"url":%q}`, ts.URL))
	result := decodeWebhookTestResult(t, rec)
	if !result.Delivered || result.Format != "json" || result.Target != ts.URL {
		t.Fatalf("result = %#v", result)
	}
	var payload NotifyPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	if payload.Event != "test" || payload.StreamKey != "live/test" || payload.Protocol != "rtmp" {
		t.Fatalf("payload = %#v", payload)
	}
}

func TestWebhookTestHandlerIndexModeUsesActiveEndpoint(t *testing.T) {
	var body []byte
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	cfg := config.Defaults()
	cfg.Notify.HTTP.Enabled = true
	cfg.Notify.HTTP.Endpoints = []config.NotifyEndpointConfig{
		{URL: ts.URL, Format: "slack", Secret: "stored-secret"},
	}
	handler := newNotifyTestHandler(t, cfg)
	rec := postWebhookTest(t, handler, `{"index":0}`)
	result := decodeWebhookTestResult(t, rec)
	if !result.Delivered || result.Format != "slack" || result.Target != ts.URL {
		t.Fatalf("result = %#v", result)
	}
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fmt.Sprint(decoded["text"]), "[LiveForge] test") {
		t.Fatalf("slack body = %s", body)
	}
}

func TestWebhookTestHandlerIndexErrors(t *testing.T) {
	cfg := config.Defaults()
	cfg.Notify.HTTP.Endpoints = []config.NotifyEndpointConfig{{URL: "http://127.0.0.1:1/hook"}}
	handler := newNotifyTestHandler(t, cfg)

	rec := postWebhookTest(t, handler, `{"index":4}`)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "webhook endpoint not found") {
		t.Fatalf("out of range: status = %d, body = %s", rec.Code, rec.Body.String())
	}
	rec = postWebhookTest(t, handler, `{"index":-1}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "index") {
		t.Fatalf("negative index: status = %d, body = %s", rec.Code, rec.Body.String())
	}
	rec = postWebhookTest(t, handler, `{"index":0,"url":"https://example.test/hook"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("mixed index and url: status = %d, body = %s", rec.Code, rec.Body.String())
	}
	rec = postWebhookTest(t, handler, `{"index":0,"format":"slack"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("mixed index and format: status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestWebhookTestHandlerRejectsInvalidRequests(t *testing.T) {
	handler := newNotifyTestHandler(t, nil)
	tests := []struct {
		name string
		body string
		want string
	}{
		{"empty body", ``, "invalid request body"},
		{"missing url and index", `{}`, "url"},
		{"unknown field", `{"url":"https://example.test/hook","extra":true}`, "unknown field"},
		{"trailing data", `{"url":"https://example.test/hook"}{"url":"https://example.test/hook"}`, "trailing"},
		{"bad scheme", `{"url":"ftp://example.test/hook"}`, "http or https"},
		{"missing host", `{"url":"https:///hook"}`, "http or https"},
		{"unknown format", `{"url":"https://example.test/hook","format":"email"}`, "format"},
		{"bad timeout", `{"url":"https://example.test/hook","timeout":"soon"}`, "timeout"},
		{"zero timeout", `{"url":"https://example.test/hook","timeout":"0s"}`, "timeout"},
		{"excessive timeout", `{"url":"https://example.test/hook","timeout":"45s"}`, "timeout"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := postWebhookTest(t, handler, tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			var payload map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatalf("decode error response: %v", err)
			}
			if !strings.Contains(payload["error"], tc.want) {
				t.Fatalf("error = %q, want it to contain %q", payload["error"], tc.want)
			}
			if rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
			}
		})
	}
}

func TestWebhookTestHandlerReportsDeliveryFailuresAsResults(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer ts.Close()
	handler := newNotifyTestHandler(t, nil)
	rec := postWebhookTest(t, handler, fmt.Sprintf(`{"url":%q}`, ts.URL))
	result := decodeWebhookTestResult(t, rec)
	if result.Delivered || result.Status != http.StatusInternalServerError || !strings.Contains(result.Error, "500") {
		t.Fatalf("result = %#v", result)
	}
}

func TestWebhookTestHandlerPlatformErrorIsReported(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":19021,"msg":"sign match fail"}`))
	}))
	defer ts.Close()
	handler := newNotifyTestHandler(t, nil)
	rec := postWebhookTest(t, handler, fmt.Sprintf(`{"url":%q,"format":"feishu"}`, ts.URL))
	result := decodeWebhookTestResult(t, rec)
	if result.Delivered || result.Status != http.StatusOK || !strings.Contains(result.Error, "19021") {
		t.Fatalf("result = %#v", result)
	}
}

func TestWebhookTestHandlerHonorsTimeout(t *testing.T) {
	release := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-time.After(2 * time.Second):
		}
	}))
	defer func() {
		close(release)
		ts.Close()
	}()
	handler := newNotifyTestHandler(t, nil)
	start := time.Now()
	rec := postWebhookTest(t, handler, fmt.Sprintf(`{"url":%q,"timeout":"50ms"}`, ts.URL))
	result := decodeWebhookTestResult(t, rec)
	if result.Delivered || !strings.Contains(result.Error, "timed out") {
		t.Fatalf("result = %#v", result)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("test request took %s, timeout was not applied", time.Since(start))
	}
}

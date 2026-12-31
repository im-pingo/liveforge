package notify

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
)

func testHMACSHA256Base64(key, data string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(data))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func TestNormalizeWebhookFormat(t *testing.T) {
	valid := map[string]string{
		"":         "json",
		"json":     "json",
		"JSON":     "json",
		" slack ":  "slack",
		"Feishu":   "feishu",
		"dingtalk": "dingtalk",
		"wecom":    "wecom",
	}
	for input, want := range valid {
		got, ok := NormalizeWebhookFormat(input)
		if !ok || got != want {
			t.Errorf("NormalizeWebhookFormat(%q) = %q, %v; want %q, true", input, got, ok, want)
		}
	}
	for _, input := range []string{"email", "teams", "smtp"} {
		if got, ok := NormalizeWebhookFormat(input); ok {
			t.Errorf("NormalizeWebhookFormat(%q) = %q, true; want false", input, got)
		}
	}
}

func TestWebhookMessageIncludesContext(t *testing.T) {
	p := &NotifyPayload{
		Event:      "on_publish",
		StreamKey:  "live/demo",
		Protocol:   "rtmp",
		RemoteAddr: "1.2.3.4:1234",
	}
	want := "[LiveForge] on_publish stream=live/demo protocol=rtmp remote=1.2.3.4:1234"
	if got := WebhookMessage(p); got != want {
		t.Fatalf("WebhookMessage = %q, want %q", got, want)
	}
	minimal := WebhookMessage(&NotifyPayload{Event: "on_stream_alive"})
	if minimal != "[LiveForge] on_stream_alive" {
		t.Fatalf("WebhookMessage minimal = %q", minimal)
	}
}

func decodeWebhookBody(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("body is not JSON: %v (%s)", err, body)
	}
	return out
}

func TestBuildWebhookRequestFormats(t *testing.T) {
	now := time.Unix(1700000000, 0)
	p := &NotifyPayload{
		Event:      "on_publish",
		StreamKey:  "live/demo",
		Protocol:   "rtmp",
		RemoteAddr: "1.2.3.4:1234",
		Timestamp:  now.Unix(),
	}
	message := WebhookMessage(p)

	t.Run("json default keeps registry payload", func(t *testing.T) {
		req, err := buildWebhookRequest(config.NotifyEndpointConfig{URL: "https://example.test/hook"}, p, now)
		if err != nil {
			t.Fatal(err)
		}
		if req.URL != "https://example.test/hook" {
			t.Fatalf("URL = %q", req.URL)
		}
		var decoded NotifyPayload
		if err := json.Unmarshal(req.Body, &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded.Event != p.Event || decoded.StreamKey != p.StreamKey || decoded.Protocol != p.Protocol || decoded.RemoteAddr != p.RemoteAddr || decoded.Timestamp != p.Timestamp {
			t.Fatalf("payload = %#v, want %#v", decoded, *p)
		}
	})

	t.Run("slack text message", func(t *testing.T) {
		req, err := buildWebhookRequest(config.NotifyEndpointConfig{URL: "https://hooks.slack.com/services/T/B/X", Format: "slack", Secret: "ignored-for-url"}, p, now) // #nosec G101 -- synthetic Slack webhook URL without real credentials.
		if err != nil {
			t.Fatal(err)
		}
		if req.URL != "https://hooks.slack.com/services/T/B/X" {
			t.Fatalf("URL = %q", req.URL)
		}
		body := decodeWebhookBody(t, req.Body)
		if body["text"] != message {
			t.Fatalf("text = %v, want %q", body["text"], message)
		}
		if len(body) != 1 {
			t.Fatalf("slack body has unexpected fields: %v", body)
		}
	})

	t.Run("feishu text message without secret", func(t *testing.T) {
		req, err := buildWebhookRequest(config.NotifyEndpointConfig{URL: "https://open.feishu.cn/open-apis/bot/v2/hook/abc", Format: "feishu"}, p, now)
		if err != nil {
			t.Fatal(err)
		}
		body := decodeWebhookBody(t, req.Body)
		if body["msg_type"] != "text" {
			t.Fatalf("msg_type = %v", body["msg_type"])
		}
		content, _ := body["content"].(map[string]any)
		if content["text"] != message {
			t.Fatalf("content = %v", body["content"])
		}
		if _, ok := body["sign"]; ok {
			t.Fatalf("sign present without secret: %v", body)
		}
	})

	t.Run("feishu signed message", func(t *testing.T) {
		secret := "feishu-secret"
		req, err := buildWebhookRequest(config.NotifyEndpointConfig{URL: "https://open.feishu.cn/open-apis/bot/v2/hook/abc", Format: "feishu", Secret: secret}, p, now)
		if err != nil {
			t.Fatal(err)
		}
		body := decodeWebhookBody(t, req.Body)
		if body["timestamp"] != "1700000000" {
			t.Fatalf("timestamp = %v", body["timestamp"])
		}
		want := testHMACSHA256Base64("1700000000\n"+secret, "")
		if body["sign"] != want {
			t.Fatalf("sign = %v, want %q", body["sign"], want)
		}
	})

	t.Run("dingtalk signed message appends query signature", func(t *testing.T) {
		secret := "ding-secret"
		req, err := buildWebhookRequest(config.NotifyEndpointConfig{URL: "https://oapi.dingtalk.com/robot/send?access_token=abc", Format: "dingtalk", Secret: secret}, p, now)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := url.Parse(req.URL)
		if err != nil {
			t.Fatal(err)
		}
		query := parsed.Query()
		if query.Get("access_token") != "abc" {
			t.Fatalf("access_token lost: %s", req.URL)
		}
		if query.Get("timestamp") != "1700000000000" {
			t.Fatalf("timestamp = %q", query.Get("timestamp"))
		}
		want := testHMACSHA256Base64(secret, "1700000000000\n"+secret)
		if query.Get("sign") != want {
			t.Fatalf("sign = %q, want %q", query.Get("sign"), want)
		}
		body := decodeWebhookBody(t, req.Body)
		if body["msgtype"] != "text" {
			t.Fatalf("msgtype = %v", body["msgtype"])
		}
		text, _ := body["text"].(map[string]any)
		if text["content"] != message {
			t.Fatalf("text = %v", body["text"])
		}
	})

	t.Run("dingtalk without secret keeps url", func(t *testing.T) {
		raw := "https://oapi.dingtalk.com/robot/send?access_token=abc"
		req, err := buildWebhookRequest(config.NotifyEndpointConfig{URL: raw, Format: "dingtalk"}, p, now)
		if err != nil {
			t.Fatal(err)
		}
		if req.URL != raw {
			t.Fatalf("URL = %q, want %q", req.URL, raw)
		}
	})

	t.Run("wecom text message", func(t *testing.T) {
		raw := "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=abc"
		req, err := buildWebhookRequest(config.NotifyEndpointConfig{URL: raw, Format: "wecom", Secret: "store-secret"}, p, now)
		if err != nil {
			t.Fatal(err)
		}
		if req.URL != raw {
			t.Fatalf("URL = %q", req.URL)
		}
		body := decodeWebhookBody(t, req.Body)
		if body["msgtype"] != "text" {
			t.Fatalf("msgtype = %v", body["msgtype"])
		}
		text, _ := body["text"].(map[string]any)
		if text["content"] != message {
			t.Fatalf("text = %v", body["text"])
		}
	})

	t.Run("unknown format is rejected", func(t *testing.T) {
		if _, err := buildWebhookRequest(config.NotifyEndpointConfig{URL: "https://example.test/hook", Format: "email"}, p, now); err == nil {
			t.Fatal("expected error for unknown format")
		}
	})
}

func TestPlatformWebhookError(t *testing.T) {
	tests := []struct {
		name   string
		format string
		body   string
		want   string
	}{
		{"feishu ok", "feishu", `{"code":0,"msg":"success"}`, ""},
		{"feishu failure", "feishu", `{"code":19021,"msg":"sign match fail"}`, "19021"},
		{"dingtalk ok", "dingtalk", `{"errcode":0,"errmsg":"ok"}`, ""},
		{"dingtalk failure", "dingtalk", `{"errcode":310000,"errmsg":"sign not match"}`, "310000"},
		{"wecom failure", "wecom", `{"errcode":93000,"errmsg":"invalid webhook url"}`, "93000"},
		{"json ignored", "json", `{"code":500,"msg":"application error"}`, ""},
		{"plain text ignored", "slack", `ok`, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := platformWebhookError(tc.format, []byte(tc.body))
			if tc.want == "" && got != "" {
				t.Fatalf("platformWebhookError = %q, want empty", got)
			}
			if tc.want != "" && !strings.Contains(got, tc.want) {
				t.Fatalf("platformWebhookError = %q, want it to contain %q", got, tc.want)
			}
		})
	}
}

func TestHTTPSenderUsesFormatTemplateAndSignsBody(t *testing.T) {
	var mu sync.Mutex
	var gotBody []byte
	var gotQuery url.Values
	var gotSig string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotBody = body
		gotQuery = r.URL.Query()
		gotSig = r.Header.Get("X-Signature")
		mu.Unlock()
		_, _ = w.Write([]byte(`{"code":0,"msg":"success"}`))
	}))
	defer ts.Close()

	secret := "format-secret"
	ep := config.NotifyEndpointConfig{URL: ts.URL + "/hook?access_token=tok", Format: "feishu", Secret: secret}
	p := &NotifyPayload{Event: "on_publish", StreamKey: "live/format", Timestamp: 1700000000}
	NewHTTPSender(nil).deliverToEndpoint(&http.Client{Timeout: 2 * time.Second}, ep, p, 1)

	mu.Lock()
	defer mu.Unlock()
	if len(gotBody) == 0 {
		t.Fatal("expected delivery body")
	}
	if gotSig != computeHMAC(gotBody, secret) {
		t.Fatalf("X-Signature = %q, want HMAC of body", gotSig)
	}
	body := decodeWebhookBody(t, gotBody)
	if body["msg_type"] != "text" {
		t.Fatalf("body is not a feishu template: %s", gotBody)
	}
	if gotQuery.Get("access_token") != "tok" {
		t.Fatalf("query token missing: %v", gotQuery)
	}
}

func TestSendTestWebhookReportsSuccessAndFormat(t *testing.T) {
	var gotBody []byte
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer ts.Close()

	result := SendTestWebhook(t.Context(), config.NotifyEndpointConfig{URL: ts.URL + "/robot/send?access_token=secret-token", Format: "wecom"})
	if !result.Delivered {
		t.Fatalf("result = %#v, want delivered", result)
	}
	if result.Status != http.StatusOK || result.Format != "wecom" || result.Target != ts.URL {
		t.Fatalf("result = %#v", result)
	}
	if result.Error != "" {
		t.Fatalf("unexpected error %q", result.Error)
	}
	body := decodeWebhookBody(t, gotBody)
	if body["msgtype"] != "text" {
		t.Fatalf("body = %s", gotBody)
	}
}

func TestSendTestWebhookReportsPlatformError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":19021,"msg":"sign match fail"}`))
	}))
	defer ts.Close()

	result := SendTestWebhook(t.Context(), config.NotifyEndpointConfig{URL: ts.URL, Format: "feishu"})
	if result.Delivered {
		t.Fatalf("result = %#v, want failure", result)
	}
	if result.Status != http.StatusOK || !strings.Contains(result.Error, "19021") {
		t.Fatalf("result = %#v", result)
	}
}

func TestSendTestWebhookReportsHTTPStatus(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer ts.Close()

	result := SendTestWebhook(t.Context(), config.NotifyEndpointConfig{URL: ts.URL})
	if result.Delivered || result.Status != http.StatusBadGateway || !strings.Contains(result.Error, "502") {
		t.Fatalf("result = %#v", result)
	}
}

func TestSendTestWebhookRedactsQueryOnTransportFailure(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	raw := ts.URL + "/hook?token=query-secret-value"
	ts.Close()

	result := SendTestWebhook(t.Context(), config.NotifyEndpointConfig{URL: raw})
	if result.Delivered {
		t.Fatalf("result = %#v, want failure", result)
	}
	if result.Target != ts.URL {
		t.Fatalf("target = %q, want %q", result.Target, ts.URL)
	}
	if result.Error == "" {
		t.Fatal("expected an error message")
	}
	if strings.Contains(result.Error, "query-secret-value") || strings.Contains(result.Error, "/hook") {
		t.Fatalf("error leaked endpoint URL: %q", result.Error)
	}
}

func TestSendTestWebhookReportsTimeout(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	result := SendTestWebhook(t.Context(), config.NotifyEndpointConfig{URL: ts.URL, Timeout: 50 * time.Millisecond})
	if result.Delivered {
		t.Fatalf("result = %#v, want timeout failure", result)
	}
	if !strings.Contains(result.Error, "timed out") {
		t.Fatalf("error = %q, want timeout message", result.Error)
	}
}

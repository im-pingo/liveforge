package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/config"
)

// Webhook payload format names. They match notify.http.endpoints[].format in
// the configuration schema.
const (
	WebhookFormatJSON     = "json"
	WebhookFormatSlack    = "slack"
	WebhookFormatFeishu   = "feishu"
	WebhookFormatDingTalk = "dingtalk"
	WebhookFormatWeCom    = "wecom"
)

const (
	defaultWebhookTimeout       = 5 * time.Second
	maxWebhookResponseBytes     = 4096
	maxWebhookErrorMessageRunes = 200
)

// MaxWebhookTestTimeout caps the timeout accepted by manual webhook tests.
const MaxWebhookTestTimeout = 30 * time.Second

var (
	errUnsupportedWebhookFormat = errors.New("unsupported webhook format")
	errInvalidWebhookURL        = errors.New("invalid endpoint URL")
)

// NormalizeWebhookFormat returns the canonical webhook format name. An empty
// format selects the generic JSON payload. The second result is false for
// unknown formats.
func NormalizeWebhookFormat(format string) (string, bool) {
	return config.NormalizeNotifyEndpointFormat(format)
}

// WebhookMessage formats the human-readable text delivered to chat platforms.
func WebhookMessage(p *NotifyPayload) string {
	var b strings.Builder
	b.WriteString("[LiveForge] ")
	b.WriteString(p.Event)
	if p.StreamKey != "" {
		fmt.Fprintf(&b, " stream=%s", p.StreamKey)
	}
	if p.Protocol != "" {
		fmt.Fprintf(&b, " protocol=%s", p.Protocol)
	}
	if p.RemoteAddr != "" {
		fmt.Fprintf(&b, " remote=%s", p.RemoteAddr)
	}
	return b.String()
}

type webhookRequest struct {
	URL  string
	Body []byte
}

// buildWebhookRequest renders the payload for the endpoint's configured format
// and applies native platform signing where the platform requires it.
func buildWebhookRequest(ep config.NotifyEndpointConfig, p *NotifyPayload, now time.Time) (webhookRequest, error) {
	format, ok := NormalizeWebhookFormat(ep.Format)
	if !ok {
		return webhookRequest{}, fmt.Errorf("%w %q", errUnsupportedWebhookFormat, ep.Format)
	}
	if format == WebhookFormatJSON {
		body, err := json.Marshal(p)
		if err != nil {
			return webhookRequest{}, err
		}
		return webhookRequest{URL: ep.URL, Body: body}, nil
	}
	message := WebhookMessage(p)
	switch format {
	case WebhookFormatSlack:
		return marshalWebhookRequest(ep.URL, map[string]string{"text": message})
	case WebhookFormatFeishu:
		payload := map[string]any{
			"msg_type": "text",
			"content":  map[string]string{"text": message},
		}
		if ep.Secret != "" {
			timestamp := strconv.FormatInt(now.Unix(), 10)
			payload["timestamp"] = timestamp
			payload["sign"] = feishuWebhookSignature(timestamp, ep.Secret)
		}
		return marshalWebhookRequest(ep.URL, payload)
	case WebhookFormatDingTalk:
		target := ep.URL
		if ep.Secret != "" {
			signed, err := signDingTalkURL(target, ep.Secret, now)
			if err != nil {
				return webhookRequest{}, err
			}
			target = signed
		}
		return marshalWebhookRequest(target, map[string]any{
			"msgtype": "text",
			"text":    map[string]string{"content": message},
		})
	case WebhookFormatWeCom:
		return marshalWebhookRequest(ep.URL, map[string]any{
			"msgtype": "text",
			"text":    map[string]string{"content": message},
		})
	default:
		return webhookRequest{}, fmt.Errorf("%w %q", errUnsupportedWebhookFormat, ep.Format)
	}
}

func marshalWebhookRequest(target string, payload any) (webhookRequest, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return webhookRequest{}, err
	}
	return webhookRequest{URL: target, Body: body}, nil
}

// feishuWebhookSignature implements the Feishu custom bot signing rule: the
// HMAC-SHA256 key is "<timestamp>\n<secret>" and the signed data is empty.
func feishuWebhookSignature(timestamp, secret string) string {
	mac := hmac.New(sha256.New, []byte(timestamp+"\n"+secret))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// dingTalkWebhookSignature implements the DingTalk robot signing rule: the
// HMAC-SHA256 key is the secret and the signed data is "<timestamp>\n<secret>".
func dingTalkWebhookSignature(timestamp, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp + "\n" + secret))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func signDingTalkURL(rawURL, secret string, now time.Time) (string, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "", errInvalidWebhookURL
	}
	timestamp := strconv.FormatInt(now.UnixMilli(), 10)
	query := parsed.Query()
	query.Set("timestamp", timestamp)
	query.Set("sign", dingTalkWebhookSignature(timestamp, secret))
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

// platformWebhookError extracts application-level failure codes that chat
// platforms return inside HTTP 200 responses. It returns an empty string when
// the response indicates success or when the format has no error envelope.
func platformWebhookError(format string, body []byte) string {
	normalized, ok := NormalizeWebhookFormat(format)
	if !ok || normalized == WebhookFormatJSON || normalized == WebhookFormatSlack {
		return ""
	}
	var envelope struct {
		Code    *int   `json:"code"`
		Msg     string `json:"msg"`
		ErrCode *int   `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return ""
	}
	if normalized == WebhookFormatFeishu {
		if envelope.Code != nil && *envelope.Code != 0 {
			return truncateWebhookError(fmt.Sprintf("feishu returned code %d: %s", *envelope.Code, envelope.Msg))
		}
		return ""
	}
	if envelope.ErrCode != nil && *envelope.ErrCode != 0 {
		return truncateWebhookError(fmt.Sprintf("%s returned errcode %d: %s", normalized, *envelope.ErrCode, envelope.ErrMsg))
	}
	return ""
}

func truncateWebhookError(message string) string {
	message = strings.TrimSpace(message)
	runes := []rune(message)
	if len(runes) <= maxWebhookErrorMessageRunes {
		return message
	}
	return string(runes[:maxWebhookErrorMessageRunes]) + "..."
}

type webhookAttemptResult struct {
	Status        int
	PlatformError string
	Err           error
}

func (r webhookAttemptResult) delivered() bool {
	return r.Err == nil && r.PlatformError == "" && r.Status >= 200 && r.Status < 300
}

// deliverWebhookAttempt posts one payload to an endpoint using its configured
// format template and reports the transport, HTTP, and platform outcome.
func deliverWebhookAttempt(ctx context.Context, client *http.Client, ep config.NotifyEndpointConfig, p *NotifyPayload, now time.Time) webhookAttemptResult {
	spec, err := buildWebhookRequest(ep, p, now)
	if err != nil {
		return webhookAttemptResult{Err: err}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, spec.URL, bytes.NewReader(spec.Body))
	if err != nil {
		return webhookAttemptResult{Err: errInvalidWebhookURL}
	}
	req.Header.Set("Content-Type", "application/json")
	if ep.Secret != "" {
		req.Header.Set("X-Signature", computeHMAC(spec.Body, ep.Secret))
	}
	resp, err := client.Do(req)
	if err != nil {
		return webhookAttemptResult{Err: err}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxWebhookResponseBytes))
	result := webhookAttemptResult{Status: resp.StatusCode}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		result.PlatformError = platformWebhookError(ep.Format, body)
	}
	return result
}

// WebhookTestResult reports the outcome of a manual test delivery.
type WebhookTestResult struct {
	Delivered bool   `json:"delivered"`
	Status    int    `json:"status,omitempty"`
	LatencyMS int64  `json:"latency_ms"`
	Format    string `json:"format"`
	Target    string `json:"target"`
	Error     string `json:"error,omitempty"`
}

// TestWebhookPayload returns the sample event used for test deliveries.
func TestWebhookPayload(now time.Time) *NotifyPayload {
	return &NotifyPayload{
		Event:     "test",
		StreamKey: "live/test",
		Protocol:  "rtmp",
		Timestamp: now.Unix(),
	}
}

// SendTestWebhook performs a single delivery attempt using the endpoint's
// payload template and signing rules. It never retries, honors ctx, caps the
// timeout at MaxWebhookTestTimeout, and never includes endpoint credentials
// in the returned error.
func SendTestWebhook(ctx context.Context, ep config.NotifyEndpointConfig) WebhookTestResult {
	format, ok := NormalizeWebhookFormat(ep.Format)
	result := WebhookTestResult{Format: format, Target: webhookLogTarget(ep.URL)}
	if !ok {
		result.Format = strings.TrimSpace(ep.Format)
		result.Error = fmt.Sprintf("%v %q", errUnsupportedWebhookFormat, ep.Format)
		return result
	}
	timeout := ep.Timeout
	if timeout <= 0 {
		timeout = defaultWebhookTimeout
	}
	if timeout > MaxWebhookTestTimeout {
		timeout = MaxWebhookTestTimeout
	}
	client := &http.Client{Timeout: timeout}
	start := time.Now()
	attempt := deliverWebhookAttempt(ctx, client, ep, TestWebhookPayload(start), start)
	result.LatencyMS = time.Since(start).Milliseconds()
	result.Status = attempt.Status
	switch {
	case attempt.Err != nil:
		result.Error = webhookTransportError(attempt.Err)
	case attempt.PlatformError != "":
		result.Error = attempt.PlatformError
	case attempt.Status < 200 || attempt.Status >= 300:
		result.Error = fmt.Sprintf("endpoint returned HTTP %d", attempt.Status)
	default:
		result.Delivered = true
	}
	return result
}

// webhookTransportError converts transport failures into a short message that
// never includes the endpoint URL or its credentials.
func webhookTransportError(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "request timed out"
	}
	if errors.Is(err, context.Canceled) {
		return "request canceled"
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		if urlErr.Timeout() {
			return "request timed out"
		}
		if urlErr.Err != nil {
			return webhookTransportError(urlErr.Err)
		}
		return truncateWebhookError(strings.TrimSpace(urlErr.Op) + " failed")
	}
	if errors.Is(err, errInvalidWebhookURL) {
		return errInvalidWebhookURL.Error()
	}
	return truncateWebhookError(err.Error())
}

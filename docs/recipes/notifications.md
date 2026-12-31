# Webhook Notifications

The `notify` module turns stream lifecycle and AI events into HTTP webhook
deliveries and WebSocket events. Each HTTP endpoint selects a payload template
(`json`, `slack`, `feishu`, `dingtalk`, or `wecom`), an optional event filter,
and an optional signing secret. The Console Config tab has a Notifications
section for editing endpoints, testing them, and copying alarm rule examples;
`POST /api/v1/notify/test` exposes the same test delivery for scripts.

## Configuration

```yaml
notify:
  http:
    enabled: true
    endpoints:
      - url: https://hooks.slack.com/services/REPLACE/REPLACE/REPLACE
        format: slack
        events: [on_publish_stop, on_stream_destroy]
        retry: 2
        timeout: 5s
      - url: https://open.feishu.cn/open-apis/bot/v2/hook/REPLACE
        format: feishu
        events: [on_alarm, on_alarm_enriched]
        secret: ${FEISHU_BOT_SECRET}
        retry: 2
        timeout: 5s
      - url: https://oapi.dingtalk.com/robot/send?access_token=REPLACE
        format: dingtalk
        events: [on_moderation]
        secret: ${DINGTALK_BOT_SECRET}
        retry: 2
        timeout: 5s
      - url: https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=REPLACE
        format: wecom
        events: [on_analysis, on_aigc]
        retry: 2
        timeout: 5s
```

| Field | Default | Meaning |
| --- | --- | --- |
| `url` | required | Absolute `http` or `https` webhook URL. |
| `format` | `json` | Payload template: `json`, `slack`, `feishu`, `dingtalk`, or `wecom`. |
| `events` | all events | Event name filter; an empty list matches every event. |
| `secret` | empty | Signing secret. Also enables the `X-Signature` header on every format. |
| `retry` | `1` | Delivery attempts; `0` and `1` both mean a single attempt. Retries back off 1s, 2s, 4s, ... capped at 30s. |
| `timeout` | `5s` | Per-attempt HTTP timeout. |

Endpoint changes are hot-reloaded: `POST /api/v1/server/config/apply` (or the
Console Config tab) updates endpoints, filters, secrets, retries, and timeouts
for subsequent deliveries without restarting. Enabling `notify.http` still
requires a restart; the Console stores endpoints through the same config apply
workflow and the test endpoint works even while `notify.http.enabled` is false.

Supported events: `on_publish`, `on_publish_stop`, `on_subscribe`,
`on_subscribe_stop`, `on_stream_create`, `on_stream_destroy`,
`on_publish_alive`, `on_subscribe_alive`, `on_stream_alive`, `on_analysis`,
`on_alarm`, `on_alarm_enriched`, `on_dtmf`, `on_moderation`, `on_aigc`,
`on_highlight`, `on_chat_message`. `on_highlight` fires when an automatic
highlight clip reaches `ready` or `failed`; its extra fields include
`highlight_id`, `trigger`, `state`, `event_type`, `label`, `capture_id`,
`content_path`, and `error`.

`on_chat_message` fires for every accepted viewer chat message (after rate
limits, blocked words, external moderation, and privacy redaction) and carries
the `message_id`, `kind`, `name`, `text`, and `created_at` extra fields. It is a
high-volume opt-in event: HTTP endpoints with an empty `events` filter do not
receive it, and WebSocket subscribers that omit the `events` query parameter do
not receive it either, so subscribe explicitly with `events: [on_chat_message]`
or `?events=on_chat_message`. Bot and system posts made through
`POST /api/v1/chat/streams/{stream_key}` do not emit this event. See
[viewer chat](viewer-chat.md) for a chat bot example that replies to this event
and for the full chat WebSocket contract.

## Payload templates and signing

The generic `json` template sends `NotifyPayload`:

```json
{"event":"on_publish","stream_key":"live/demo","protocol":"rtmp","remote_addr":"203.0.113.10:50000","timestamp":1700000000}
```

The chat templates send a one-line text summary
`[LiveForge] <event> stream=<stream_key> [protocol=<protocol>] [remote=<remote_addr>]`:

| Format | Body |
| --- | --- |
| `slack` | `{"text": "..."}` |
| `feishu` | `{"msg_type":"text","content":{"text":"..."}}` |
| `dingtalk` | `{"msgtype":"text","text":{"content":"..."}}` |
| `wecom` | `{"msgtype":"text","text":{"content":"..."}}` |

Signing rules:

- `X-Signature` is `hex(HMAC-SHA256(body, secret))` whenever `secret` is set,
  for every format. SDK helpers verify it in constant time.
- `feishu`: when `secret` is set, the body also carries `timestamp` (Unix
  seconds as a string) and `sign = base64(HMAC-SHA256(key = timestamp + "\n" + secret, data = ""))`.
- `dingtalk`: when `secret` is set, `timestamp` (Unix milliseconds) and `sign`
  are appended to the URL query; `sign = base64(HMAC-SHA256(key = secret, data = timestamp + "\n" + secret))`.
  Existing query parameters such as `access_token` are preserved.
- `slack`, `wecom`, and `json` have no platform-specific signature; `secret`
  only adds `X-Signature`.

Delivery succeeds on a 2xx response without a platform error envelope. Feishu
bodies with a non-zero `code`, and DingTalk/WeCom bodies with a non-zero
`errcode`, count as failed deliveries: they are logged with the bounded
platform message and retried. Logs and test results redact the URL path and
query and only show `scheme://host`.

## Testing an endpoint

`POST /api/v1/notify/test` requires `config:reload` (operator or admin). It
sends one test event (`event=test`, `stream_key=live/test`, `protocol=rtmp`)
using the same templates, signatures, and platform error detection as live
deliveries. Address either a configured endpoint by index or an unsaved
endpoint by URL:

```sh
# Test the first configured endpoint from the active configuration.
curl -X POST http://127.0.0.1:8090/api/v1/notify/test \
  -H "Authorization: Bearer $LIVEFORGE_TOKEN" -H "Content-Type: application/json" \
  -d '{"index":0}'

# Test an unsaved endpoint with a template, secret, and timeout.
curl -X POST http://127.0.0.1:8090/api/v1/notify/test \
  -H "Authorization: Bearer $LIVEFORGE_TOKEN" -H "Content-Type: application/json" \
  -d '{"url":"https://open.feishu.cn/open-apis/bot/v2/hook/REPLACE","format":"feishu","secret":"REPLACE","timeout":"3s"}'
```

The response is a `NotifyTestResponse`: `delivered`, `status`, `latency_ms`,
`format`, `target` (redacted `scheme://host`), and `error` on failure. Delivery
failures such as HTTP 4xx/5xx, timeouts, or platform error codes still return
HTTP 200 with `delivered=false`; invalid requests (unknown fields, both `index`
and `url`, unsupported scheme or format, timeout outside `0s`–`30s`, unknown
index) return 400, 404, or 503 with a JSON `error`. The test performs a single
attempt and never echoes the secret.

## Console UI

The Config tab **Notifications** section lists `notify.http.endpoints` from the
desired configuration document and edits them through the config apply
workflow:

- Toggle **HTTP webhooks enabled** writes `notify.http.enabled`.
- **Webhook endpoints** table shows URL, template, event filter, retry, and
  timeout for each row, with **Test** and **Remove** actions.
- The form adds an endpoint with URL, template (Generic JSON, Slack, Feishu,
  DingTalk, WeCom), comma-separated event filter, secret, retry, and timeout;
  **Test** sends the form values without saving.
- **Test** on an existing row uses the active configured endpoint by index when
  the draft is clean. Once the draft has unapplied changes, redacted rows are
  disabled with the hint to apply first, while newly added rows can still be
  tested directly.
- **Alarm rules** shows example routes (stream offline to Slack, GB28181
  device alarms to Feishu, moderation violations to DingTalk, AI analysis and
  AIGC to WeCom) and a copyable YAML example. Replace each URL and secret
  placeholder with your own bot webhook and keep secrets in environment
  variables such as `${FEISHU_BOT_SECRET}`; the config loader expands them.

The section follows the console role model: viewers can read the endpoint
list, while editing, testing, and removing require operator or admin.

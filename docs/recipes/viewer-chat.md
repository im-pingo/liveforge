# Viewer Chat, Moderation, and Chat Bots

The optional `chat` module adds a per-stream viewer chat room over WebSocket:
viewer messages, likes, bot and system messages, a pinned product card, and an
optional external moderation classifier. It stores nothing on disk; rooms and
history live in memory. AI replies and moderation stay out-of-process: the
server emits `on_chat_message` webhooks, exposes a bot/system post API, and
posts each viewer message to `chat.moderation.endpoint` before broadcast.

Examples use the loopback management listener. The checked-in
`configs/liveforge.yaml` disables authentication and TLS and uses
`admin/admin`; never expose it publicly. Generate a safe starter config with
`liveforge init` (see [cli-setup.md](cli-setup.md)).

## Configuration

```yaml
chat:
  enabled: true
  stream_pattern: "*"
  access: open            # open | signed
  token_secret: ""        # required for signed; at least 16 bytes
  allowed_origins: []     # browser Origin host patterns; empty allows any origin
  max_message_bytes: 500  # 1..4096
  max_name_bytes: 32      # 1..64
  history_size: 100       # 1..1000 messages retained per room
  max_streams: 1024       # 1..65536 rooms
  max_clients_per_stream: 1000  # 1..100000
  rate_limit: 1           # messages per second per client; 0 < x <= 100
  burst: 5                # 1..100
  blocked_words: []       # up to 256 entries, each at most 64 bytes
  announce_highlights: false
  moderation:
    endpoint: ""          # absolute http/https URL; empty disables
    timeout: 2s           # 100ms..10s when endpoint is set
    fail_open: true
```

`chat.enabled` is a restart setting; every other `chat.*` field is hot-reloaded
through `POST /api/v1/server/config/apply`. A disabled module accepts any
values so partial configuration does not block startup; when enabled,
`stream_pattern` must be a valid glob, `access` must be `open` or `signed`,
and `signed` requires a `token_secret` of at least 16 bytes. `allowed_origins`
holds at most 32 host patterns (for example `example.com` or
`*.example.com`) without whitespace. Streams whose key matches
`stream_pattern` get a room; other keys are rejected.

## Viewer WebSocket

`GET /chat/{stream_key...}` upgrades to a WebSocket on the management
listener. The route is self-authenticated and does not use API bearer tokens:

- `access: open` admits any viewer.
- `access: signed` requires `?token=<chat token>` minted with `chat.token_secret`
  for the same stream key (see [Chat tokens](#chat-tokens)).
- `?name=` sets the display name. Names are cleaned, truncated to
  `max_name_bytes`, privacy-redacted, and fall back to `viewer-<last 4 of client id>`.
- The upgrade checks the browser `Origin` against `allowed_origins`; an empty
  list accepts any origin.

Rejections before upgrade: `503` when chat is disabled, `400` for an invalid
stream key, `403` when the key does not match `stream_pattern`, `401` for a
missing or invalid token in signed mode, and `429` when the room is full
(`max_clients_per_stream`) or the server holds `max_streams` rooms.

Client frames are JSON text:

| Frame | Meaning |
| --- | --- |
| `{"type":"message","text":"hello"}` | Post a viewer chat message |
| `{"type":"like","count":3}` | Add likes; `count` defaults to 1 and is clamped to 1..10 |

Server frames are JSON text:

| Frame | Fields |
| --- | --- |
| `welcome` | `client_id`, `name`, `stream_key`, `viewers`, `likes`, `product`, `history`, `limits` (`max_message_bytes`, `rate_limit`, `burst`) |
| `message` | `message`: `{id, stream_key, kind, name, text, created_at}` |
| `delete` | `id` of a removed message |
| `product` | `product`: the pinned card or `null` when cleared |
| `likes` | `total` like count |
| `error` | `error`: human-readable reason |

`history` carries the most recent `history_size` messages. Message IDs start
with `msg_`; kinds are `chat` (viewers), `bot`, and `system`.

Each viewer message passes these checks in order before it is broadcast:

1. Per-client token bucket (`rate_limit` messages per second, `burst`); over
   the limit answers `rate limited; slow down`.
2. Text cleaning: invalid UTF-8, empty text, and text longer than
   `max_message_bytes` are rejected (`message must be non-empty UTF-8 text`,
   `message exceeds N bytes`). Control and bidirectional-override characters
   are removed and line breaks fold to spaces.
3. `blocked_words` substring match (case-insensitive); matches answer
   `message blocked`.
4. External moderation (`chat.moderation.endpoint`) when configured.
5. Privacy redaction through the `privacy` module's text redactor, when that
   module is enabled.

Accepted messages are stored, broadcast as `message`, counted in `accepted`,
and emitted as `on_chat_message` notifications. Likes use a separate bucket
(5 per second, burst 10); excess likes are dropped silently.

## Chat tokens

In `signed` mode, mint a per-viewer token through the management API
(`streams:read`):

```bash
curl -sS -X POST http://127.0.0.1:8090/api/v1/chat/tokens \
  -H 'Authorization: Bearer <token>' \
  -H 'Content-Type: application/json' \
  -d '{"stream_key":"live/demo","ttl_seconds":3600}'
```

The response contains `token`, `stream_key`, `action` (`chat`), `expires_at`
(RFC 3339), and `expires_in` (seconds). `ttl_seconds` defaults to 3600 when
omitted or `0` and must be 30..86400. The token is an HS256 JWT with `sub` set
to the stream key and `action` set to `chat`, signed with `chat.token_secret`.
Pass it to the WebSocket as `?token=<token>`.

| Input | Rule |
| --- | --- |
| `stream_key` | Required; valid stream key such as `live/demo` |
| `ttl_seconds` | Optional; `30..86400`, default 3600 |
| Body size | 8 KiB; larger bodies return 413 |

`409` is returned when `chat.token_secret` is empty. `400` covers invalid keys,
TTLs, and malformed JSON. Tokens appear in URLs, so keep TTLs short for
public pages.

## Management API

| Endpoint | Permission | Purpose |
| --- | --- | --- |
| `GET /api/v1/chat/status` | `server:read` | Module status and counters |
| `GET /api/v1/chat/streams/{stream_key}?limit=N` | `streams:read` | Room snapshot: `stream_key`, `viewers`, `likes`, `product`, `messages` |
| `POST /api/v1/chat/streams/{stream_key}` | `chat:write` | Post a `bot` or `system` message and broadcast it |
| `DELETE /api/v1/chat/messages/{message_id}` | `chat:moderate` | Remove a retained message and broadcast `delete` |
| `PUT /api/v1/chat/products/{stream_key}` | `chat:write` | Pin or replace the product card |
| `DELETE /api/v1/chat/products/{stream_key}` | `chat:write` | Clear the product card |
| `POST /api/v1/chat/tokens` | `streams:read` | Mint a viewer chat token in signed mode |

Responses use `Cache-Control: no-store`. Every route returns `503` while chat
is disabled, and `POST`/`PUT` return `403` when the stream key does not match
`stream_pattern`. Bodies are limited to 8 KiB
(`413`) and unknown fields are rejected (`400`).

`GET /api/v1/chat/status` returns:

```json
{
  "enabled": true,
  "stream_pattern": "*",
  "access": "open",
  "moderation": true,
  "announce_highlights": true,
  "rooms": 1,
  "clients": 3,
  "accepted": 12,
  "bot_messages": 2,
  "rate_limited": 0,
  "rejected": 1,
  "blocked": 1,
  "redacted": 0,
  "moderation_errors": 0,
  "deleted": 0,
  "dropped": 0,
  "likes": 7,
  "connections_rejected": 0,
  "last_error": "..."
}
```

`dropped` counts broadcast frames discarded because a client's send queue of
64 frames was full; `last_error` is the most recent asynchronous failure
(moderation or publish).

### Bot and system messages

`POST /api/v1/chat/streams/{stream_key}` takes `{"text","name","kind"}`:

- `kind` is `bot` (default) or `system`; viewer messages cannot be posted
  this way.
- `text` must be non-empty UTF-8 and at most 4096 bytes; it is privacy-redacted.
- `name` defaults to `LiveForge Bot` for `bot` messages and is bounded by
  `max_name_bytes`.

The response is `201` with the created `Message`. `429` is returned when the
server already holds `max_streams` rooms. When `chat.announce_highlights` is
true and a highlight clip reaches `ready`, the module posts a `system`
message (`A new highlight clip is ready: <label>.`) to the matching room if
one exists.

### Product card

`PUT /api/v1/chat/products/{stream_key}` accepts `{"id","title","price","url","image_url"}`
and returns the stored card with `pinned_at`. `title` is required (at most 128
bytes), `price` at most 32 bytes, `id` at most 64 bytes, and `url` and
`image_url` must be absolute `http` or `https` URLs of at most 2048 bytes when
set. Every connected viewer receives a `product` frame. `DELETE` clears the
card and broadcasts `product: null`; the response is `{"cleared":true|false,"stream_key":...}`.

### Moderation delete

`DELETE /api/v1/chat/messages/{message_id}` removes one message from the room
history and broadcasts `{"type":"delete","id":...}`. IDs must start with
`msg_` (`400` otherwise); unknown IDs return `404`. The action requires
`chat:moderate` and is written to the audit trail.

## External moderation

When `chat.moderation.endpoint` is set, every viewer message that passes the
rate, length, and blocked-word checks is posted before broadcast:

```json
{"stream_key":"live/demo","name":"alice","text":"hello"}
```

The endpoint must answer `2xx` with a JSON verdict within
`chat.moderation.timeout`:

```json
{"action":"allow|block|redact","text":"...","reason":"..."}
```

- `allow` or an empty action publishes the original text.
- `block` rejects the message; the viewer receives `message blocked`.
- `redact` publishes `text` (cleaned and truncated to `max_message_bytes`);
  an empty replacement text is treated as `block`.
- Any transport error, timeout, non-2xx status, response over 16 KiB,
  unparsable JSON, or unknown action counts in `moderation_errors`, records
  `last_error`, and follows `chat.moderation.fail_open` (`true` publishes the
  original text, `false` blocks it).

At most 32 classifications run concurrently; excess messages are treated like
a classifier error and follow `fail_open`. Redirects are not followed. The
example [chat bot backend](ai-backend-examples.md#chat-bot-and-moderation-backend)
implements this contract.

## Notifications and bots

Every accepted viewer message emits `on_chat_message` with protocol `chat` and
extra fields `message_id`, `kind`, `name`, `text`, and `created_at`
(RFC 3339). `on_chat_message` is opt-in: a `notify` endpoint with an empty
`events` filter does not receive it, so list it explicitly:

```yaml
notify:
  http:
    enabled: true
    endpoints:
      - url: http://127.0.0.1:9400/webhook
        format: json
        events: [on_chat_message]
        secret: ${CHATBOT_WEBHOOK_SECRET}
```

Deliveries are signed with `X-Signature` (hex HMAC-SHA256 of the raw body)
when the endpoint has a secret. Bot and system messages are never emitted, so
a bot that replies with `kind: bot` does not trigger itself. See
[webhook notifications](notifications.md) and the
[reference chat bot](ai-backend-examples.md#chat-bot-and-moderation-backend).

## Watch page and SDK

The `/watch/{stream_key}` page renders a chat panel below the player when chat
is enabled and the key matches `stream_pattern`; `/embed/` pages never show
chat. The panel shows viewers, the like button and total, the pinned product
card, the message list, a status line, and a name and message form. It uses:

- `?chat_token=<token>` for signed mode (the player's `?token=` stays separate);
  without it the panel shows `Chat needs an invitation link with a chat_token.`
- `?name=` to prefill the display name; the last submitted name is stored in
  `localStorage` under `liveforge.chat.name`.
- `LiveForge.chat(...)` from `/sdk/liveforge.js`, which reconnects with
  backoff up to 30 seconds.

```js
var client = LiveForge.chat({
  baseUrl: "http://127.0.0.1:8090",
  streamKey: "live/demo",
  token: "<chat token when signed>",
  name: "alice",
  onWelcome: function (frame, chat) { /* frame.history, frame.product, frame.limits */ },
  onMessage: function (message) {},
  onDelete: function (id) {},
  onProduct: function (product) {},
  onLikes: function (total) {},
  onError: function (err) {},
  onClose: function (event) {}
});
client.send("hello");
client.like(3);
client.close();
```

The Go and Python SDKs add `CreateChatToken` / `PostChatMessage` (Go) and
`create_chat_token` / `post_chat_message` (Python); the JavaScript client adds
`createChatToken`, `postChatMessage`, `chatURL`, and the `LiveForge.chat`
factory. See [watch, embed, and SDKs](watch-embed-player.md).

## Console

The AI Operations workspace (`/console/ai`) includes a **Viewer chat**
section: status cards for open rooms, accepted and filtered messages, and bot
messages; enabled, access, moderation, and pattern fields; a room loader for
`GET /api/v1/chat/streams/{stream_key}`; a form to post a bot or system
message; a product form to pin or unpin the card; and per-message delete
buttons. Actions stay permission-aware: posting and product edits need
`chat:write`, delete needs `chat:moderate`. See
[console AI operations](console-ai-operations.md).

## RBAC

| Permission | Operator | Admin | Notes |
| --- | --- | --- | --- |
| `chat:write` | yes | yes | Post bot/system messages, pin or clear the product card |
| `chat:moderate` | yes | yes | Delete messages; audited |

Viewers read a room through `streams:read` or the WebSocket. Status needs
`server:read`. See [RBAC and audit](rbac-audit.md).

## Limits and behavior

- State is in memory per server process: a restart clears rooms, history,
  likes, product cards, and counters. Rooms are created on demand, bounded by
  `max_streams`; each room is bounded by `max_clients_per_stream`,
  `history_size`, and a per-client send queue of 64 frames. Frames that do not
  fit in a slow client's queue are discarded and counted in `dropped`.
- A client frame larger than `4 * max_message_bytes + 512` bytes closes the
  connection.
- `chat.token_secret` is marked sensitive in the config schema and is never
  returned by the status endpoint.
- The chat module does not persist messages. Use `on_chat_message` webhooks or
  the transcript/moderation modules for durable records.

## Verification

- Go: `go test ./config/ ./module/chat/ ./module/notify/ ./module/api/ ./sdk/...`
  covers configuration bounds, room limits, rate limits, moderation
  fail-open/fail-closed, product cards, tokens, the watch page panel, console
  contracts, and the SDK helpers.
- Python example: `python3 -m unittest discover -s examples/ai-backends/tests -v`
  covers the chat bot webhook and moderation backend.

Related recipes: [webhook notifications](notifications.md),
[reference AI backend examples](ai-backend-examples.md),
[watch, embed, and SDKs](watch-embed-player.md),
[console AI operations](console-ai-operations.md),
[privacy controls](privacy-controls.md), and [RBAC and audit](rbac-audit.md).

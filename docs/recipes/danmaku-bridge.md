# Danmaku and External Comment Bridge

Third-party live platforms deliver danmaku and comments through their own
private or contract-bound APIs. LiveForge does not speak any of those
protocols, and the reference CLI in `examples/ai-backends/danmaku/danmaku_bridge.py`
does not either. The bridge decouples the two sides: your own authorized
collector writes a neutral JSON Lines feed, and the bridge posts each message
into the LiveForge viewer chat through the management API so viewers see it
in the watch page and console chat room alongside native chat.

## Before you connect a platform

- **Use an authorized source.** Scraping, reverse-engineering a private
  danmaku protocol, or connecting an unofficial client can violate the
  platform's terms of service and local law. Collect only through an
  official API, a licensed data provider, or a contract you hold, and
  confirm that you may store and rebroadcast the comments.
- **Treat the feed as third-party personal data.** Danmaku carries display
  names and user content. Collect only the fields you need, keep the bearer
  token in an environment variable or secret store rather than in files or
  shell history, and follow your retention policy and the `privacy`
  module's consent and redaction settings.
- **Keep the collector out of LiveForge.** The collector is yours: any
  language or SDK that can write one JSON object per line works. The bridge
  reads only that neutral feed.

## How it works

1. **Feed** — read JSON Lines from standard input (default, `--file -`) or
   from `--file` (regular files and named pipes). Blank lines are skipped.
   Each non-blank line, at most 64 KiB, is one JSON object and is skipped
   with a `warning:` on standard error when it is invalid:

   | Field | Required | Bounds | Meaning |
   | --- | --- | --- | --- |
   | `text` | yes | 1–4096 UTF-8 bytes after trimming | Message text |
   | `name` | no | truncated to 64 UTF-8 bytes | Display name |
   | `kind` | no | `bot` (default) or `system` | Message kind |
   | `id` | no | at most 128 UTF-8 bytes | Collector-side dedupe key |

   Unknown fields are rejected so collector mistakes surface immediately.
   The `kind` in a line overrides `--kind`, which is the default for lines
   without one.
2. **Dedupe** — message `id` values are remembered in a bounded recent set
   (`--dedupe-size`, default 10000; `0` disables dedupe) so a replayed feed,
   a retried export, or a restarted collector does not duplicate messages.
   Lines without `id` are always posted.
3. **Post** — each valid, unseen message is sent to
   `POST /api/v1/chat/streams/{stream_key}` with a
   `Authorization: Bearer <token>` header when `--token` or
   `LIVEFORGE_TOKEN` is set, and the body `{"text", "kind"}` plus `"name"`
   when a name is present. That management API accepts only the `bot` and
   `system` kinds, so bridged comments appear in the room as bot or system
   messages; the server further truncates the name to `chat.max_name_bytes`.
   The server still applies its own text cleaning, `blocked_words`, the
   `chat.moderation.endpoint` classifier, and privacy redaction, exactly as
   for native viewer messages (see [viewer chat](viewer-chat.md)).
4. **Pacing** — the bridge posts at most `--rate` messages per second
   (default 10; `0` disables pacing). The chat API's per-client token bucket
   applies to WebSocket viewers, not to this management route, so the
   bridge's own pacing protects the room from a bursty feed.
5. **Failures** — HTTP `401` and `403` (bad token, or the stream does not
   match `chat.stream_pattern`) are fatal: the bridge stops immediately and
   exits with status 1. HTTP `400` and other non-retryable `4xx` responses
   count the line as `failed`, print a warning, and continue. HTTP `429`,
   `5xx`, timeouts, and network errors are retried `--retries` times
   (default 2) with exponential backoff starting at `--retry-delay`
   (default 0.5 s); a line that still fails is counted as `failed` and the
   bridge continues.

`chat.enabled` must be on, the stream key must match `chat.stream_pattern`,
and the token must carry the `chat:write` permission. Rooms and history are
in memory; the bridge is a one-way ingest tool, and outbound events such as
`on_chat_message` remain governed by the chat module and the `notify`
webhooks.

## Options

| Option | Environment default | Meaning |
| --- | --- | --- |
| `--stream-key` | — (required) | Target stream key, for example `live/demo` |
| `--file` | `-` | JSON Lines input file (default standard input) |
| `--base-url` | `LIVEFORGE_URL` (`http://127.0.0.1:8090`) | Management API base URL |
| `--token` | `LIVEFORGE_TOKEN` | Bearer token with `chat:write` |
| `--kind` | `bot` | Kind for lines without a `kind` field: `bot` or `system` |
| `--rate` | `10` | Maximum posts per second; `0` disables pacing |
| `--dedupe-size` | `10000` | Message IDs remembered for dedupe; `0` disables dedupe |
| `--timeout` | `10` | Chat API HTTP timeout in seconds |
| `--retries`, `--retry-delay` | `2`, `0.5` | Retries for `429`, `5xx`, and network failures, and the base backoff delay |
| `--dry-run` | — | Validate the feed and print counts without posting |

On end of input the bridge prints one JSON summary line with `stream_key`,
`read`, `posted`, `skipped`, `duplicates`, and `failed`; `--dry-run` adds
`dry_run: true` and `planned`, and never contacts the API. Per-line problems
are printed on standard error as `warning: line N: ...`. The token is never
printed.

## Example

Pipe a collector's neutral feed into the bridge:

```bash
python3 examples/ai-backends/danmaku/danmaku_bridge.py \
  --stream-key live/demo --base-url http://127.0.0.1:8090 \
  --token "$LIVEFORGE_TOKEN" < feed.jsonl
```

Follow a feed the collector appends to:

```bash
tail -F feed.jsonl | python3 examples/ai-backends/danmaku/danmaku_bridge.py \
  --stream-key live/demo --base-url http://127.0.0.1:8090 \
  --token "$LIVEFORGE_TOKEN" --kind system
```

A collector that writes one object per comment (for example
`{"id": "c-1024", "name": "alice", "text": "hello"}`) needs no adapter
beyond projecting its fields to the four allowed names. Validate the shape
first without posting:

```bash
python3 examples/ai-backends/danmaku/danmaku_bridge.py \
  --stream-key live/demo --file feed.jsonl --dry-run
```

```bash
docker build -t liveforge-danmaku:local examples/ai-backends/danmaku
tail -F feed.jsonl | docker run --rm -i -e LIVEFORGE_TOKEN liveforge-danmaku:local \
  --stream-key live/demo --base-url http://liveforge:8090
```

## Errors

Invalid options, a bad stream key or base URL, or a missing `--file` exit
with status 2 (`error: ...` on standard error) before reading the feed. A
fatal HTTP `401` or `403` exits with status 1 and prints the API error; an
unreadable input exits with status 2. Invalid lines and non-fatal failures
are counted and reported as warnings while the remaining feed is processed.
Interrupting the bridge exits with status 130.

## Related

- [Viewer chat, moderation, and chat bots](viewer-chat.md): the chat room,
  chat API permissions, and `on_chat_message` webhooks.
- [Moderation](moderation.md) and [privacy controls](privacy-controls.md):
  the server-side filters bridged comments pass through.
- [AI backend examples](ai-backend-examples.md): the reference CLIs and local
  compose stack.

# Multi-Destination Restream

The optional `restream` module forwards publishing streams to external RTMP,
RTMPS, and SRT endpoints without transcoding. Each destination can target a
platform preset (YouTube, Twitch, Facebook), a custom URL template, backup
URLs for failover, or an AI-dubbed companion stream. Media is pushed by the
cluster relay transports, so restreaming uses the same startup snapshot,
ring-buffer replay, and publisher-generation checks as cluster forwarding.

## Endpoints

| Endpoint | Permission | Purpose |
| --- | --- | --- |
| `GET /api/v1/restream/status` | `server:read` | Configured destinations, active pushes, health, and reconnect counters |

JSON responses use `Cache-Control: no-store`. Endpoints are reduced to
`scheme://host/***` and errors are bounded and scrubbed, so stream keys and
URL paths never appear in status or logs. `pushes` is capped at 256 entries
and sets `truncated: true` when more pushes are active.

## Configuration

```yaml
restream:
  enabled: true
  stream_pattern: "live/*"
  retry_interval: 2s
  retry_max_interval: 30s
  max_destinations_per_stream: 8
  srt:
    latency: 120ms
  destinations:
    - name: youtube
      preset: youtube
      stream_key: "${YOUTUBE_STREAM_KEY}"
      stream_pattern: "live/studio"
    - name: edge-srt
      url: "srt://edge.example.com:6000?streamid={stream}"
      backup_urls:
        - "srt://edge-backup.example.com:6000?streamid={stream}"
      failover_after: 3
    - name: youtube-ja
      preset: youtube
      stream_key: "${YOUTUBE_STREAM_KEY_JA}"
      dub: ja
```

All `restream.*` settings require a restart.

| Field | Default | Meaning |
| --- | --- | --- |
| `enabled` | `false` | Turn restreaming on |
| `stream_pattern` | `*` | Default glob matched against the source stream key; a bare `*` matches every stream |
| `retry_interval` | `2s` | Delay before the first reconnect attempt |
| `retry_max_interval` | `30s` | Cap for exponential reconnect backoff |
| `max_destinations_per_stream` | `8` | Upper bound (0–64) on destinations one stream pushes to; extra destinations are dropped in config order with a warning |
| `srt.latency` | `120ms` | SRT latency shared by SRT destinations |
| `srt.passphrase` | empty | SRT passphrase (10–79 bytes); write-only secret |
| `srt.pbkeylen` | `16` | SRT key length: `0`, `16`, `24`, or `32` |

Each destination has a unique `name` (1–32 bytes, starting alphanumeric,
letters, digits, `_`, `.`, or `-`):

| Field | Default | Meaning |
| --- | --- | --- |
| `enabled` | `true` | Disabled destinations are skipped |
| `preset` | `custom` | `youtube`, `twitch`, `facebook`, or `custom` |
| `stream_key` | — | Required for presets; appended as the final ingest path segment |
| `url` | — | Required for custom destinations; optional base URL override for presets |
| `stream_pattern` | `restream.stream_pattern` | Glob matched against the source stream key |
| `dub` | empty | Canonical language tag; receives only that language's companion stream |
| `backup_urls` | empty | Up to 8 fallback URL templates |
| `failover_after` | `3` | Consecutive failures on one target before rotating to the next target |

## Platform presets and eligibility

Presets only build the platform ingest URL:

| Preset | Ingest base |
| --- | --- |
| `youtube` | `rtmps://a.rtmp.youtube.com/live2` |
| `twitch` | `rtmps://live-api-s.twitch.com:443/app` |
| `facebook` | `rtmps://live-api-s.facebook.com:443/rtmp` |

LiveForge does not create accounts, enable live streaming, or verify
eligibility with the platform. Using a preset requires a platform account
that is already allowed to stream (for example an eligible YouTube channel
with live streaming enabled, a Twitch stream key, or Facebook Live access)
and a stream key that is allowed to publish. A rejected key, a disabled
account, or a platform-side limit shows up as a connection error in the
destination health; check the platform's live dashboard and stream key.

Stream keys are secrets: reference them from environment variables, keep the
configuration file readable only by the service user, and rotate the key at
the platform before changing it here. A changed stream key requires a restart
because destinations are compiled at startup.

## URL templates

Custom destinations accept `rtmp://`, `rtmps://`, and `srt://` URLs with
these placeholders:

| Placeholder | Expands to |
| --- | --- |
| `{stream}` | Stream name (the part of the key after the first `/`) |
| `{primary}` | Primary stream name (equals `{stream}` for non-dub streams) |
| `{lang}` | Dub language tag (empty for non-dub streams) |
| `{key}` | Full source stream key |

A URL without a placeholder gets the stream name appended to its path, so
`rtmp://127.0.0.1:1935/live` pushes `live/demo` to
`rtmp://127.0.0.1:1935/live/demo`. RTMPS destinations use the system trust
store. SRT destinations use the shared `restream.srt` settings.

## Stream matching and dubs

Destinations are evaluated for each publishing stream in configuration order
and truncated to `max_destinations_per_stream`. A destination matches when its
pattern matches the source stream key; patterns use Go glob syntax
(`path.Match`) and a bare `*` matches every stream.

- Destinations without `dub` never receive AI-dubbed companion streams such
  as `live/demo@dub-ja`.
- Destinations with `dub: ja` receive only the `ja` companion stream, and
  their pattern is matched against the primary stream key (`live/demo`).
  The companion suffix comes from `http_stream.dubs.suffix` (default
  `@dub-`); see [dub audio renditions](dub-audio-renditions.md).

## Lifecycle, retries, and failover

- An asynchronous `EventPublish` hook starts one push per matching
  destination. A duplicate publish event for the same publisher is ignored; a
  new publisher replaces the previous pushes.
- `EventPublishStop`, stream destruction, and module shutdown cancel every
  push for the stream.
- A failed or dropped connection reconnects with exponential backoff from
  `retry_interval` to `retry_max_interval`. After a successful connection the
  backoff resets.
- After `failover_after` consecutive failures on the current target, the push
  rotates to the next target (primary, then `backup_urls` in order,
  wrapping). Failover resets the backoff.
- Pushes continue while the publisher generation stays active; a replaced
  publisher stops the old pushes instead of mixing media.

No transcoding is performed: the destination must accept the source
codecs (H.264/AAC for RTMP/RTMPS; the stream's MPEG-TS payload for SRT).

## Tenant quotas

With `quota.enabled`, a tenant's `max_restream_destinations` caps how many
destinations one stream may push to (0 is unlimited). A stream whose resolved
destination count exceeds the limit is skipped, counted in
`GET /api/v1/restream/status` as `rejected_streams`, and counted in
`GET /api/v1/quota/status` as `rejected_restream`. See
[tenant quotas](tenant-quotas.md).

## Metrics

| Metric | Labels | Meaning |
| --- | --- | --- |
| `liveforge_restream_active_pushes` | `destination` | Active pushes |
| `liveforge_restream_connects_total` | `destination`, `result` | Connection attempts by `ok` or `error` |
| `liveforge_restream_reconnects_total` | `destination` | Reconnect attempts after the first |

## Verification

```bash
go test ./module/restream/ ./module/quota/ ./config/
go test ./module/cluster -run TestRTMPTransportPushRTMPS
```

The restream tests push to an in-process mock RTMP server and cover lifecycle
and stop, backup failover, secret redaction in status and errors, dub
selection, quota rejection, status truncation, and shutdown. The RTMPS test
pushes through the cluster transport to a TLS mock server.

# Scheduled Playout (VOD-as-Live) and EPG

The optional `playout` module plays video files, completed recordings, and
retained DVR segments as 24/7 linear channels. Each enabled channel runs an
external `ffmpeg` process that reads a concat list of its playlist items at
native frame rate (`-re`, no transcoding) and publishes the result to the
local RTMP listener, so DVR, recording, restream, and AI pipelines see an
ordinary live publisher. LiveForge never decodes or transcodes playout media
in-process.

## Endpoints

| Endpoint | Permission | Purpose |
| --- | --- | --- |
| `GET /api/v1/playout/status` | `server:read` | Module settings and every channel's state, current and next program |
| `GET /api/v1/playout/epg` | `streams:read` | JSON EPG for a time window |
| `GET /api/v1/playout/epg.xml` | `streams:read` | The same EPG as XMLTV |
| `POST /api/v1/playout/channels/{name}/start` | `playout:control` | Start or resume a stopped channel |
| `POST /api/v1/playout/channels/{name}/stop` | `playout:control` | Stop the channel's ffmpeg process |
| `POST /api/v1/playout/channels/{name}/switch` | `playout:control` | Jump to a playlist item (`{"index": N}`) or the next item (`{"next": true}`) |

Control endpoints are audited (`playout:control`), and the operator role has
that permission while viewers do not. JSON responses use
`Cache-Control: no-store`. When `playout.enabled` is false the module is not
registered and every endpoint returns 404.

## Configuration

```yaml
playout:
  enabled: true
  media_dir: "./playout"
  ffmpeg_path: ffmpeg
  publish_base_url: "rtmp://127.0.0.1:1935"
  restart_delay: 2s
  epg_window: 24h
  channels:
    - name: news
      stream_key: "playout/news"
      loop: true
      anchor: "2026-01-01T00:00:00Z"
      items:
        - title: Headlines
          file: "news/headlines.mp4"
          duration: 1h
        - recording: "live/demo.flv"
          description: Recorded show
          duration: 30m
        - title: Studio DVR
          dvr: "live/studio"
          duration: 30m
```

All `playout.*` settings require a restart.

| Field | Default | Meaning |
| --- | --- | --- |
| `enabled` | `false` | Turn scheduled playout on; at least one channel is required when enabled |
| `media_dir` | `./playout` | Root directory that relative `file` items resolve under |
| `ffmpeg_path` | `ffmpeg` | `ffmpeg` executable used to publish each channel |
| `publish_base_url` | `rtmp://127.0.0.1:1935` | Local RTMP ingest base URL; the channel stream key is appended as the URL path |
| `restart_delay` | `2s` | Backoff between attempts after a channel's ffmpeg process exits unexpectedly (0–1h) |
| `epg_window` | `24h` | Upper bound for one EPG query window (1h–7d) |
| `channels` | empty | Up to 64 channels; names and resolved stream keys must be unique |

Each channel has a unique `name` (same pattern as restream destinations:
1–32 bytes starting alphanumeric, then letters, digits, `_`, `.`, or `-`):

| Field | Default | Meaning |
| --- | --- | --- |
| `enabled` | `true` | Disabled channels are reported in status but never started and return 409 on control |
| `stream_key` | `playout/<name>` | Publishing stream key in `<app>/<stream>` form |
| `loop` | `true` | Repeat the playlist forever; `false` plays the playlist once and finishes |
| `anchor` | module start time | RFC 3339 timestamp that starts the repeating EPG schedule |
| `items` | — | 1–256 playlist items played in order |

Each item sets exactly one media source and a positive `duration` (at most
24h):

| Field | Meaning |
| --- | --- |
| `file` | Relative path below `playout.media_dir`. Absolute paths and `..` traversal are rejected, and the resolved file must exist and not be a directory |
| `recording` | Completed recording ID from the `record` module, for example `live/demo.flv`. Only recordings in local storage are playable; S3 recordings fail with an error |

Item titles in the EPG are the explicit `title`, else the file or recording
basename without its extension, else the DVR stream key. `description` is
optional and limited to 1024 bytes.

## Media sources and ffmpeg

For one launch, each item resolves to one or more absolute file paths in
playback order:

- `file` items resolve inside `playout.media_dir`.
- `recording` items ask the record module for the local path of a completed
  recording (`LocalRecordingPath`). Active partials, failed recordings, and
  non-local storage are rejected; the error is reported in `last_error`.
- `dvr` items ask the DVR module for the retained local segments of a stream
  key (`DVRClipSegments`). Segments whose files are missing are skipped; an
  item with no readable segments fails.

The resolved paths are written to an `ffconcat version 1.0` list in a private
temporary directory and played with:

```
ffmpeg -hide_banner -loglevel warning -nostdin -re [-stream_loop -1] \
  -f concat -safe 0 -i <list> -c copy -f flv <publish_base_url>/<stream_key>
```

- `-c copy` only: media must already be in codecs that FLV/RTMP accepts, such
  as H.264 video and AAC audio. LiveForge does not transcode playout media.
- `-stream_loop -1` is added for looping channels.
- Declared `duration` values drive only the EPG timeline; they are not written
  into the concat list. Keep them close to the media's real duration so the
  guide matches what is on air.
- The channel publishes to `playout.publish_base_url` (the local RTMP
  listener by default) as an ordinary publisher, so recording, DVR, restream,
  and AI hooks work unchanged. Publishing authentication still applies if the
  RTMP listener requires it.

## Channel lifecycle

The status `state` is one of:

| State | Meaning |
| --- | --- |
| `disabled` | The module or channel is disabled |
| `stopped` | Stopped by control or waiting for a start |
| `scheduled` | A non-looping channel waiting for its `anchor` time |
| `running` | ffmpeg is publishing; `current` and `next` programs are set |
| `restarting` | The launch failed or ffmpeg exited unexpectedly; retried after `restart_delay` |
| `finished` | A non-looping playlist played to the end |

- Looping channels start immediately on module init. Non-looping channels
  with a future `anchor` wait in `scheduled`; a non-looping channel whose
  window has already passed is `finished` until started.
- Every launch (start, switch, restart) re-anchors the schedule so the chosen
  item starts at that instant, keeping the EPG aligned with what is actually
  airing.
- An unexpected exit or a failed launch sets `last_error` (the last stderr
  line when available), increments `restarts` after each retry, and retries
  after `restart_delay`. A scheduled non-looping channel that reaches the end
  of its playlist during a restart becomes `finished`.
- `start` is a no-op while running; on a `finished` channel it starts again
  from item 0. `stop` stops the process and is idempotent.
- `switch` accepts `{"index": N}` (0-based, within the playlist) or
  `{"next": true}` (the item after the one airing now), rejects unknown
  fields and trailing data, and returns the updated channel status. It stops
  and relaunches ffmpeg at the chosen item, increments `switches`, and works
  on `stopped`, `running`, `restarting`, and `finished` channels.
- `start`, `stop`, and `switch` return 409 for a disabled module or channel,
  404 for an unknown channel, and 400 for an invalid switch body or index.

Playout is registered before the record and DVR modules so its API is
available when the API module snapshots routes. Recording and DVR items may
therefore be unavailable on the very first launch at boot; the channel stays
in `restarting`, reports the reason in `last_error`, and succeeds on a later
retry once the record or DVR module has initialized.

## Electronic program guide (EPG)

`GET /api/v1/playout/epg` and `GET /api/v1/playout/epg.xml` accept:

| Query | Default | Meaning |
| --- | --- | --- |
| `hours` | `epg_window` | Window length in hours, 1 to `epg_window` |
| `channel` | all enabled channels | Restrict to one channel name |

Invalid `hours` returns 400; an unknown or disabled channel returns 404. The
window starts at the current server time. Each program carries `channel`,
`stream_key`, `title`, `description` (omitted when empty), `source`
(`file`, `recording`, or `dvr`), `item_index`, `start`, and `end` (UTC).

The JSON response is:

```json
{
  "from": "2026-12-30T12:00:00Z",
  "to": "2026-12-31T12:00:00Z",
  "truncated": false,
  "programs": [
    {
      "channel": "news",
      "stream_key": "playout/news",
      "title": "Headlines",
      "source": "file",
      "item_index": 0,
      "start": "2026-12-30T12:00:00Z",
      "end": "2026-12-30T13:00:00Z"
    }
  ]
}
```

Programs are sorted by start time, then channel, then item index. One
response returns at most 4096 programs and sets `truncated: true` when more
overlap the window. Looping channels cover the full window; non-looping
channels contribute only the part of their playlist inside the window.

The XMLTV response (`Content-Type: application/xml; charset=utf-8`) uses the
stream key as the channel id and the channel name as the display name, with
UTC times in `YYYYMMDDhhmmss +0000` form:

```xml
<?xml version="1.0" encoding="UTF-8"?>
<tv generator-info-name="LiveForge">
  <channel id="playout/news">
    <display-name>news</display-name>
  </channel>
  <programme start="20261230120000 +0000" stop="20261230130000 +0000" channel="playout/news">
    <title>Headlines</title>
  </programme>
</tv>
```

## Verification

```bash
go test ./module/playout/ ./config/ ./module/record/ ./module/api/
```

The playout tests use a fake command runner and cover loop and non-loop
startup, switch and rotation, stop/start idempotence, restart backoff and
errors, non-looping scheduled and finished channels, disabled channels and
module, recording and DVR item resolution, EPG JSON/XMLTV output, truncation,
request validation, route permissions, and shutdown. The record tests cover
`LocalRecordingPath` for completed, active, failed, missing, and S3-stored
recordings.

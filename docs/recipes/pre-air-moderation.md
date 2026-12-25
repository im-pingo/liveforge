# Pre-Air Moderation With Output Delay

LiveForge can hold every viewer-facing output behind the live edge so that
analysis and moderation have time to react before the audience sees a frame.
AI analysis, moderation matching, recording, and DVR stay on the live cursor;
viewers read the same ring buffer at a delayed cursor. No media is decoded on
the moderation path.

## Configuration

```yaml
stream:
  delay_ms: 4000          # 0-60000; 0 disables the delay

moderation:
  enabled: true
  stream_pattern: "live/*"
  slate_stream: "live/backup"
  slate_duration: 30s
  rules:
    - type: moderation
      label: nsfw
      min_score: 0.85
      action: slate
    - type: moderation
      label: profanity
      min_score: 0.8
      action: mute
      duration: 3s
    - type: moderation
      label: violence
      min_score: 0.9
      action: cut
      duration: 2s
    - type: moderation
      label: spam
      min_score: 0.7
      action: event
```

`stream.delay_ms` is hot: changing it releases viewers to the new delay (or to
live when set to zero) and resets the delay tracking on the next frame. The
ring buffer reserves extra capacity for the configured delay
(`ring_buffer_size` plus at least 256 frames or `delay_ms × 120 / 1000` frames),
so `ring_buffer_size` itself still needs a restart to change.

## How the delay works

- Viewer-facing protocols (HTTP-FLV, HLS, LL-HLS, DASH, WebSocket-FLV, RTMP,
  RTSP, SRT, WHEP, GB28181 outbound, SIP gateway, and transcode outputs for
  viewers) call `Stream.ViewerSnapshot()` / `Stream.ViewerReaderAt()` and see
  frames only after the live DTS has advanced `delay_ms` past them.
- Internal consumers (analysis, moderation, recording, DVR, capture, voice AI,
  cluster relay, and the management API) keep using `StartupSnapshot()` and
  the live ring cursor, so AI sees the live edge and recordings stay live.
- A new publisher generation releases any remaining delayed frames of the
  previous generation before the new one starts.
- When `delay_ms` is greater than the analysis latency, a mute or cut directive
  installed from an analysis result still covers frames that viewers have not
  read yet.

## Actions

| Action | Effect on viewer output | Internal consumers |
| --- | --- | --- |
| `event` | none | unaffected |
| `kick` | publisher disconnected | affected like any publisher stop |
| `mute` | audio frames whose DTS falls in the matched window are replaced with pre-encoded silence; video passes through | unaffected |
| `cut` | viewer output drops from the window start until the first video keyframe at or after the window end; audio and video resume together at that keyframe | unaffected |
| `slate` | publisher is disconnected and the stream is republished from `slate_stream` for up to `slate_duration` | affected like any publisher stop |

Mute uses fixed silence payloads and never decodes: G.711 A-law `0xD5`,
G.711 μ-law `0xFF`, and the RFC 6716 Opus 20 ms silence frame
`F8 FF FE`. Codecs without a defined silence frame drop the audio frame inside
the window. Sequence headers are never touched.

Cut is shared by all viewers of the stream: the first viewer that observes a
keyframe at or after the window end records the resume DTS, and every viewer
resumes at that keyframe. Directives are pruned once the live DTS has passed
the window by `delay_ms` plus five seconds, and cleared when a new publisher
starts. At most 256 directives are retained per stream.

Slate requires `slate_stream` to be publishing and viewer-ready at the moment
the rule fires. It replays the source's sequence headers and GOP cache, rebases
DTS to the target stream's live clock, and stops after `slate_duration`
(default 30 s) or when the source stops. If the backup is unavailable the hit
is still recorded with `applied: false` and the original publisher stays on
air. Blur requires decoding and is intentionally not implemented in-process;
use an external ffmpeg pipeline if blur is required.

### Action window

Mute and cut target a media DTS window in this order:

1. The matched analysis event's `start_ms`/`end_ms` when `end_ms > start_ms`.
2. The `window` object (`{"start_ms":…,"end_ms":…}`) attached to the analysis
   result, which is the media window the analyze backend actually processed.
3. `live DTS` through `live DTS + rule.duration` (default 5 s) when neither is
   available.

## Hits and events

Each retained hit records `action`, `applied`, `window_start_ms`,
`window_end_ms`, and `slate_stream` when relevant. The emitted
`on_moderation` event carries the same fields in `extra`. `GET
/api/v1/moderation/status` reports `mutes`, `cuts`, and `slates` counters
beside `kicks`.

## Verification

```bash
go test ./core -run 'TestStreamDelay|TestViewerOutput|TestOutputDirective' -count=1
go test ./module/moderation -count=1
go test ./module/httpstream -run 'TestHLSPlaylistEmitsDateRanges|TestLLHLSPlaylistEmitsProgramDateTime|TestHLSPlaylistEmitsProgramDateTime' -count=1
go test ./config -run 'TestValidateModeration|TestValidateStreamDelay' -count=1
```

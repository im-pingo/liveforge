# AIGC Labeling

The optional `aigc` module adds stream-level labels for AI-generated content. A label can be declared by the publisher through publish parameters or by an operator through the management API; `core.Stream` then injects it as an implicit H.264/H.265 SEI `user_data_unregistered` message on keyframes, and the HTTP streaming layer mirrors the label into HLS and fMP4 manifests. Labels published by a broadcaster are parsed from keyframe SEI, exposed on stream state, and forwarded to events.

The module never decodes media and never changes how frames are delivered. Explicit burn-in text reuses the existing HLS burn-in renderer, and voice AI calls can play an opening AI notice. C2PA manifests are out of scope.

## Configuration

```yaml
aigc:
  enabled: true
  stream_pattern: "*"
  implicit_sei: true
  sei_interval: 2s
  publish_params: true
```

| Setting | Reload | Notes |
| --- | --- | --- |
| `aigc.enabled` | restart | Registers the module and its endpoints. |
| `aigc.stream_pattern` | hot | Glob matched against the complete stream key. Default `*`. |
| `aigc.implicit_sei` | hot | Inject the declared label into keyframe SEI. Default true. |
| `aigc.sei_interval` | hot | Minimum interval between injected keyframes, 100ms–1m. Default 2s. |
| `aigc.publish_params` | hot | Accept declarations from publish parameters. Default true. |

With `implicit_sei: false` declarations stay visible in status, HLS, and fMP4 metadata but no SEI is injected. Set `sei_interval` negative in code only to disable injection while keeping the declaration.

## Declaring a label

Publish parameters are matched case-insensitively on `EventPublish`:

| Parameter | Meaning |
| --- | --- |
| `aigc` | `1`, `true`, `yes`, or `on` activates the declaration. `0`, `false`, `no`, or `off` suppresses any `aigc_*` fields. |
| `aigc_label` | Label text, bounded to 256 bytes; defaults to `AIGC`. |
| `aigc_generator` | Generating model or tool, bounded to 256 bytes. |
| `aigc_provider` | Provider or platform, bounded to 256 bytes. |
| `aigc_content_id` | Content identifier, bounded to 256 bytes. |

The `aigc_*` fields alone also form a declaration. Example RTMP URL:

```
rtmp://server/live/ai-demo?key=secret&aigc=1&aigc_label=AI%20generated&aigc_generator=video-model&aigc_provider=example
```

The declaration is bound to the publishing generation: when that publisher stops, `EventPublishStop` clears the label so a replacement publisher does not inherit it.

Management API (requires `aigc.enabled`):

| Method and path | Permission | Behavior |
| --- | --- | --- |
| `GET /api/v1/aigc/status` | `server:read` | Configuration, declared/inbound stream counts, injected total, and stream states. |
| `GET /api/v1/aigc/streams` | `streams:read` | Streams carrying AIGC state. |
| `GET /api/v1/aigc/streams/{stream_key}` | `streams:read` | One stream's state. |
| `PUT /api/v1/aigc/streams/{stream_key}` | `aigc:write` | Declare or replace the label. Audited. |
| `DELETE /api/v1/aigc/streams/{stream_key}` | `aigc:write` | Clear the declaration. Audited. |

`PUT` body (all fields optional, unknown fields rejected, body capped at 4 KiB):

```json
{"label": "AI generated", "generator": "video-model", "provider": "example", "content_id": "ep-42"}
```

`aigc:write` belongs to the operator and admin roles. Responses use `Cache-Control: no-store` and look like:

```json
{"stream_key": "live/ai-demo", "aigc": {"declared": {"label": "AI generated"}, "declared_by": "api", "declared_at": "2026-12-23T12:00:00Z", "implicit": true, "injected": 3, "last_injected_dts_ms": 4000}}
```

The stream API (`GET /api/v1/streams`) also includes `aigc` when the stream has AIGC state.

## Implicit SEI

When a declaration is active and `implicit_sei` is true, keyframes are checked against `sei_interval` and, when due, the stream clones the frame payload with an appended H.264 SEI (NAL type 6) or H.265 prefix SEI (NAL type 39) `user_data_unregistered` message. Sequence headers and non-keyframes are never touched, the caller's payload is not mutated, and a frame that already carries the LiveForge AIGC UUID is left alone.

The SEI UUID is the ASCII bytes `liveforgeAIGC` followed by `00 00 01`. Its payload is a bounded JSON envelope:

```json
{"v": 1, "label": "AI generated", "generator": "video-model", "provider": "example", "content_id": "ep-42"}
```

Because injection happens at the stream write path, the same SEI reaches every remuxer: HTTP-FLV, HLS, DASH, fMP4, WebRTC, and RTSP/SRT outputs. An inbound keyframe SEI with the same UUID is parsed before injection. The parsed label is exposed as `inbound` (with `inbound_at` and `inbound_dts_ms`) on stream state and triggers `EventAIGC`, mapped by `notify` to the `on_aigc` webhook; repeated identical labels are suppressed.

## HLS, fMP4, and explicit labels

- **HLS media playlist**: live TS HLS and LL-HLS playlists include `#EXT-X-PROGRAM-DATE-TIME` before each segment (LL-HLS also marks the in-progress segment's parts) and open-ended `#EXT-X-DATERANGE` tags after `#EXT-X-MEDIA-SEQUENCE` for the declared and inbound labels; timed metadata events and subtitle cues add `com.liveforge.metadata` and `com.liveforge.subtitle` date ranges beside them (see [timed metadata](timed-metadata.md) and [HLS subtitles](hls-subtitles.md)). AIGC tags: `ID="liveforge-aigc-declared-<unixms>"` (or `liveforge-aigc-inbound-<unixms>`), `CLASS="com.liveforge.aigc"`, `START-DATE`, `X-LIVEFORGE-AIGC-SOURCE`, `X-LIVEFORGE-AIGC-LABEL`, and optional `GENERATOR`, `PROVIDER`, `CONTENT-ID`, `DECLARED-BY`. Quoted values strip quotes, backslashes, and control characters and are capped at 256 bytes.
- **HLS master playlist**: `#EXT-X-SESSION-DATA` entries `com.liveforge.aigc.<label|source|generator|provider|content-id>` describe the effective label.
- **fMP4**: `emsg` events with scheme `urn:liveforge:aigc:2026` and JSON `data` are emitted for labels whose injected or inbound DTS falls inside the requested window, in LL-HLS parts and `/{app}/{key}.mp4` fragments.
- **Explicit label (burn-in)**: the existing `http_stream.subtitles.burn_in` HLS variant prepends an AIGC cue (`{\an7}<label>` plus generator/provider/content id) to every rendered segment window. This covers HLS only and requires the external ffmpeg renderer.

## Recordings, captures, and voice AI

- Capture artifacts and recording metadata include the stream's `aigc` state at creation: `GET /api/v1/captures` artifacts and their `aigc` field, and the `.liveforge.json` sidecar of each recording.
- `voiceai.aigc_notice` adds an opening AI notice to bridged calls:

```yaml
voiceai:
  aigc_notice:
    enabled: true
    text: "This call is handled by an AI assistant."
    audio: "./notices/ai-notice.wav"
```

When enabled, the backend `start` message carries `aigc_notice` text (single line, up to 512 bytes), and the optional WAV (16-bit mono PCM at 8 kHz, up to 30 seconds, for example a file produced by voice recording) is encoded with the call codec and played to the caller before the backend is dialed. Frames are paced at 20 ms and retried up to two seconds when the gateway playback queue is full. `GET /api/v1/voiceai/status` reports `aigc_notice_enabled` and `aigc_notices`.

## Events and permissions

- `EventAIGC` is emitted on publish-parameter declarations, API declarations and deletions, and inbound label changes; `notify` maps it to `on_aigc`. The event carries `aigc_state` and `aigc_change` (`publish`, `api`, `inbound`) in `Extra`.
- `aigc:write` is audited and granted to operator and admin roles; reads use `server:read` and `streams:read`.

## Verification

```bash
go test ./pkg/sei ./core -run 'TestAppendUserDataSEI|TestFindUserDataSEI|TestAIGC|TestSetAIGC' -count=1
go test ./module/aigc ./module/httpstream -run 'TestParsePublishParams|TestAIGC|TestHLSPlaylistEmitsProgramDateTime|TestBuildHLSMasterPlaylistAIGCSessionData|TestTimedEventsBetweenIncludesAIGCEmsg' -count=1
go test ./module/voiceai -run 'TestLoadNoticeWAV|TestBridgeSendsAIGCNotice' -count=1
```

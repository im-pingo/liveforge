# AIGC Labeling

The optional `aigc` module adds stream-level labels for AI-generated content. A label can be declared by the publisher through publish parameters or by an operator through the management API; `core.Stream` then injects it as an implicit H.264/H.265 SEI `user_data_unregistered` message on keyframes, and the HTTP streaming layer mirrors the label into HLS and fMP4 manifests. Labels published by a broadcaster are parsed from keyframe SEI, exposed on stream state, and forwarded to events.

Declarations can optionally carry a regulatory disclosure template and explicit disclosure text, and can be exported in two metadata layouts: the native `liveforge` envelope or the seven-field `gb45438` `AIGC` object shaped after GB 45438-2025 Appendix E. Inbound detection parses LiveForge envelopes, GB 45438 `AIGC` documents published under any user-data UUID, and the presence of a C2PA manifest store in keyframe SEI.

The module never decodes media and never changes how frames are delivered. Explicit burn-in text reuses the existing HLS burn-in renderer, and voice AI calls can play an opening AI notice. LiveForge does not generate, sign, or validate C2PA manifests; it only reports that one was present in the publisher's SEI. The GB 45438 export is a metadata layout shaped after the standard's Appendix E, not a compliance certification: the standard text has not been verified against this implementation, so confirm field semantics, allowed `Label` values, and length limits against the official text before relying on it for a regulated deployment.

## Configuration

```yaml
aigc:
  enabled: true
  stream_pattern: "*"
  implicit_sei: true
  sei_interval: 2s
  publish_params: true
  format: liveforge
```

| Setting | Reload | Notes |
| --- | --- | --- |
| `aigc.enabled` | restart | Registers the module and its endpoints. |
| `aigc.stream_pattern` | hot | Glob matched against the complete stream key. Default `*`. |
| `aigc.implicit_sei` | hot | Inject the declared label into keyframe SEI. Default true. |
| `aigc.sei_interval` | hot | Minimum interval between injected keyframes, 100ms–1m. Default 2s. |
| `aigc.publish_params` | hot | Accept declarations from publish parameters. Default true. |
| `aigc.format` | hot | Metadata layout for declarations: `liveforge` (default) or `gb45438`. Any other value is rejected on load/reload. |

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
| `aigc_template` | Disclosure preset identifier (see [Disclosure templates](#disclosure-templates)). Fills `label` and `disclosure` when those are empty; an unknown identifier is ignored on publish parameters. |
| `aigc_disclosure` | Explicit disclosure text shown in the burn-in overlay, HLS metadata, and webhook state, bounded to 256 bytes. |
| `aigc_content_producer` | GB 45438 `ContentProducer` override, bounded to 256 bytes. |
| `aigc_produce_id` | GB 45438 `ProduceID` override, bounded to 256 bytes. |
| `aigc_reserved_code1` | GB 45438 `ReservedCode1`, bounded to 256 bytes. |
| `aigc_content_propagator` | GB 45438 `ContentPropagator`, bounded to 256 bytes. |
| `aigc_propagate_id` | GB 45438 `PropagateID`, bounded to 256 bytes. |
| `aigc_reserved_code2` | GB 45438 `ReservedCode2`, bounded to 256 bytes. |

The `aigc_*` fields alone also form a declaration. Example RTMP URL:

```
rtmp://server/live/ai-demo?key=secret&aigc=1&aigc_label=AI%20generated&aigc_generator=video-model&aigc_provider=example
```

The declaration is bound to the publishing generation: when that publisher stops, `EventPublishStop` clears the label so a replacement publisher does not inherit it.

Management API (requires `aigc.enabled`):

| Method and path | Permission | Behavior |
| --- | --- | --- |
| `GET /api/v1/aigc/status` | `server:read` | Configuration (including `format`), declared/inbound/C2PA stream counts, injected total, and stream states. |
| `GET /api/v1/aigc/templates` | `server:read` | Available disclosure templates. |
| `GET /api/v1/aigc/streams` | `streams:read` | Streams carrying AIGC state. |
| `GET /api/v1/aigc/streams/{stream_key}` | `streams:read` | One stream's state. |
| `PUT /api/v1/aigc/streams/{stream_key}` | `aigc:write` | Declare or replace the label. Audited. |
| `DELETE /api/v1/aigc/streams/{stream_key}` | `aigc:write` | Clear the declaration. Audited. |

`PUT` body (all fields optional, unknown fields rejected, body capped at 4 KiB):

```json
{
  "label": "AI generated",
  "generator": "video-model",
  "provider": "example",
  "content_id": "ep-42",
  "template": "eu-ai-act-art50",
  "disclosure": "This content has been artificially generated.",
  "gb45438": {"ContentProducer": "example", "ProduceID": "ep-42"}
}
```

An unknown `template` returns `400` with `{"error": "unknown AIGC template"}`. `aigc:write` belongs to the operator and admin roles. Responses use `Cache-Control: no-store` and look like:

```json
{"stream_key": "live/ai-demo", "aigc": {"declared": {"label": "AI-generated", "template": "eu-ai-act-art50", "disclosure": "This content has been artificially generated or manipulated."}, "declared_by": "api", "declared_at": "2026-12-23T12:00:00Z", "format": "liveforge", "implicit": true, "injected": 3, "last_injected_dts_ms": 4000}}
```

The stream API (`GET /api/v1/streams`) also includes `aigc` when the stream has AIGC state.

## Disclosure templates

`GET /api/v1/aigc/templates` returns the preset list:

```json
{"templates": [{"id": "eu-ai-act-art50", "regulation": "EU AI Act Article 50", "description": "Preset label and explicit disclosure wording for transparency obligations on synthetic content. A starting point for operators, not a compliance guarantee; review the wording for your content and jurisdiction.", "label": "AI-generated", "disclosure": "This content has been artificially generated or manipulated."}]}
```

`eu-ai-act-art50` preset values are starting points for EU AI Act Article 50 transparency wording. Applying a template sets `template` to its canonical identifier and fills `label` (default `AI-generated`) and `disclosure` only when those fields are empty; explicit operator values always win. Templates are not a compliance guarantee. The template identifier, label, and disclosure are included in the SEI envelope, stream state, HLS metadata, fMP4 `emsg` payload, and burn-in overlay.

## Implicit SEI

When a declaration is active and `implicit_sei` is true, keyframes are checked against `sei_interval` and, when due, the stream clones the frame payload with an appended H.264 SEI (NAL type 6) or H.265 prefix SEI (NAL type 39) `user_data_unregistered` message. Sequence headers and non-keyframes are never touched, the caller's payload is not mutated, and a frame that already carries the LiveForge AIGC UUID is left alone.

The SEI UUID is the ASCII bytes `liveforgeAIGC` followed by `00 00 01`. With the `liveforge` format (default) its payload is a bounded JSON envelope:

```json
{"v": 1, "label": "AI generated", "generator": "video-model", "provider": "example", "content_id": "ep-42", "template": "eu-ai-act-art50", "disclosure": "This content has been artificially generated."}
```

With `format: gb45438` the same UUID carries the seven-field `AIGC` object described in [GB 45438 export](#gb-45438-export) instead.

Because injection happens at the stream write path, the same SEI reaches every remuxer: HTTP-FLV, HLS, DASH, fMP4, WebRTC, and RTSP/SRT outputs. An inbound keyframe SEI is parsed before injection; see [Inbound detection](#inbound-detection).

## GB 45438 export

`format: gb45438` switches every declaration export to a JSON object with a single `AIGC` member shaped after GB 45438-2025 Appendix E:

```json
{"AIGC": {"Label": "AI合成", "ContentProducer": "Acme Studio", "ProduceID": "p-9", "ReservedCode1": "", "ContentPropagator": "", "PropagateID": "", "ReservedCode2": ""}}
```

All seven fields are always emitted, including empty ones. Values are bounded to 256 bytes. Overrides in `gb45438` win field by field; otherwise `Label` comes from `label` (default `AIGC`), `ContentProducer` from `provider` then `generator`, `ProduceID` from `content_id`, and the propagation and reserved fields stay empty unless set.

Where the document appears:

- the injected keyframe SEI payload (under `liveforgeAIGC` UUID);
- fMP4 `emsg` events with scheme `urn:liveforge:aigc:gb45438:2025` and the seven-field document as `data` (`value` is the derived `Label`);
- HLS `#EXT-X-DATERANGE` attributes and `#EXT-X-SESSION-DATA` entries listed below;
- recording `.liveforge.json` sidecars and capture artifacts as a top-level `AIGC` member beside `aigc`.

LiveForge does not validate `Label` against an enumerated list because the standard text has not been verified; operators are responsible for supplying allowed values.

## Inbound detection

On each keyframe the stream parses the publisher's SEI before injection:

- A `liveforgeAIGC` UUID payload is parsed as a LiveForge envelope (`format: liveforge`) or as a GB 45438 `AIGC` document (`format: gb45438`).
- Other `user_data_unregistered` messages are scanned for a GB 45438 `AIGC` document with at least one non-empty field; a match marks the label as `gb45438`.
- A C2PA manifest store is detected by the standard C2PA UUID `c2pa` + `00 11 00 10 80 00 00 aa 00 38 9b 71`. Only presence is recorded; the manifest is not parsed or validated.

Parsed labels are exposed as `inbound` (with `inbound_at`, `inbound_dts_ms`, and `inbound_format`) on stream state and trigger `EventAIGC`, mapped by `notify` to the `on_aigc` webhook; repeated identical labels are suppressed. C2PA presence is exposed as `inbound_c2pa` (with `inbound_c2pa_at` and `inbound_c2pa_dts_ms`) and triggers `EventAIGC` once with `aigc_change: "c2pa"`. `GET /api/v1/aigc/status` reports `c2pa_streams`.

## HLS, fMP4, and explicit labels

- **HLS media playlist**: live TS HLS and LL-HLS playlists include `#EXT-X-PROGRAM-DATE-TIME` before each segment (LL-HLS also marks the in-progress segment's parts) and open-ended `#EXT-X-DATERANGE` tags after `#EXT-X-MEDIA-SEQUENCE` for the declared and inbound labels; timed metadata events and subtitle cues add `com.liveforge.metadata` and `com.liveforge.subtitle` date ranges beside them (see [timed metadata](timed-metadata.md) and [HLS subtitles](hls-subtitles.md)). AIGC tags: `ID="liveforge-aigc-declared-<unixms>"` (or `liveforge-aigc-inbound-<unixms>`), `CLASS="com.liveforge.aigc"`, `START-DATE`, `X-LIVEFORGE-AIGC-FORMAT`, `X-LIVEFORGE-AIGC-SOURCE`, `X-LIVEFORGE-AIGC-LABEL`, and optional `X-LIVEFORGE-AIGC-GENERATOR`, `-PROVIDER`, `-CONTENT-ID`, `-TEMPLATE`, `-DISCLOSURE`, `-DECLARED-BY`. In `gb45438` format the tag always adds `X-LIVEFORGE-AIGC-CONTENT-PRODUCER`, `-PRODUCE-ID`, `-RESERVED-CODE-1`, `-CONTENT-PROPAGATOR`, `-PROPAGATE-ID`, and `-RESERVED-CODE-2`, and `X-LIVEFORGE-AIGC-LABEL` carries the derived GB `Label`. Quoted values strip quotes, backslashes, and control characters and are capped at 256 bytes.
- **HLS master playlist**: `#EXT-X-SESSION-DATA` entries `com.liveforge.aigc.<label|source|format|generator|provider|content-id|template|disclosure>` describe the effective label; `gb45438` format adds `com.liveforge.aigc.gb45438.<Label|ContentProducer|ProduceID|ReservedCode1|ContentPropagator|PropagateID|ReservedCode2>`.
- **fMP4**: `emsg` events with scheme `urn:liveforge:aigc:2026` (JSON `data` with `label`, `generator`, `provider`, `content_id`, `template`, `disclosure`, `source`) or, in `gb45438` format, scheme `urn:liveforge:aigc:gb45438:2025` with the seven-field document as `data`. Events are emitted for labels whose injected or inbound DTS falls inside the requested window, in LL-HLS parts and `/{app}/{key}.mp4` fragments.
- **Explicit label (burn-in)**: the existing `http_stream.subtitles.burn_in` HLS variant prepends an AIGC cue (`{\an7}<label>` plus generator/provider/content id, or `ContentProducer`/`ProduceID` in `gb45438` format) to every rendered segment window, with the declaration's `disclosure` text on a second line when set. This covers HLS only and requires the external ffmpeg renderer.

## Recordings, captures, and voice AI

- Capture artifacts and recording metadata include the stream's `aigc` state at creation: `GET /api/v1/captures` artifacts and their `aigc` field, and the `.liveforge.json` sidecar of each recording. When the effective label uses `gb45438`, both also carry the seven-field document as a top-level `AIGC` member.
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

- `EventAIGC` is emitted on publish-parameter declarations, API declarations and deletions, inbound label changes, and the first C2PA manifest sighting; `notify` maps it to `on_aigc`. The event carries `aigc_state` and `aigc_change` (`publish`, `api`, `inbound`, `c2pa`) in `Extra`.
- `aigc:write` is audited and granted to operator and admin roles; reads use `server:read` and `streams:read`.

## Verification

```bash
go test ./pkg/sei ./core -run 'TestAppendUserDataSEI|TestFindUserDataSEI|TestAIGC|TestSetAIGC' -count=1
go test ./module/aigc ./module/httpstream -run 'TestParsePublishParams|TestAIGC|TestApplyTemplate|TestPublishHookUsesConfiguredFormat|TestHLSPlaylistEmitsProgramDateTime|TestBuildHLSMasterPlaylistAIGCSessionData|TestTimedEventsBetweenIncludesAIGCEmsg|TestTimedEventsBetweenGB45438Emsg|TestHLSDateRangesGB45438' -count=1
go test ./module/record ./module/capture -run 'TestRecordSessionExportsGB45438Metadata|TestStoreSetAIGCExportsGB45438Document|TestCaptureArtifactCopiesGB45438Document' -count=1
go test ./module/voiceai -run 'TestLoadNoticeWAV|TestBridgeSendsAIGCNotice' -count=1
```

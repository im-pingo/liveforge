# fMP4 Timed Metadata (emsg)

The optional `http_stream.metadata` feature delivers externally produced events
to fMP4 players as ISO BMFF `emsg` boxes. LiveForge does not run a model or
interpret the payload: an analysis backend posts events, and the server places
them ahead of the segment that covers the event time. H.264 SEI NAL units are
also preserved when the server remuxes fMP4, so camera-side metadata survives.

## Endpoints

| Endpoint | Purpose |
| --- | --- |
| `POST /api/v1/metadata/{stream_key}` | Append events (`metadata:write`) |
| `DELETE /api/v1/metadata/{stream_key}` | Clear retained events (`metadata:write`) |
| `GET /api/v1/metadata/{stream_key}` | Inspect retained events (`streams:read`) |

`metadata:write` is granted to operators and admins. Viewer roles can list
retained events but cannot inject them.

## Configuration

```yaml
http_stream:
  metadata:
    enabled: true
    max_events: 256
    max_event_bytes: 4096
    max_events_per_request: 32
    bridge:
      enabled: false
      stream_pattern: ""
      event_types: []
```

- `enabled` gates the management endpoints. Retained events still flow to
  segmenters that were created while the feature was enabled, so disable it
  after draining or clear the stream explicitly.
- `max_events` bounds each stream's event ring; the oldest events are dropped
  first. Events also expire five minutes after they were posted.
- `max_event_bytes` bounds one event's `data`; `max_events_per_request` bounds
  one request.
- `bridge.enabled` requires `enabled`; when set, analysis result events are
  turned into metadata events automatically (see below).
- Up to 1024 stream tracks are retained in memory. Events reset when a new
  publisher generation starts and are removed when the stream is destroyed.

## Posting events

```bash
curl -sS -X POST \
  -H "Authorization: Bearer $LIVEFORGE_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "events": [
      {
        "time_ms": 12000,
        "duration_ms": 500,
        "scheme_id_uri": "urn:liveforge:ai",
        "value": "detection",
        "data": {"label": "person", "score": 0.97, "box": [0.2, 0.3, 0.4, 0.5]}
      }
    ]
  }' \
  "http://127.0.0.1:8090/api/v1/metadata/live/camera1"
```

The response reports how many events were accepted and the current retained
total:

```json
{"accepted": 1, "total": 1}
```

Event times are in the stream's media DTS domain in milliseconds. This is the
same `dts_ms` value an `analyze` backend receives, so analysis results can be
posted back without translation. `data` is arbitrary JSON and is written to the
box byte-for-byte; players receive it as `message_data`. `scheme_id_uri`
defaults to `urn:liveforge:metadata`; `id` is assigned monotonically when zero.

## Analysis bridge

Instead of (or in addition to) posting events, the opt-in
`http_stream.metadata.bridge` converts `core.EventAnalysisResult` events — the
results produced by `analyze` backends — into timed metadata:

```yaml
http_stream:
  metadata:
    enabled: true
    bridge:
      enabled: true
      stream_pattern: "live/*"
      event_types: ["scene", "highlight"]
```

- `stream_pattern` is a glob matched against the stream key; empty or `*`
  matches every stream. Patterns over 256 bytes or syntactically invalid are
  rejected at validation.
- `event_types` filters by analysis event `type` (case-insensitive, trimmed;
  at most 64 entries). An empty list accepts every type.
- Each accepted event becomes one metadata event with scheme
  `urn:liveforge:analysis`, `value` = lowercased type (bounded to 256 bytes),
  `time_ms` = `start_ms`, and `duration_ms` = `end_ms - start_ms` clamped to
  ten minutes (zero when non-positive). Events with a blank type or a negative
  `start_ms` are skipped.
- `data` is a compact JSON object: `type` always; `text` when non-empty;
  `confidence` when non-zero; `labels` when non-empty; and `data` when the
  analysis event carries one. Text, labels, and strings nested in `data` are
  redacted by the `privacy` module when loaded.
- Payloads are fitted within `max_event_bytes` by dropping `data` first, then
  `labels`, then shrinking `text` on a UTF-8 boundary. An event that still does
  not fit is skipped.
- Accepted events are stored in the same bounded registry as posted events and
  emitted on `core.EventMetadata` synchronously, so `emsg` boxes, playlist
  `EXT-X-DATERANGE` tags, the metadata API, and the WebRTC DataChannel all see
  them.

The bridge is disabled by default.

## Delivery

- **LL-HLS with `http_stream.llhls.container: fmp4`** — each part carries the
  `emsg` boxes for events inside that part's time window, giving part-level
  latency. TS parts carry no `emsg`; use the WebVTT subtitle rendition instead.
- **`GET /{app}/{key}.mp4`** — the continuous fMP4 output prefixes each
  fragment with the events for its window. Timestamps are rebased with the
  media, so events line up with the player's timeline.
- **Plain HLS (`/{app}/{key}.m3u8`) is MPEG-TS** and has no `emsg` support.
  Text results should use `http_stream.subtitles`; see
  [HLS WebVTT subtitles](hls-subtitles.md). Both live TS HLS and LL-HLS
  playlists carry a `CLASS="com.liveforge.metadata"` `EXT-X-DATERANGE` for
  every retained event overlapping the playlist window, aligned with
  `EXT-X-PROGRAM-DATE-TIME`: `ID="liveforge-metadata-<id>"`, `START-DATE`,
  optional `END-DATE`/`DURATION`, and `X-LIVEFORGE-SCHEME`,
  `X-LIVEFORGE-VALUE`, `X-LIVEFORGE-TIME-MS`, optional
  `X-LIVEFORGE-DURATION-MS`, and `X-LIVEFORGE-DATA` (hex-encoded `data` when
  it is at most 256 bytes). LL-HLS playlists emit
  `EXT-X-PROGRAM-DATE-TIME` for each completed segment and for the
  in-progress segment's parts.
- **SEI** — H.264 SEI NAL units are retained in fMP4 samples. H.265 prefix and
  suffix SEI are retained because only VPS/SPS/PPS are stripped. SEI is in-band
  and visible to native players and recording tools, but browsers do not expose
  it to JavaScript reliably; prefer `emsg` for browser overlays.

Events whose time has already passed the live window are dropped. A player that
joins after the segment was published will not see those events, so clients
should treat `emsg` as live-only metadata.

## Playback notes

- Shaka Player surfaces `emsg` through its `emsg` event.
- hls.js exposes in-band event data depending on the transmuxer path; keep
  payloads small and JSON-shaped.
- Native Safari HLS does not expose `emsg` to applications.
- Event payloads are not validated as JSON beyond syntax; consumers should
  parse defensively and bound their own rendering work.
- Bridge payloads use scheme `urn:liveforge:analysis`; filter on `value`
  (= analysis event type) to distinguish them from posted events.

## Verification

```bash
CGO_ENABLED=0 go test ./module/httpstream -run 'Metadata|Emsg|DateRange' -count=1
CGO_ENABLED=0 go test ./pkg/muxer/fmp4 -run 'Emsg' -count=1
```

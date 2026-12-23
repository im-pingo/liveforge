# HLS WebVTT Subtitles

The optional `http_stream.subtitles` feature turns externally produced cues
into a WebVTT rendition advertised by an HLS master playlist. LiveForge does not
run ASR or a model: an analysis backend posts timed cues, and the server stores
and segments them.

## Endpoints

| Endpoint | Purpose |
| --- | --- |
| `GET /{app}/{key}/master.m3u8` | Single-variant master playlist; includes the subtitle rendition when enabled |
| `GET /{app}/{key}.m3u8` | Existing HLS or LL-HLS media playlist |
| `GET /{app}/{key}/subtitles.m3u8` | WebVTT media playlist mirroring the segment window |
| `GET /{app}/{key}/subtitles/{seq}.vtt` | One WebVTT segment |
| `POST /api/v1/subtitles/{stream_key}` | Append cues (`subtitles:write`) |
| `DELETE /api/v1/subtitles/{stream_key}` | Clear cues (`subtitles:write`) |
| `GET /api/v1/subtitles/{stream_key}` | Inspect retained cues (`streams:read`) |

`subtitles:write` is granted to operators and admins. Viewer roles can read
retained cues but cannot inject them.

## Configuration

```yaml
http_stream:
  subtitles:
    enabled: true
    max_cues: 512
    max_text_bytes: 2048
    max_cues_per_request: 32
```

- `enabled` gates both the rendition and the management endpoints. It is hot.
- `max_cues` bounds each stream's cue ring; the oldest cues are dropped first.
- `max_text_bytes` bounds one cue; `max_cues_per_request` bounds one request.
- A cue may span at most ten minutes. Text is normalized (CRLF to LF, control
  characters removed) and HTML-sensitive characters are escaped in WebVTT.
- Up to 1024 stream tracks are retained in memory. Cues reset when a new
  publisher generation starts and are removed when the stream is destroyed.

## Posting cues

```bash
curl -sS -X POST \
  -H "Authorization: Bearer $LIVEFORGE_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "cues": [
      {"start_ms": 12000, "end_ms": 14500, "text": "Welcome to the stream."}
    ]
  }' \
  "http://127.0.0.1:8090/api/v1/subtitles/live/camera1"
```

The response reports how many cues were accepted and the current retained total:

```json
{"accepted": 1, "total": 1}
```

Cue times are in the stream's media DTS domain in milliseconds. This is the
same `dts_ms` value an `analyze` backend receives, so an analysis result can be
posted back without translation. Cues are clipped to each media segment and
rebased to the segment start when the WebVTT body is generated.

A cue may arrive slightly after its media segment was published. The subtitle
playlist is regenerated from retained cues on every request, so late cues
appear in the current window. Cues whose segments have already left the window
are not playable.

## Playback

Use the master playlist so the player discovers the subtitle rendition:

```bash
ffplay "http://127.0.0.1:8080/live/camera1/master.m3u8"
```

The master advertises a single media-playlist variant. `BANDWIDTH` uses the
current stream bitrate estimate (or `1` when the estimate is unavailable). The
subtitle rendition uses:

```m3u8
#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="subs",NAME="Subtitles",DEFAULT=YES,AUTOSELECT=YES,FORCED=NO,LANGUAGE="und",URI="subtitles.m3u8"
#EXT-X-STREAM-INF:BANDWIDTH=2000000,SUBTITLES="subs"
../camera1.m3u8
```

The subtitle playlist mirrors the active segment window, whether standard HLS
or LL-HLS. LL-HLS subtitles cover completed full segments; partial segments are
not subtitled. Subtitle segments use the same media sequence numbers as the
media playlist so clients pair them by position.

Live TS HLS and LL-HLS media playlists also emit a
`CLASS="com.liveforge.subtitle"` `EXT-X-DATERANGE` for every retained cue that
overlaps the playlist window, aligned with the playlist's
`EXT-X-PROGRAM-DATE-TIME` anchor: `ID="liveforge-subtitle-<start>-<hash>"`
(stable for the same start, end, and text), `START-DATE`, `END-DATE`,
`DURATION`, `X-LIVEFORGE-TEXT`, `X-LIVEFORGE-START-MS`, and
`X-LIVEFORGE-END-MS`. This lets a player render captions directly from the
media playlist without loading the WebVTT rendition.

## Errors and limits

| Status | Meaning |
| --- | --- |
| `400` | Missing stream key, invalid JSON, or an invalid cue |
| `403` | Publisher or subscriber authorization rejected the stream |
| `404` | Stream or subtitle segment not found, or subtitles disabled |
| `409` | Stream is not publishing |
| `429` | Per-IP request limit exceeded |
| `503` | Subtitles are disabled, or the initial media segment is not ready |

The ingest body is capped at the larger of 64 KiB and
`max_cues_per_request × (max_text_bytes + 64)`, never above 1 MiB.

## Notes

- This endpoint produces a separate `TYPE=SUBTITLES` rendition. Client-side
  overlay reads that rendition; burned-in frames are produced separately by
  `http_stream.subtitles.burn_in` (see
  [burned-in subtitles](burned-subtitles.md)).
- The master playlist is available whenever `http_stream` is enabled; the
  subtitle rendition is advertised only while `http_stream.subtitles.enabled`
  is true.
- Cue text is stored in memory only. A restart clears cues; persisted
  transcript storage is a separate milestone.

# HLS WebVTT Subtitles

The optional `http_stream.subtitles` feature turns externally produced cues
into a WebVTT rendition advertised by an HLS master playlist. LiveForge does not
run ASR or a model: an analysis backend posts timed cues, and the server stores
and segments them.

## Endpoints

| Endpoint | Purpose |
| --- | --- |
| `GET /{app}/{key}/master.m3u8` | Single-variant master playlist; includes one subtitle rendition per language when enabled |
| `GET /{app}/{key}.m3u8` | Existing HLS or LL-HLS media playlist |
| `GET /{app}/{key}/subtitles.m3u8` | WebVTT media playlist for the legacy `und` track |
| `GET /{app}/{key}/subtitles/{lang}.m3u8` | WebVTT media playlist for one language track |
| `GET /{app}/{key}/subtitles/{seq}.vtt` | One WebVTT segment for the `und` track |
| `GET /{app}/{key}/subtitles/{lang}/{seq}.vtt` | One WebVTT segment for one language track |
| `POST /api/v1/subtitles/{stream_key}` | Append cues with an optional `language` (`subtitles:write`) |
| `DELETE /api/v1/subtitles/{stream_key}` | Clear one language (`?language=`) or every track (`subtitles:write`) |
| `GET /api/v1/subtitles/{stream_key}` | Inspect retained cues and tracked languages (`?language=`, `streams:read`) |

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
    max_languages: 8
    bridge:
      enabled: false
      stream_pattern: ""
```

- `enabled` gates both the rendition and the management endpoints. It is hot.
- `max_cues` bounds each language's cue ring; the oldest cues are dropped first.
- `max_text_bytes` bounds one cue; `max_cues_per_request` bounds one request.
- `max_languages` (1–64, default 8) bounds how many language tracks a stream may
  keep. Existing languages keep accepting cues at the limit; a new language is
  rejected with HTTP 422.
- `bridge.enabled` requires `enabled`; when set, finalized transcript segments
  are copied into per-language cue tracks automatically (see below).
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
    "language": "ja",
    "cues": [
      {"start_ms": 12000, "end_ms": 14500, "text": "ストリームへようこそ。"}
    ]
  }' \
  "http://127.0.0.1:8090/api/v1/subtitles/live/camera1"
```

The response reports the canonical language, how many cues were accepted, and
the current retained total for that language:

```json
{"language": "ja", "accepted": 1, "total": 1}
```

`language` is an optional BCP-47-like tag (`en`, `ja`, `pt-BR`, `zh-Hans`...)
that is canonicalized to lowercase language, TitleCase scripts, and uppercase
regions. An absent or blank tag maps to `und`, the legacy default track.
`GET /api/v1/subtitles/{stream_key}` returns `stream_key`, `language`,
`languages`, and `cues`; without `?language=` it returns the default track
(`und` when present, otherwise the lexically first language).
`DELETE /api/v1/subtitles/{stream_key}?language=ja` clears one track; without
`language` it clears every track.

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
current stream bitrate estimate (or `1` when the estimate is unavailable).
Every tracked language gets its own rendition; the default track is `und` when
present, otherwise the lexically first language. Before any cue is posted the
master advertises the `und` placeholder:

```m3u8
#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="subs",NAME="Subtitles",DEFAULT=YES,AUTOSELECT=YES,FORCED=NO,LANGUAGE="und",URI="subtitles.m3u8"
#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="subs",NAME="ja",DEFAULT=NO,AUTOSELECT=YES,FORCED=NO,LANGUAGE="ja",URI="subtitles/ja.m3u8"
#EXT-X-STREAM-INF:BANDWIDTH=2000000,SUBTITLES="subs"
../camera1.m3u8
```

The subtitle playlist mirrors the active segment window, whether standard HLS
or LL-HLS, and includes `EXT-X-PROGRAM-DATE-TIME` for each segment. LL-HLS
subtitles cover completed full segments; partial segments are not subtitled.
Subtitle segments use the same media sequence numbers as the media playlist so
clients pair them by position; language segments live at
`subtitles/<lang>/<seq>.vtt` and the `und` track keeps the legacy
`subtitles/<seq>.vtt` path.

Live TS HLS and LL-HLS media playlists also emit a
`CLASS="com.liveforge.subtitle"` `EXT-X-DATERANGE` for every retained cue that
overlaps the playlist window, aligned with the playlist's
`EXT-X-PROGRAM-DATE-TIME` anchor: `ID="liveforge-subtitle-<start>-<hash>"`
(stable for the same language, start, end, and text), `START-DATE`, `END-DATE`,
`DURATION`, `X-LIVEFORGE-TEXT`, `X-LIVEFORGE-START-MS`,
`X-LIVEFORGE-END-MS`, and `X-LIVEFORGE-LANGUAGE`. This lets a player render
captions directly from the media playlist without loading the WebVTT rendition.

In the console, Preview loads `GET /api/v1/subtitles/{stream_key}` after
opening a stream. When the response lists languages, the HLS player switches
to the stream's `master.m3u8` playlist (restarting HLS if playback already
started on the media playlist) and shows a subtitle track selector. The
selector starts at `Subtitles off`; choosing a language applies it through
hls.js subtitle tracks or native `video.textTracks`, and the choice survives
protocol switches back to HLS. Streams without subtitle languages, and
non-HLS protocols, keep the selector hidden.

## Transcript bridge

Finalized transcript segments can populate the subtitle tracks without a
separate POST. Enable the bridge alongside subtitles:

```yaml
http_stream:
  subtitles:
    enabled: true
    bridge:
      enabled: true
      stream_pattern: "live/*"
transcript:
  enabled: true
```

On every accepted transcript batch (from `analyze` `transcript` events or
`POST /api/v1/transcripts/{stream_key}`), segments whose stream matches
`stream_pattern` (empty or `*` matches all; validated as a glob) are appended to
the track for their canonicalized language (`und` when the language is absent
or invalid). Text is normalized and bounded by `max_text_bytes`, redacted by
the `privacy` module when loaded, and invalid spans (negative start, non-positive
duration, or longer than ten minutes) are skipped. Languages beyond
`max_languages` are ignored while existing languages keep accepting cues. This
bridge is disabled by default and runs asynchronously on the event bus.

For a runnable producer of `transcript` events, the `examples/ai-backends`
Compose stack includes an ASR backend (`mock` or Whisper-compatible) that
turns audio-only `pcm16k` analysis windows into transcript segments; with the
bridge enabled in `liveforge.example.yaml`, subtitles appear without a
separate POST. See [AI backend examples](ai-backend-examples.md).

## Errors and limits

| Status | Meaning |
| --- | --- |
| `400` | Missing stream key, invalid JSON, invalid language tag, or an invalid cue |
| `403` | Publisher or subscriber authorization rejected the stream |
| `404` | Stream or subtitle segment not found, or subtitles disabled |
| `409` | Stream is not publishing |
| `422` | The stream already tracks `max_languages` languages |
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
- Dub audio renditions (`http_stream.dubs`) are separate `TYPE=AUDIO`
  renditions; see [dub audio renditions](dub-audio-renditions.md).

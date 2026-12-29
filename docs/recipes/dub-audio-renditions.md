# Dub Audio Renditions

The optional `http_stream.dubs` feature publishes alternate-language audio
dubs as HLS `EXT-X-MEDIA TYPE=AUDIO` renditions next to the primary stream. A
dubbing backend publishes each language as a companion stream named
`<key><suffix><language>` (for example `live/cam1@dub-ja`); LiveForge mirrors
its completed segments, aligns their timestamps to the primary stream's
program-time anchor, and advertises them in the master playlist so players can
switch audio tracks.

## Endpoints

| Endpoint | Purpose |
| --- | --- |
| `GET /{app}/{key}/master.m3u8` | Adds `EXT-X-MEDIA TYPE=AUDIO` entries and `AUDIO="audio"` on the primary variant |
| `GET /{app}/{key}/dub/{lang}.m3u8` | Audio rendition media playlist for one language |
| `GET /{app}/{key}/dub/{lang}/init.mp4` | fMP4 initialization segment (LL-HLS `fmp4` container only) |
| `GET /{app}/{key}/dub/{lang}/{seq}.m4s` | fMP4 media segment (LL-HLS `fmp4` container) |
| `GET /{app}/{key}/dub/{lang}/{seq}.ts` | MPEG-TS media segment (LL-HLS `ts` or plain HLS) |

All endpoints use subscriber authorization for the primary stream and return
`404` when dubs are disabled, the primary stream or companion stream does not
exist or is not publishing, or the language tag is not canonical.

## Configuration

```yaml
http_stream:
  dubs:
    enabled: true
    suffix: "@dub-"
    max_renditions: 8
```

- `enabled` turns discovery, master playlist entries, and endpoints on. It is
  hot-reloadable.
- `suffix` joins the primary stream key to the companion language tag; it must
  be 1–32 printable ASCII characters without `/`. Every raw suffix must start
  with it, and the remainder must be a canonical, non-`und` BCP-47-like tag
  (lowercase language, TitleCase scripts, uppercase regions), so
  `live/cam1@dub-JA` is ignored while `live/cam1@dub-ja` is a `ja` rendition.
- `max_renditions` (1–32, default 8) caps how many languages a stream can
  advertise; extra languages are dropped after lexical sorting.

## Publishing a dub companion

Publish the companion like any other stream, using the primary key plus the
suffix and language:

```bash
# Primary stream
ffmpeg -re -i camera.mp4 -c copy -f flv rtmp://127.0.0.1:1935/live/cam1

# Japanese dub companion (publishing makes it discoverable)
ffmpeg -re -i camera-ja.mp4 -c:a aac -c:v copy -f flv rtmp://127.0.0.1:1935/live/cam1@dub-ja
```

Only publishing companions are advertised. A companion that exists but is not
publishing (or a disabled dubs section) leaves the master playlist unchanged.
With no companions, the master playlist advertises no audio group at all.

For a runnable end-to-end publisher, the `examples/ai-backends` Compose stack
provides `dub-backend` (TTS, `mock` or OpenAI-compatible) and `dub-publisher`,
which polls the LiveForge transcript API, schedules each dubbed segment on the
primary stream's timeline, and publishes the companion stream with an external
`ffmpeg`. Enable it with `docker compose --profile multilingual up -d --build`;
see [AI backend examples](ai-backend-examples.md).

## Playback

Once one or more companions are publishing, the master playlist gains an
`Original` rendition pointing at the primary media playlist plus one rendition
per language:

```m3u8
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio",NAME="Original",DEFAULT=YES,AUTOSELECT=YES,LANGUAGE="und",URI="../cam1.m3u8"
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio",NAME="ja",DEFAULT=NO,AUTOSELECT=YES,LANGUAGE="ja",URI="dub/ja.m3u8"
#EXT-X-STREAM-INF:BANDWIDTH=2000000,AUDIO="audio"
../cam1.m3u8
```

The dub media playlist mirrors the companion stream's completed segments:

- With `http_stream.llhls.enabled` and `container: fmp4`, the playlist uses
  `#EXT-X-VERSION:7`, `#EXT-X-MAP:URI="dub/<lang>/init.mp4"`, and `.m4s`
  segments served from the companion's LL-HLS full segments. Plain HLS falls
  back to MPEG-TS (`.ts`) segments from the companion's HLS manager.
- With `container: ts` or plain HLS, the playlist uses `#EXT-X-VERSION:3`
  and `.ts` segment URIs; `init.mp4` and `.m4s` requests return `404`.
- `EXT-X-PROGRAM-DATE-TIME` for each segment is derived from the primary
  stream's first segment (`StartDTS` + `ProgramTime`), shifted to the companion
  segment's start time, so dub audio lines up with the primary video timeline
  even when the companion started later. Without a primary anchor the
  companion's own program time is used; when neither is available the tag is
  omitted.
- Discontinuities are carried over from the companion segments.

The `Original` rendition points at `../<basename>.m3u8` relative to the master
playlist directory (nested stream keys use the last path segment). The
burned-in variant does not carry audio or subtitle attributes.

## Errors and limits

| Status | Meaning |
| --- | --- |
| `404` | Dubs disabled, primary or companion missing/not publishing, unknown language, wrong extension, missing segment, or `init.mp4` when not fMP4 |
| `503` | The companion is publishing but has not completed its first segment yet |

`init.mp4` returns `404` until the companion has at least one completed
segment. Dub playlists are rebuilt per request from the companion's retained
segment window and are not stored on disk.

## Verification

```bash
CGO_ENABLED=0 go test ./module/httpstream -run 'Dub|Master' -count=1
CGO_ENABLED=0 go test ./config -run 'Dub' -count=1
```

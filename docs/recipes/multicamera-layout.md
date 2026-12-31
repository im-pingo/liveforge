# Multi-Camera Layout Compositor

LiveForge does not composite video in-process. The reference CLI in
`examples/ai-backends/layout/layout_compositor.py` reads several live streams
with an external `ffmpeg`, combines them with a `-filter_complex` graph, and
publishes the result to LiveForge over WHIP or RTMP as a new stream. The
same stream can then be delivered as HLS, HTTP-FLV, WebRTC, or restreamed
like any other LiveForge stream.

## How it works

1. **Inputs** — give 2 to 9 live sources with repeated `--input URL`
   arguments, for example `rtmp://127.0.0.1:1935/live/cam1`,
   `http://127.0.0.1:8090/live/cam2.flv`, `rtsp://...`, or `srt://...`.
   Each input is read at its own rate; the first input (index 0) is the base
   layer for the `pip` and `switch` layouts.
2. **Fit** — every layer is converted to the output frame rate
   (`fps=<fps>`), scaled to its cell with
   `force_original_aspect_ratio=decrease`, padded to the cell with black
   bars, and given square pixels (`setsar=1`).
3. **Compose** — the layout graph joins the layers into one `[v]` video
   output at `--size` (default `1280x720`, both sides even, 128–7680) and
   `--fps` (default 30).
4. **Audio** — `--audio-input N` (default `0`) selects which input's audio
   track is mapped. The first audio stream of that input is used when it
   exists (`-map N:a:0?`), so a silent source does not stop the composite.
5. **Publish** — `ffmpeg` encodes H.264 (`libx264`, `yuv420p`, zero-latency
   tuning, `--video-bitrate` default `2500k`, GOP `fps * 2` or `--gop`) and
   sends it to the selected protocol:
   - `whip` (default): Opus 48 kHz audio (`--audio-bitrate` default `64k`)
     to `<whip-url>/<stream_key>` with `-f whip`. The ffmpeg build must
     include the WHIP muxer (`ffmpeg -hide_banner -muxers` lists `whip`);
     use RTMP when it does not.
   - `rtmp`: AAC audio (`--audio-bitrate` default `128k`) to
     `<rtmp-url>/<stream_key>` with `-f flv`.

`--token` is appended to the publish URL as `?token=<token>`: WHIP accepts it
as a query parameter or as `Authorization: Bearer <token>`, and RTMP parses
`?token=` on the stream name. Use a scoped publish token. The token is never
printed: the stats JSON and the `--dry-run` plan show `token=***`.

## Layouts

| `--layout` | Inputs | Result |
| --- | --- | --- |
| `grid` (default) | 2–9 | Grid with `ceil(sqrt(N))` columns and `ceil(N / columns)` rows |
| `hstack` | 2–9 | All inputs side by side in one row |
| `vstack` | 2–9 | All inputs stacked in one column |
| `pip` | exactly 2 | Input 1 as a picture-in-picture over input 0 |
| `switch` | 2–9 | Input 0 as base; other inputs overlaid during timed windows |

Cells are the output size divided by the column and row counts, rounded down
to even numbers; the tiled grid is then centered and padded to `--size`. A
5-input grid at `1280x720` is therefore three 426×360 columns by two rows,
padded to `1280x720`. Composite input ends when the shortest input ends
(`xstack=...:shortest=1`).

### Picture-in-picture

`pip` places input 1 in a corner of input 0:

- `--pip-width` is the overlay width as a fraction of the output width,
  between `0.1` and `0.9` (default `0.25`). The height keeps the output
  aspect ratio (at `1280x720` the default overlay is 320×180).
- `--pip-position` is `top-left`, `top-right`, `bottom-left`, or
  `bottom-right` (default `bottom-right`).
- `--margin` is the gap in pixels between the overlay and the frame edge
  (default `16`). The overlay and margin must fit inside `--size`.

### Timed switching

`switch` keeps input 0 as the base layer and overlays another input during a
window, using `overlay=...:enable='between(t,START,END)'`. Repeat
`--switch INDEX:START_MS-END_MS` once per overlay input:

- `INDEX` is the zero-based `--input` order and must be in `1..N-1`.
- `START_MS` and `END_MS` are milliseconds on the ffmpeg output timeline (the
  compositor's own clock, not the source timestamps), and `END_MS` must be
  greater than `START_MS`.
- Each input may be used by one window, and windows must not overlap.
  Windows that only touch (`0-5000` and `5000-9000`) are allowed.
- Windows are overlaid in start-time order. Outside every window the base
  input is visible.

Selecting which input is shown at a given moment is therefore a fixed
schedule known before the process starts. To change the schedule, stop the
compositor and start it again with new `--switch` values.

## Options

| Option | Environment default | Meaning |
| --- | --- | --- |
| `--stream-key` | — (required) | Target stream key, for example `live/mix` |
| `--input` | — | Live input URL; repeat 2 to 9 times |
| `--layout` | `grid` | `grid`, `hstack`, `vstack`, `pip`, or `switch` |
| `--switch` | — | `INDEX:START_MS-END_MS` window for `--layout switch`; repeat per input |
| `--size`, `--fps` | — | Output size (`1280x720`, even, 128–7680) and frame rate (`30`, 1–60) |
| `--pip-width`, `--pip-position`, `--margin` | — | Picture-in-picture width (`0.25`), corner (`bottom-right`), margin (`16`) |
| `--protocol` | `whip` | `whip` or `rtmp` |
| `--whip-url` | `LIVEFORGE_WHIP_URL` | WHIP base URL including `/webrtc/whip` |
| `--rtmp-url` | `LIVEFORGE_RTMP_URL` | RTMP base URL such as `rtmp://127.0.0.1:1935` |
| `--token` | `LIVEFORGE_TOKEN` | Publish token appended as `?token=` |
| `--video-bitrate`, `--audio-bitrate` | — | Bitrates (`2500k`; audio `64k` for WHIP, `128k` for RTMP) |
| `--audio-input` | `0` | Zero-based input index whose audio track is mapped |
| `--gop` | `0` | GOP size in frames (`0` means `fps * 2`) |
| `--dry-run` | — | Print the redacted plan without running ffmpeg |
| `--ffmpeg` | `FFMPEG_BIN` | External ffmpeg executable |

`--dry-run` validates the options and prints the planned ffmpeg command as
JSON with the token masked, without starting ffmpeg.

## Example

Grid of two cameras with audio from the first:

```bash
python3 examples/ai-backends/layout/layout_compositor.py \
  --stream-key live/mix --layout grid \
  --input rtmp://127.0.0.1:1935/live/cam1 \
  --input rtmp://127.0.0.1:1935/live/cam2 \
  --whip-url http://127.0.0.1:8443/webrtc/whip --token "$LIVEFORGE_TOKEN"
```

Picture-in-picture of a sign-language or host camera, published over RTMP:

```bash
python3 examples/ai-backends/layout/layout_compositor.py \
  --stream-key live/mix --layout pip --pip-position top-right \
  --pip-width 0.3 --margin 24 \
  --input rtmp://127.0.0.1:1935/live/stage \
  --input http://127.0.0.1:8090/live/host.flv \
  --protocol rtmp --rtmp-url rtmp://127.0.0.1:1935 --token "$LIVEFORGE_TOKEN"
```

Timed switch from the base camera to camera 2 for the first five seconds and
to camera 3 from 5 to 9 seconds:

```bash
python3 examples/ai-backends/layout/layout_compositor.py \
  --stream-key live/mix --layout switch \
  --switch 1:0-5000 --switch 2:5000-9000 \
  --input rtmp://127.0.0.1:1935/live/cam1 \
  --input rtmp://127.0.0.1:1935/live/cam2 \
  --input rtmp://127.0.0.1:1935/live/cam3 \
  --whip-url http://127.0.0.1:8443/webrtc/whip --token "$LIVEFORGE_TOKEN"
```

```bash
docker build -t liveforge-layout:local examples/ai-backends/layout
docker run --rm -e LIVEFORGE_TOKEN liveforge-layout:local \
  --stream-key live/mix --layout grid \
  --input rtmp://liveforge:1935/live/cam1 \
  --input rtmp://liveforge:1935/live/cam2 \
  --whip-url http://liveforge:8443/webrtc/whip
```

When a composite includes AI-generated sources such as an AI participant,
declare it with `aigc=1` on the publish URL (for example
`--whip-url "http://127.0.0.1:8443/webrtc/whip?aigc=1"`) or with
`PUT /api/v1/aigc/streams/{stream_key}`. See [AIGC labeling](aigc-labeling.md).

## Errors

Invalid options, sizes, switch windows, or pip geometry exit with status 2
(`error: ...` on standard error) and print nothing else. An ffmpeg start
failure or a non-zero ffmpeg exit exits with status 1 and prints the
ffmpeg status and its stderr tail. Interrupting the compositor terminates
ffmpeg and exits with status 130.

## Related

- [Vertical reframing](vertical-reframing.md): single-source vertical crops.
- [AI participant](ai-participant.md): the avatar publisher that can feed one
  of the inputs.
- [AI backend examples](ai-backend-examples.md): the reference CLIs and local
  compose stack.
- [WHIP/WHEP conformance](webrtc-whip-whep-conformance.md): WHIP routes,
  status codes, and session headers.
- [Restream](restream.md): fan-out of a finished stream to external targets.
- [AIGC labeling](aigc-labeling.md): AI-generated content declarations.

# Vertical Reframing

LiveForge does not crop or transcode video in-process. Recordings, DVR rewind
clips, snapshots, and highlight clips are produced by the external `ffmpeg`
capture backend and stored as files. The reference CLI in
`examples/ai-backends/reframe` turns such a clip into a vertical (or any other
aspect ratio) rendition with the external `ffmpeg` and `ffprobe` binaries. It
is an example tool, not part of the LiveForge binary or API.

## How it works

1. **Probe** — `ffprobe` reads the source width, height, and duration, or
   `--width` and `--height` supply the dimensions and skip probing.
2. **Focus** — the subject position is set directly with `--focus-x` and
   `--focus-y` (0..1, default centered), or with `--model-focus`: a few JPEG
   frames are extracted with `ffmpeg` and sent to an OpenAI-compatible
   `/chat/completions` endpoint, which replies with the subject position.
3. **Crop and scale** — the largest rectangle with the target aspect ratio
   that fits the source is placed around the focus point (clamped to the
   frame) and scaled to the output size with Lanczos.
4. **Encode** — `ffmpeg` encodes H.264 (`libx264`, `yuv420p`) with AAC audio
   when the source has an audio track.

A landscape source reframed to `9:16` crops the width around the focus
column; a portrait source reframed to `16:9` crops the height around the focus
row. The default output size is 1080x1920 for portrait targets, 1920x1080 for
landscape targets, and 1080x1080 for square targets; `--scale WxH` overrides
it with positive even dimensions.

## Usage

```bash
python3 examples/ai-backends/reframe/reframe_backend.py \
  --input highlight.mp4 --output vertical.mp4

python3 examples/ai-backends/reframe/reframe_backend.py \
  --input highlight.mp4 --output vertical.mp4 --aspect 9:16 \
  --model-focus --model-url http://127.0.0.1:8000/v1 --model gpt-4o-mini

python3 examples/ai-backends/reframe/reframe_backend.py \
  --input in.mp4 --output out.mp4 --width 1920 --height 1080 \
  --focus-x 0.3 --dry-run
```

| Option | Meaning |
| --- | --- |
| `--input`, `--output` | Source clip (path or URL) and output MP4 (required) |
| `--aspect W:H` | Target aspect ratio (default `9:16`) |
| `--focus-x`, `--focus-y` | Subject position 0..1 (default centered) |
| `--width`, `--height` | Source dimensions when probing is skipped |
| `--duration` | Source duration in seconds for frame sampling |
| `--scale WxH` | Output size (default from the aspect) |
| `--crf`, `--preset` | `libx264` CRF 0..51 (default 23) and preset (default `veryfast`) |
| `--frames`, `--sample-at` | Frames sampled for `--model-focus` (1..8, default 3) or explicit times in seconds |
| `--model-focus`, `--model-url`, `--model-api-key`, `--model`, `--model-timeout`, `--prompt` | Vision model focus selection |
| `--ffmpeg`, `--ffprobe` | Binary paths |
| `--dry-run` | Print the plan as JSON without encoding |

`--dry-run` prints the plan: `input`, `output`, `aspect`, `source` (width,
height, duration), `crop` (width, height, x, y), `scale` (width, height),
`filter`, `focus` (x, y, source `fixed`/`center`/`model`, confidence),
`frames_sampled`, `command`, and `dry_run`. Runtime failures print `error:
...` and exit 1; invalid arguments exit 2.

Environment variables used as option defaults: `OPENAI_BASE_URL`,
`OPENAI_API_KEY`, `OPENAI_MODEL` (default `gpt-4o-mini`), `OPENAI_TIMEOUT`
(default 30 seconds), `REFRAME_FFMPEG`, and `REFRAME_FFPROBE`. The API key is
sent only to the configured model URL and is never logged.

## From a highlight clip

The `highlight` module produces capture clips; fetch the clip content and
reframe it:

```bash
curl -sS -H "Authorization: Bearer $LIVEFORGE_TOKEN" \
  "http://127.0.0.1:8090/api/v1/highlights?stream_key=live/demo&state=ready&limit=1"

curl -sS -H "Authorization: Bearer $LIVEFORGE_TOKEN" \
  "http://127.0.0.1:8090/api/v1/captures/cap_4f7a0d9c2b8e1155/content" -o highlight.mp4

python3 examples/ai-backends/reframe/reframe_backend.py \
  --input highlight.mp4 --output vertical.mp4
```

See [automatic highlights](ai-highlights.md) for the highlight API and
[AI backend examples](ai-backend-examples.md) for the reference stack.

## Container image

The example image installs `ffmpeg` and wraps the CLI:

```bash
docker build -t liveforge-reframe:local examples/ai-backends/reframe
docker run --rm -v "$PWD:/work" liveforge-reframe:local \
  --input /work/highlight.mp4 --output /work/vertical.mp4
```

## Limitations

- The CLI is a one-shot batch tool; it has no queue, API, or progress
  reporting. Run it from your own workflow after a highlight or recording is
  ready.
- `--model-focus` expects an OpenAI-compatible chat completions endpoint that
  can read `image_url` data URLs and reply with a JSON object containing
  `focus_x` (and optionally `focus_y` and `confidence`).
- The crop is a static rectangle around one focus point per clip; the tool
  does not track a moving subject across the clip.

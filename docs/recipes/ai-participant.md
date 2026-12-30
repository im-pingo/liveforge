# AI Participant Template

An AI participant is an ordinary LiveForge publisher whose audio is
synthesized from a script and whose video is an avatar image, an avatar video
loop, or a solid color. LiveForge runs no text-to-speech or digital-human
model in-process: the reference CLI in
`examples/ai-backends/avatar/avatar_publisher.py` builds the program from a
script through the dubbing backend contract and publishes it with an external
`ffmpeg` over WHIP or RTMP. Callers can talk to the same AI through the
`voiceai` module, which bridges SIP calls to the external voice backend.

## How it works

1. **Script** — read from `--script-file` or `--text`. A plain text file has
   one utterance per non-blank line; a JSON file is
   `{"lines": ["text", {"text": "...", "voice": "name", "pause_ms": 400}]}`.
   Scripts hold at most 200 lines of up to 1024 bytes, and pauses are
   0–10000 ms (default `--pause-ms 500`). Unknown JSON fields are rejected.
2. **Speech** — each line is posted to the dubbing backend `POST /dub` as
   `{"text", "language", "voice"}` (empty `language` and `voice` are
   omitted). Every reply must be a 16-bit mono PCM WAV clip at one shared
   sample rate. The clips are joined into one program WAV with the pauses
   between lines.
3. **Video** — `--image` loops a still avatar (`-loop 1 -framerate`), `--video`
   loops a prepared avatar video (`-stream_loop -1`), and without either a
   solid `--color` source (default `0x101820`) is generated at `--size`
   (default `1280x720`) and `--fps` (default 25).
4. **Publish** — `ffmpeg` encodes H.264 (`libx264`, `yuv420p`, zero-latency
   tuning, a 2-second GOP) and sends it to the selected protocol:
   - `whip` (default): Opus 48 kHz audio to
     `<whip-url>/<stream_key>` with `-f whip`, for example
     `http://127.0.0.1:8443/webrtc/whip/live/agent`. The ffmpeg build must
     include the WHIP muxer (`ffmpeg -hide_banner -muxers` lists `whip`);
     use RTMP when it does not.
   - `rtmp`: AAC audio to `<rtmp-url>/<stream_key>` with `-f flv`, for example
     `rtmp://127.0.0.1:1935/live/agent`.
5. **Loop** — without `--loop` the program ends at the last line
   (`-shortest`); with `--loop` the audio repeats (`-stream_loop -1`) for
   24x7 output.

`--token` is appended to the publish URL as `?token=<token>`: WHIP accepts it
as a query parameter or as `Authorization: Bearer <token>`, and RTMP parses
`?token=` on the stream name. Use a scoped publish token. The token is never
printed: the stats JSON and the `--dry-run` plan show `token=***`.

## Options

| Option | Environment default | Meaning |
| --- | --- | --- |
| `--stream-key` | — (required) | Target stream key, for example `live/agent` |
| `--script-file`, `--text` | — | Script source; give exactly one |
| `--tts-url` | `TTS_BACKEND_URL` | Dubbing backend base URL serving `POST /dub` |
| `--language`, `--voice` | `AVATAR_LANGUAGE`, `AVATAR_VOICE` | TTS language and voice sent with each line |
| `--protocol` | `whip` | `whip` or `rtmp` |
| `--whip-url` | `LIVEFORGE_WHIP_URL` | WHIP base URL including `/webrtc/whip` |
| `--rtmp-url` | `LIVEFORGE_RTMP_URL` | RTMP base URL such as `rtmp://127.0.0.1:1935` |
| `--token` | `LIVEFORGE_TOKEN` | Publish token appended as `?token=` |
| `--image`, `--video` | — | Avatar still image or video loop; give at most one |
| `--size`, `--fps`, `--color` | — | Generated video size (`1280x720`), frame rate (`25`), color (`0x101820`) |
| `--video-bitrate`, `--audio-bitrate` | — | Bitrates (`2500k`; audio `64k` for WHIP, `128k` for RTMP) |
| `--pause-ms`, `--timeout` | — | Pause between lines (`500`), TTS HTTP timeout (`30`) |
| `--loop`, `--dry-run` | — | Repeat continuously; print the redacted plan without TTS or ffmpeg |
| `--ffmpeg`, `--work-dir` | `FFMPEG_BIN`, `AVATAR_WORK_DIR` | External ffmpeg executable; directory for `program.wav` |

`--dry-run` still validates the script and prints the planned ffmpeg command
with the token masked, without calling the dubbing backend or ffmpeg.

## Example

```bash
python3 examples/ai-backends/avatar/avatar_publisher.py \
  --stream-key live/agent --text "Welcome to the show. I am your AI host." \
  --tts-url http://127.0.0.1:9300 \
  --whip-url http://127.0.0.1:8443/webrtc/whip --token "$LIVEFORGE_TOKEN"
```

```bash
python3 examples/ai-backends/avatar/avatar_publisher.py \
  --stream-key live/agent --script-file script.json --image avatar.png \
  --tts-url http://dub-backend:9300 --protocol rtmp \
  --rtmp-url rtmp://127.0.0.1:1935 --loop
```

```bash
docker build -t liveforge-avatar:local examples/ai-backends/avatar
docker run --rm -e LIVEFORGE_TOKEN -v "$PWD:/work" liveforge-avatar:local \
  --stream-key live/agent --script-file /work/script.txt \
  --image /work/avatar.png --tts-url http://dub-backend:9300 \
  --whip-url http://liveforge:8443/webrtc/whip
```

The example stack's `dub-backend` serves `POST /dub` in `mock`, `openai`, or
`elevenlabs` mode; any backend that follows the contract works. See
[dub audio renditions](dub-audio-renditions.md) for the contract.

## Voice interaction with callers

Publication makes the AI visible to viewers; `voiceai` makes it talk back
to callers:

- Configure `voiceai` (`enabled`, `endpoint`, `protocol`, `sample_rate`) to
  point at an external voice backend such as
  `examples/ai-backends/voice/voice_backend.py` or a Pipecat bot. A SIP call
  that reaches the gateway through `sip.gateway` is bridged to the backend
  as a duplex audio stream, and the backend's replies play to the caller.
- `voiceai.aigc_notice` sends an opening notice to the backend and can play a
  short WAV before dialing it; use it to tell callers they are talking to an
  AI assistant.

See [voice AI bridge](voice-ai-bridge.md) and [voice agent
quickstart](voice-agent-quickstart.md) for the call flow and the example
voice backends.

## Labeling

AI-generated streams should carry the AIGC declaration. Pass `aigc=1` with
optional `aigc_label`, `aigc_generator`, and `aigc_provider` on the publish
URL (for example on the RTMP stream name or WHIP query), or declare it with
`PUT /api/v1/aigc/streams/{stream_key}` before publishing. See [AIGC
labeling](aigc-labeling.md) for the fields and the label formats.

## Errors

Invalid options or script content exit with status 2 (`error: ...` on
standard error). A dubbing backend HTTP error, an invalid or non-16-bit-mono
WAV reply, or an ffmpeg failure exits with status 1 and prints the error,
including the ffmpeg status and its stderr tail. Interrupting a `--loop`
publisher terminates ffmpeg and exits with status 130.

## Related

- [AI backend examples](ai-backend-examples.md): the reference backends and
  local compose stack.
- [WHIP/WHEP conformance](webrtc-whip-whep-conformance.md): WHIP routes,
  status codes, and session headers.
- [Voice AI bridge](voice-ai-bridge.md) and [voice agent
  quickstart](voice-agent-quickstart.md): voice interaction.
- [AIGC labeling](aigc-labeling.md): AI-generated content declarations.
- [Translated subtitles](translated-subtitles.md): subtitle tracks for the
  published program.

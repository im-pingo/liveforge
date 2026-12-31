# Translated Subtitles

LiveForge does not translate text in-process. The reference CLI in
`examples/ai-backends/translate/translate_subtitles.py` turns a stream's
rolling transcript into translated HLS subtitle tracks: it polls
`GET /api/v1/transcripts/{stream_key}`, translates each new segment into the
requested languages through an OpenAI-compatible `/chat/completions`
endpoint, and posts timed cues to `POST /api/v1/subtitles/{stream_key}`. Each
language then appears as a WebVTT rendition in the HLS master playlist.

## How it works

1. Fetch new transcript segments with `since_ms` set to the latest `end_ms`
   already processed, so each poll only returns newer text.
2. Skip segments whose key was already seen (the transcript segment `id`, or
   a hash of start, end, and text when no `id` is present), segments with
   invalid timing, blank text, or a span longer than ten minutes, and
   segments whose language already equals a target language.
3. Send unseen segments to the model in batches of up to 8 lines. The reply
   must be a JSON object `{"lines": [...]}` with one translated string per
   input line, in the same order; a fenced code block is accepted.
4. Trim each translation, truncate to 2048 UTF-8 bytes, and post the cues per
   language in requests of at most 32 cues (the subtitle API's
   `max_cues_per_request`). Blank translations are skipped.

Run with `--once` for a single pass (the stats JSON is printed and the exit
code reports success), or without it to keep polling at `--interval` until
interrupted. `--dry-run` translates and prints the cues it would post without
calling the subtitle API.

## Options

| Option | Environment default | Description |
| --- | --- | --- |
| `--stream-key` | — (required) | Source stream key, for example `live/demo` |
| `--languages` | `TRANSLATE_LANGUAGES` | Comma-separated target language tags, for example `ja,zh-Hans` |
| `--base-url` | `LIVEFORGE_URL` (`http://127.0.0.1:8090`) | LiveForge API base URL |
| `--token` | `LIVEFORGE_TOKEN` | API bearer token (`transcripts:write` and `subtitles:write`) |
| `--model-url` | `OPENAI_BASE_URL` | OpenAI-compatible API root, for example `http://127.0.0.1:8000/v1` |
| `--model` | `OPENAI_MODEL` (`gpt-4o-mini`) | Model name |
| `--model-api-key` | `OPENAI_API_KEY` | Bearer token for the model endpoint |
| `--source-language` | — | Optional source language hint, for example `en` |
| `--since-ms` | `0` | Start transcript time in milliseconds |
| `--interval` | `1.0` | Poll interval in seconds |
| `--timeout` | `30.0` | HTTP timeout in seconds |
| `--max-tokens` | `1200` | Model reply token limit |
| `--once`, `--dry-run` | — | Single pass; translate without posting cues |

Language tags are canonicalized like the subtitle API: at most 35 bytes, up
to 8 subtags of up to 8 ASCII letters or digits, a 2–3 letter primary
subtag, lower-case primary language, title-case script (`zh-hans` becomes
`zh-Hans`), and upper-case region (`pt-br` becomes `pt-BR`). An invalid tag,
a missing language list or model URL, non-positive interval, timeout, or
token limit, a negative `--since-ms`, or a source language that is also a
target exits with status 2. The LiveForge token is sent only to the LiveForge
base URL and the model key only to the model URL; neither is logged.

## Example

```bash
python3 examples/ai-backends/translate/translate_subtitles.py \
  --stream-key live/demo --languages ja,zh-Hans \
  --base-url http://127.0.0.1:8090 --token "$LIVEFORGE_TOKEN" \
  --model-url http://127.0.0.1:8000/v1 --model gpt-4o-mini --once
```

```bash
docker build -t liveforge-translate:local examples/ai-backends/translate
docker run --rm -e LIVEFORGE_TOKEN -e OPENAI_API_KEY liveforge-translate:local \
  --stream-key live/demo --base-url http://liveforge:8090 \
  --languages ja,zh-Hans --model-url http://host.docker.internal:8000/v1
```

## Errors

Model and subtitle API failures print `error: ...` to standard error and exit
with status 1. A subtitle API HTTP 422 means the stream already tracks
`http_stream.subtitles.max_languages` languages; remove one with
`DELETE /api/v1/subtitles/{stream_key}?language=` or raise the limit. A model
HTTP 502, a reply that is not the expected JSON, or a line count mismatch is
also reported as an error.

## Related

- [HLS WebVTT subtitles](hls-subtitles.md): subtitle endpoints, limits, and
  playback.
- [Rolling transcripts](transcript.md): transcript ingest, search, export, and
  insights.
- [Dubbing audio renditions](dub-audio-renditions.md): spoken translations as
  companion audio streams.
- [Burn-in subtitles](burned-subtitles.md): rendering cues into video pixels.
- [AI backend examples](ai-backend-examples.md): the rest of the reference
  stack.

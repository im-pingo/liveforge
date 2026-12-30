# Rolling Transcripts

The optional `transcript` module keeps a bounded rolling transcript per
stream. LiveForge never runs ASR or a model itself: finalized segments arrive
either as `transcript` events from the `analyze` backend or through a direct
ingest endpoint. The module stores text only.

## Endpoints

| Endpoint | Permission | Purpose |
| --- | --- | --- |
| `POST /api/v1/transcripts/{stream_key}` | `transcripts:write` | Append transcript segments |
| `GET /api/v1/transcripts/{stream_key}` | `streams:read` | Read retained segments as JSON, WebVTT with `format=vtt`, or SubRip with `format=srt` |
| `GET /api/v1/transcripts/search` | `streams:read` | Full-text substring search across every retained stream transcript |
| `PUT /api/v1/transcripts/insights/{stream_key}` | `transcripts:write` | Store an AI summary and chapter outline for one stream |
| `GET /api/v1/transcripts/insights/{stream_key}` | `streams:read` | Read the stored insight (404 when absent or expired) |
| `DELETE /api/v1/transcripts/insights/{stream_key}` | `transcripts:write` | Delete the insight only; retained segments stay |
| `DELETE /api/v1/transcripts/{stream_key}` | `transcripts:write` | Clear one stream's transcript |
| `GET /api/v1/transcripts/export` | `transcripts:write` | Export every retained transcript as JSON or `ndjson` |
| `DELETE /api/v1/transcripts?confirm=erase_all` | `transcripts:write` | Erase every transcript from memory and durable storage |
| `GET /api/v1/transcripts/status` | `server:read` | Store counters and durable storage status |

Segment times use the stream's media DTS milliseconds, matching analysis
events and subtitle cues. JSON responses use `Cache-Control: no-store`.

## Configuration

```yaml
transcript:
  enabled: true
  stream_pattern: "*"
  from_analysis: true
  max_segments: 2000
  max_bytes: 1048576
  max_text_bytes: 4096
  max_segments_per_request: 32
  retention: 1h
  max_streams: 512
  persist:
    enabled: true
    storage: file
    path: data/transcript
    retention: 168h
```

- `enabled` and `persist` require a restart; every other field is hot.
- `stream_pattern` is a glob matched against the complete stream key. Ingest
  requests for other streams are rejected.
- `from_analysis` stores `transcript` events from `analyze`. The event text is
  truncated to `max_text_bytes`; invalid times are dropped and counted.
- `max_segments` and `max_bytes` bound each stream. The oldest segments are
  dropped first and the newest segment is always kept.
- `max_streams` bounds tracked streams with least-recently-used eviction.
- `retention` drops segments by receive time on writes and reads.

## Analysis events

An analysis backend returns events with `type: "transcript"`:

```json
{
  "type": "transcript",
  "text": "welcome back to the stream",
  "start_ms": 12400,
  "end_ms": 15200,
  "confidence": 0.93,
  "data": {
    "language": "en",
    "speaker": "host",
    "segment_id": "asr-0042",
    "final": true
  }
}
```

`final: false` updates are ignored, so partial hypotheses do not duplicate
stored text. When `segment_id` is present it becomes the segment ID; posting
the same ID again replaces that segment, which lets a backend correct a
finalized segment in place. `language` and `speaker` are bounded to 32 and 64
bytes.

## Ingest API

```bash
curl -sS -X POST \
  -H "Authorization: Bearer $LIVEFORGE_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"segments":[{"id":"meeting-1","start_ms":0,"end_ms":2400,"text":"good morning","speaker":"alice"}]}' \
  "http://127.0.0.1:8090/api/v1/transcripts/live/meeting"
```

The response reports `accepted` and the number of retained `segments`.
Reusing an `id` replaces the previous segment. A request is rejected when any
segment is invalid, so a batch is applied atomically.

## Reads and search

```bash
curl -sS -H "Authorization: Bearer $LIVEFORGE_TOKEN" \
  "http://127.0.0.1:8090/api/v1/transcripts/live/meeting?since_ms=60000&q=budget&limit=100"

curl -sS -H "Authorization: Bearer $LIVEFORGE_TOKEN" \
  "http://127.0.0.1:8090/api/v1/transcripts/live/meeting?format=vtt" -o transcript.vtt
```

- `since_ms` and `until_ms` select segments overlapping the window.
- `q` is a case-insensitive substring filter.
- `limit` (default 200, capped at 1000) returns the latest matching segments
  in chronological order; `truncated` reports that older matches were omitted.
- `format=vtt` renders a WebVTT document with cue times rebased to the earliest
  returned segment, so the file starts at `00:00:00.000`.
- `format=srt` renders a SubRip document with the same rebased cue times
  (`HH:MM:SS,mmm` timestamps).

Cross-stream full-text search:

```bash
curl -sS -H "Authorization: Bearer $LIVEFORGE_TOKEN" \
  "http://127.0.0.1:8090/api/v1/transcripts/search?q=budget&limit=50"
```

- `q` (required, up to 256 bytes) is a case-insensitive substring matched
  against every retained stream transcript.
- `limit` (default 50, capped at 200) bounds the number of matches. Results
  are ordered newest first by receive time, then by later media position, and
  each carries its `stream_key`. Only the `limit` newest matches are held
  while scanning, so a broad query stays bounded in memory.
- The response is `{query, total, count, truncated, results}`: `total` counts
  all matches, `count` is the number of returned segments, and `truncated`
  reports that `limit` omitted older matches. Expired segments are pruned by
  `retention` before matching, so search never returns segments the per-stream
  query would hide.

`status`, `export`, and `search` are reserved path names: a single-segment
stream key with one of those names cannot be read through
`GET /api/v1/transcripts/{stream_key}`, so use multi-segment keys such as
`live/search`.

The `liveforge_get_transcript` MCP tool exposes the per-stream query to agents
when the module is registered. JSON queries attach the stored insight as
`insight` when one exists.

## AI summary and chapters

LiveForge does not call an LLM itself. An external pipeline reads the
transcript, produces a summary and chapter outline, and stores the result
with `PUT /api/v1/transcripts/insights/{stream_key}`. The insight is kept
beside the stream's segments and is returned by the insight endpoint and as
`insight` on JSON transcript queries.

```bash
curl -sS -X PUT \
  -H "Authorization: Bearer $LIVEFORGE_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "language": "en",
    "summary": "The team reviews the Q4 roadmap and agrees on two launch milestones.",
    "chapters": [
      {"start_ms": 0, "end_ms": 60000, "title": "Opening", "summary": "Goals for the session"},
      {"start_ms": 60000, "end_ms": 240000, "title": "Roadmap review"}
    ]
  }' \
  "http://127.0.0.1:8090/api/v1/transcripts/insights/live/meeting"
```

- A request must carry a non-blank `summary` or at least one chapter. A new
  `PUT` replaces the previous insight for the stream.
- `summary` is bounded to 16384 bytes, `language` to 32 bytes, a chapter
  `title` to 256 bytes, a chapter `summary` to 2048 bytes, and `id` to 128
  bytes. Blank chapter IDs are generated as `ch_1`, `ch_2`, and so on;
  duplicate IDs are rejected.
- Chapters must be ordered by `start_ms`, must not overlap, use non-negative
  `start_ms`, `end_ms` greater than `start_ms`, and span at most 24 hours. At
  most 200 chapters are accepted.
- Unknown JSON fields and malformed bodies return 400. Streams outside
  `stream_pattern` return 400. When the privacy module refuses transcript
  consent the request returns 403; otherwise summary, chapter titles, and
  chapter summaries pass through the privacy redactor.
- Insights inherit the retention window from `retention`, measured from
  their update time, and are included in `GET /api/v1/transcripts/export` and
  in durable `transcript.persist` documents. An insight-only stream (for
  example a finished VOD whose segments were trimmed) is still exported and
  restored.
- `DELETE /api/v1/transcripts/insights/{stream_key}` removes only the
  insight and returns `{deleted, stream_key}`. With persistence enabled the
  stored document is rewritten without the insight (or deleted for an
  insight-only stream) first, so a storage failure returns 503 and keeps the
  insight.
- `GET /api/v1/transcripts/status` reports the number of streams holding an
  insight as `insights`.

The example summarizer in `examples/ai-backends/summarize` reads the
transcript endpoint, calls an OpenAI-compatible chat model, and PUTs the
result back; see [AI backend examples](ai-backend-examples.md).

## Export and archive

`format=vtt` and `format=srt` give players and editors caption files;
`GET /api/v1/transcripts/export?format=json|ndjson` gives every retained
stream in one document. For long-term retention beyond the in-memory
`retention` window, enable `transcript.persist` with `storage: s3`: each
stream is stored as one JSON document under the shared `storage.s3` backend
in the `transcript` namespace, pruned by `persist.retention`, and restored on
startup. See [artifact storage](artifact-storage.md) for the S3 settings and
[AI data persistence](ai-data-persistence.md) for how transcripts, moderation
hits, and privacy records share the document store.

## Lifecycle and persistence

By default the transcript is in memory only. A publisher replacement keeps the
existing segments, because a reconnect usually continues the same logical
stream. `DELETE` clears one stream, least-recently-used eviction bounds the
number of streams, and `retention` bounds age. Without persistence, restarting
LiveForge starts empty.

Setting `transcript.persist.enabled` stores each stream's transcript as one
JSON document keyed by the stream key and restores it on `Init`:

- `storage` is `file` (the default; `local` is an alias) or `s3`. File storage
  writes one document per stream under `path`; S3 uses the shared `storage.s3`
  backend under the `transcript` namespace and is validated against the S3
  configuration.
- New segments are written best-effort after they are added to memory: a
  storage failure sets a sticky `persist.last_error` and increments nothing
  else, while ingest still succeeds. Segments restored on `Init` are trimmed
  and pruned by the same `max_segments`, `max_bytes`, `max_streams`, and
  `retention` rules as live updates; generated segment IDs continue after the
  highest restored ID so reused IDs never collide.
- `persist.retention` (zero keeps documents until deleted) prunes stored
  documents by record age on restore and through a background sweeper; the
  in-memory `retention` continues to govern segment visibility.
- Clearing one stream, `DELETE /api/v1/transcripts?confirm=erase_all`, and
  segment eviction delete the durable document first (for explicit clears) so
  a storage failure returns HTTP 503 and leaves memory unchanged.
- A corrupt stored document is skipped with `persist.last_error`; a document
  store load failure fails `Init` so an operator notices.
- `GET /api/v1/transcripts/status` reports `persist.enabled`,
  `persist.backend`, `persist.retention`, `persist.restored`, `persist.expired`,
  and `persist.last_error`.

Export and erase for compliance:

```bash
curl -sS -H "Authorization: Bearer $LIVEFORGE_TOKEN" \
  "http://127.0.0.1:8090/api/v1/transcripts/export?format=ndjson" > transcripts.ndjson

curl -sS -X DELETE -H "Authorization: Bearer $LIVEFORGE_TOKEN" \
  "http://127.0.0.1:8090/api/v1/transcripts/live/meeting"

curl -sS -X DELETE -H "Authorization: Bearer $LIVEFORGE_TOKEN" \
  "http://127.0.0.1:8090/api/v1/transcripts?confirm=erase_all"
```

`GET /api/v1/transcripts/export` returns `{count, transcripts:[{stream_key,
segments, insight}]}` in stream-key order (`insight` is omitted when absent);
`format=ndjson` streams one stream transcript per line. The bounded per-stream
query endpoint remains the day-to-day view.

## Limitations

- Without `transcript.persist.enabled`, text is not persisted to disk or S3;
  downstream systems should pull the transcript before retention expires.
- Persistence is per process: cluster nodes do not share stored transcripts.
- Only events with `type: "transcript"` are stored; other analysis results
  continue to flow to `moderation` and `on_analysis`.
- The HLS WebVTT subtitle rendition remains a separate ingest path
  (`POST /api/v1/subtitles/{stream_key}`); the optional subtitle bridge
  (`http_stream.subtitles.bridge`) copies finalized transcript segments into
  those tracks automatically. See [HLS WebVTT subtitles](hls-subtitles.md).
- The example ASR backend in `examples/ai-backends/asr` produces `transcript`
  events from audio-only `pcm16k` analysis jobs; see
  [AI backend examples](ai-backend-examples.md).
- Insights are produced externally and stored as submitted; LiveForge does
  not verify, regenerate, or translate them. A new PUT replaces the whole
  insight, so chapter boundaries are the caller's responsibility.

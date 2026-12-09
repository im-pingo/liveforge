# Rolling Transcripts

The optional `transcript` module keeps a bounded rolling transcript per
stream. LiveForge never runs ASR or a model itself: finalized segments arrive
either as `transcript` events from the `analyze` backend or through a direct
ingest endpoint. The module stores text only.

## Endpoints

| Endpoint | Permission | Purpose |
| --- | --- | --- |
| `POST /api/v1/transcripts/{stream_key}` | `transcripts:write` | Append transcript segments |
| `GET /api/v1/transcripts/{stream_key}` | `streams:read` | Read retained segments as JSON, or WebVTT with `format=vtt` |
| `DELETE /api/v1/transcripts/{stream_key}` | `transcripts:write` | Clear one stream's transcript |
| `GET /api/v1/transcripts/status` | `server:read` | Store counters |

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
```

- `enabled` requires a restart; every other field is hot.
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

The `liveforge_get_transcript` MCP tool exposes the same query to agents when
the module is registered.

## Lifecycle

The transcript is in memory only. A publisher replacement keeps the existing
segments, because a reconnect usually continues the same logical stream.
`DELETE` clears one stream, least-recently-used eviction bounds the number of
streams, and `retention` bounds age. Restarting LiveForge starts empty.

## Limitations

- Text is not persisted to disk or S3; downstream systems should pull the
  transcript before retention expires.
- Only events with `type: "transcript"` are stored; other analysis results
  continue to flow to `moderation` and `on_analysis`.
- The HLS WebVTT subtitle rendition remains a separate ingest path
  (`POST /api/v1/subtitles/{stream_key}`); see
  [HLS WebVTT subtitles](hls-subtitles.md).

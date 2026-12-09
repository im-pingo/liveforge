# HLS Burned-In Subtitles

The optional `http_stream.subtitles.burn_in` feature renders stored cues into
the video pixels and serves the result as a second HLS variant. Rendering
happens on demand: the first request for a segment runs an external ffmpeg
process with libass and libx264, and the rendered bytes are cached. Segments
without cues are passed through untouched when the source already matches the
variant's codec pair, so an unwatched or caption-free rendition costs no CPU.

LiveForge does not run ASR or a model. An analysis backend posts cues to the
same endpoint the WebVTT rendition uses; the server only renders them.

## Endpoints

| Endpoint | Purpose |
| --- | --- |
| `GET /{app}/{key}/burned.m3u8` | Burned variant media playlist mirroring the source segment window |
| `GET /{app}/{key}/burned/{seq}.ts` | One burned or passed-through MPEG-TS segment |
| `GET /{app}/{key}/master.m3u8` | Adds the burned variant as a second `EXT-X-STREAM-INF` when enabled |

The burned variant always outputs MPEG-TS with H.264 video and AAC audio,
independent of the source codecs.

## Configuration

```yaml
http_stream:
  subtitles:
    enabled: true
    burn_in:
      enabled: true
      ffmpeg_path: "ffmpeg"
      workers: 2
      preset: "veryfast"
      crf: 23
      audio_bitrate: "128k"
      force_style: "FontSize=20,Outline=1,Shadow=0,MarginV=16"
      timeout: 30s
      cache_segments: 16
      cache_bytes: 67108864
      max_segment_bytes: 67108864
```

- `burn_in.enabled` requires `subtitles.enabled`; cues come from the same
  registry and the same management endpoints.
- `ffmpeg_path` must point to an ffmpeg build with libass (the `subtitles`
  filter), libx264, and `-fps_mode` (ffmpeg 5.1 or newer).
- `workers` bounds concurrent ffmpeg processes; `timeout` bounds one render.
- `preset`, `crf`, and `audio_bitrate` control the re-encode.
- `force_style` is appended to the libass filter for font, size, outline, and
  margin tuning.
- `cache_segments` and `cache_bytes` bound the per-stream rendered-segment
  cache; `max_segment_bytes` bounds one output.
- All burn-in settings are hot and apply to the next render.

## How a segment is rendered

The burned playlist mirrors the active HLS or LL-HLS full-segment window with
the same media sequence numbers, durations, and discontinuity tags. Each
segment is handled independently:

1. The server locates the source segment bytes. For LL-HLS with
   `container: fmp4` it prepends the initialization segment.
2. Cues overlapping `[startDTS, endDTS)` are written to a temporary SRT. Times
   stay in the stream's media DTS domain, the same domain as `analyze`
   `dts_ms` and WebVTT cues.
3. ffmpeg decodes the segment, burns the cues with `-copyts` so the media
   timeline is preserved, and writes MPEG-TS to stdout.
4. The output is validated (188-byte packets, `0x47` sync byte), cached by
   segment sequence and cue fingerprint, and served.

Preserved timestamps keep the burned variant aligned with the source, so a
player can switch renditions at segment boundaries.

Segments that need no rendering are served as-is when the source is already
H.264 video with AAC or no audio in MPEG-TS. Otherwise every segment is
re-encoded so the variant keeps a single codec pair; fMP4 sources are always
converted to MPEG-TS.

## Cue timing and caching

Cues that arrive for an already rendered segment change the cache
fingerprint, and the next request re-renders. Browsers may keep a previously
fetched segment for `Cache-Control: max-age=5`, so post cues before the
segment airs when timing matters. Cached renders are pruned as the playlist
window advances, and the cache is dropped when the publisher generation
changes or the stream is destroyed.

## Variant selection

Point players that must show captions at `/{app}/{key}/burned.m3u8`, or use
the master playlist and pick the burned variant manually. The burned rendition
adds roughly one segment of latency plus the render time; renders are
coalesced across viewers, so concurrent first requests share one ffmpeg run.

## Errors and limits

| Status | Meaning |
| --- | --- |
| `404` | Burn-in or subtitles disabled, stream missing, no video track, or the segment left the window |
| `502` | ffmpeg failed or produced invalid MPEG-TS |
| `504` | The render timed out or waited past `timeout` for a worker slot |

Failures affect only the burned variant; the source playlist and the WebVTT
rendition continue to work.

## Limitations

- Requires an external ffmpeg with libass and libx264; the portable build does
  not embed a decoder or encoder.
- The burned variant is standard HLS even when the source uses LL-HLS;
  partial segments are not rendered.
- Cues are stored in memory and are not persisted across restarts.
- Re-encoding is CPU-bound. Size `workers` to the host and prefer LL-HLS 1s
  segments only when the CPU budget allows per-segment encodes.

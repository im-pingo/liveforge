# Voice AI Bridge For Inbound SIP Calls

The optional `voiceai` module connects an inbound SIP call to an external duplex voice backend over WebSocket. LiveForge decodes G.711 call audio to PCM16, streams it to the backend, and plays returned PCM back into the call. ASR, the LLM, and TTS never run in-process.

The bridge is disabled by default and requires `sip.enabled` and `sip.gateway.enabled`. It only attaches to inbound calls that publish G.711 (PCMU/PCMA) audio at 8 kHz.

## Configuration

```yaml
voiceai:
  enabled: true
  endpoint: "wss://voice.example.com/stream"
  stream_pattern: "*"
  queue_size: 32
  max_message_bytes: 65536
  timeout: 10s
  headers:
    Authorization: "Bearer ${VOICE_TOKEN}"
```

| Field | Default | Reload | Meaning |
| --- | --- | --- | --- |
| `enabled` | `false` | restart | Registers the module; requires the SIP gateway. |
| `endpoint` | empty | hot | Absolute `ws` or `wss` URL. Keep credentials in `headers`, not in the URL. |
| `stream_pattern` | `*` | hot | Glob matched against the call's stream key. New calls use the current pattern. |
| `queue_size` | `32` | restart | Bounded queue of PCM chunks waiting for the backend. A full queue drops the newest chunk. |
| `max_message_bytes` | `65536` | hot | Maximum backend message size (320 bytes to 1 MiB). |
| `timeout` | `10s` | hot | Dial, read, and write timeout. |

## Protocol

One WebSocket per call. All binary messages are raw PCM16 little-endian, 8 kHz, mono, 20 ms chunks (320 bytes).

The first message is JSON:

```json
{"type":"start","stream_key":"sip/1001","direction":"inbound","codec":"G711U","sample_rate":8000,"channels":1,"format":"pcm_s16le"}
```

After that:

- **LiveForge → backend**: binary PCM of the caller's audio, as it is published into the call's stream.
- **Backend → LiveForge**: binary PCM to play to the caller. LiveForge encodes it with the call's negotiated codec and sends one 20 ms RTP frame per tick from a bounded playback queue (about two seconds).
- **Backend → LiveForge (text)**: `{"type":"clear"}` discards queued playback audio for barge-in; `{"type":"stop"}` ends the bridge for this call.

On close, LiveForge sends `{"type":"stop"}` and closes with a normal status.

## Behavior

- A slot is started from the stream's publish event and stops with the publish-stop event. A replacement publisher never inherits the old bridge.
- Gaps caused by ring-buffer overwrite are skipped; the call is not dropped.
- A backend disconnect or write failure ends the bridge for that call but does not hang up the call. The caller keeps talking; no audio is played.
- Audio is only played for inbound calls. Outbound calls that this server placed are not bridged.

## Endpoint

`GET /api/v1/voiceai/status` requires `server:read` and uses `Cache-Control: no-store`. It reports `enabled`, a credential-redacted `endpoint`, `stream_pattern`, `active_calls`, `frames_sent`, `bytes_sent`, `playback_frames`, `clears`, `dropped`, and a bounded `last_error`.

## Limits

- G.711 only: PCMU and PCMA at 8 kHz. Other call codecs are ignored with an `unsupported call codec` status error.
- Inbound calls only.
- The playback queue holds about two seconds; excess backend audio is dropped.
- The bridge never records calls and never opens media files.

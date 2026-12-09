# Voice AI Bridge For SIP Calls

The optional `voiceai` module connects a SIP call to an external duplex voice backend over WebSocket. LiveForge decodes G.711 call audio to PCM16, streams it to the backend, and plays returned PCM back into the call. ASR, the LLM, and TTS never run in-process.

The bridge is disabled by default and requires `sip.enabled` and `sip.gateway.enabled`. It attaches to inbound calls that publish G.711 (PCMU/PCMA) audio at 8 kHz, and to outbound calls placed through `POST /api/v1/voiceai/calls` when `voiceai.outbound.enabled` is true.

## Configuration

```yaml
voiceai:
  enabled: true
  endpoint: "wss://voice.example.com/stream"
  stream_pattern: "*"
  queue_size: 32
  max_message_bytes: 65536
  timeout: 10s
  reconnect: true
  reconnect_max_delay: 30s
  headers:
    Authorization: "Bearer ${VOICE_TOKEN}"
  outbound:
    enabled: true
    stream_prefix: "sip/voiceai"
  vad:
    enabled: true
    threshold_db: -35
    min_speech_ms: 200
    hangover_ms: 300
    barge_in: true
```

| Field | Default | Reload | Meaning |
| --- | --- | --- | --- |
| `enabled` | `false` | restart | Registers the module; requires the SIP gateway. |
| `endpoint` | empty | hot | Absolute `ws` or `wss` URL. Keep credentials in `headers`, not in the URL. |
| `stream_pattern` | `*` | hot | Glob matched against an inbound call's stream key. New calls use the current pattern. |
| `queue_size` | `32` | restart | Bounded queue of PCM chunks waiting for the backend. A full queue drops the newest chunk. |
| `max_message_bytes` | `65536` | hot | Maximum backend message size (320 bytes to 1 MiB). |
| `timeout` | `10s` | hot | Dial, read, and write timeout. |
| `reconnect` | `true` | hot | Re-establish the backend WebSocket while the call stays up. |
| `reconnect_max_delay` | `30s` | hot | Upper bound for reconnect backoff, 1s–10m. Initial retry is 1s. |
| `outbound.enabled` | `false` | hot | Allows `POST /api/v1/voiceai/calls`. |
| `outbound.stream_prefix` | `sip/voiceai` | hot | Prefix for stream keys generated when a dial request omits one. |
| `vad.enabled` | `false` | hot | Energy-based speech detection on call audio. |
| `vad.threshold_db` | `-35` | hot | Speech threshold in dBFS (−90 to 0). |
| `vad.min_speech_ms` | `200` | hot | Speech required before `speech_start`, 20–2000 ms. |
| `vad.hangover_ms` | `300` | hot | Silence required before `speech_end`, 0–5000 ms. |
| `vad.barge_in` | `true` | hot | Clear queued playback when the caller starts speaking. |

Per-call `headers` credentials should come from the environment; the status endpoint always redacts userinfo, query strings, and fragments.

## Protocol

One WebSocket per call. All binary messages are raw PCM16 little-endian, 8 kHz, mono, 20 ms chunks (320 bytes).

The first message is JSON:

```json
{"type":"start","stream_key":"sip/1001","call_id":"6f1c...","direction":"inbound","codec":"G711U","sample_rate":8000,"channels":1,"format":"pcm_s16le"}
```

`call_id` is included when the call is known to the SIP gateway. After a reconnect the same `start` is sent with `"resume": true`; the backend should treat it as a continuation of the same call, not a new one.

After that:

- **LiveForge → backend**: binary PCM of the remote party's audio, as it is published into the call's stream.
- **Backend → LiveForge**: binary PCM to play to the remote party. LiveForge encodes it with the call's negotiated codec and sends one 20 ms RTP frame per tick from a bounded playback queue (about two seconds).
- **Backend → LiveForge (text)**: `{"type":"clear"}` discards queued playback audio for barge-in; `{"type":"dtmf","digit":"5","duration_ms":160}` sends an in-dialog SIP INFO DTMF relay; `{"type":"stop"}` ends the bridge for this call.
- **LiveForge → backend (text)**: `{"type":"dtmf","digit":"5","duration_ms":160}` forwards a DTMF digit received in an in-dialog SIP INFO; with `vad.enabled`, `{"type":"speech_start","barge_in":true}` and `{"type":"speech_end"}` report speech edges.

When the bridge ends (call hangup or `stop`), LiveForge sends `{"type":"stop"}` and closes with a normal status. A transient disconnect closes the socket without `stop` so the backend can resume.

## Outbound calls

```bash
curl -s -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"target":"sip:1002@example.com"}' \
  "http://127.0.0.1:8090/api/v1/voiceai/calls"
```

`POST /api/v1/voiceai/calls` (`voiceai:call`, audited) dials the target with a PCMA/PCMU offer, publishes the remote side into a fresh stream, and attaches the voice bridge with `direction: "outbound"`. Omit `stream_key` to generate one under `voiceai.outbound.stream_prefix`. The call must still be answered by the peer before the request returns; a rejected INVITE produces a `502`.

`GET /api/v1/voiceai/calls` (`server:read`) lists active bridges with `stream_key`, `call_id`, `direction`, `publisher_id`, `state` (`connected` or `reconnecting`), `started_at`, `reconnects`, and `frames_sent`.

`DELETE /api/v1/voiceai/calls/{call_id}` (`voiceai:call`, audited) stops the bridge and hangs up the SIP dialog. The SIP gateway's own `DELETE /api/v1/sipgateway/calls/{call_id}` remains available for calls that are not bridged.

## DTMF

Inbound DTMF is accepted from in-dialog SIP INFO with `application/dtmf-relay` bodies (`Signal=5`, optional `Duration`), or a bare `application/dtmf` body. Digits `0-9`, `*`, `#`, and `A-D` are forwarded to the backend and also emitted as the `on_dtmf` notify event (`call_id`, `digit`, `duration_ms`).

Outbound DTMF uses the backend `dtmf` control message; LiveForge sends a SIP INFO to the dialog's remote target with the call's negotiated dialog headers. Both directions use `SIP INFO`; RFC 4733 RTP telephone-events are not depacketized.

## Behavior

- An inbound bridge is started from the stream's publish event and stops with the publish-stop event. A replacement publisher never inherits the old bridge.
- If the backend is unreachable or drops the socket, the bridge retries with 1s, 2s, 4s, … backoff capped by `reconnect_max_delay` while the call is up, resuming with `"resume": true`. While disconnected, call audio is dropped instead of queued, so the backend only receives live audio after resume.
- Gaps caused by ring-buffer overwrite are skipped; the call is not dropped.
- `reconnect: false` restores the old behavior: one connection per call, and the bridge ends on the first disconnect.

## Endpoint

`GET /api/v1/voiceai/status` requires `server:read` and uses `Cache-Control: no-store`. It reports `enabled`, a credential-redacted `endpoint`, `stream_pattern`, `outbound_enabled`, `outbound_stream_prefix`, `active_calls`, `frames_sent`, `bytes_sent`, `playback_frames`, `clears`, `reconnects`, `speech_starts`, `barge_ins`, `dtmf_received`, `dtmf_sent`, `dropped`, and a bounded `last_error`.

## Limits

- G.711 only: PCMU and PCMA at 8 kHz. Other call codecs are ignored with an `unsupported call codec` status error.
- Outbound interactive calls are offered only when PCMA or PCMU is configured in `sip.gateway.codecs`.
- The playback queue holds about two seconds; excess backend audio is dropped.
- The bridge never records calls and never opens media files.
- DTMF is SIP INFO only; RTP telephone-event (RFC 4733) packets are ignored.
- VAD uses a fixed 20 ms frame clock; the call rate is 8 kHz.

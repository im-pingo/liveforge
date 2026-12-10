# Voice AI Bridge For SIP Calls

The optional `voiceai` module connects a SIP call to an external duplex voice backend over WebSocket. LiveForge decodes call audio to PCM16, streams it to the backend, and plays returned PCM back into the call. ASR, the LLM, and TTS never run in-process.

The bridge is disabled by default and requires `sip.enabled` and `sip.gateway.enabled`. It attaches to inbound calls that publish a supported audio codec (G.711 always; G.722 and Opus on `audiocodec` builds), and to outbound calls placed through `POST /api/v1/voiceai/calls` when `voiceai.outbound.enabled` is true.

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
  recording:
    enabled: true
    dir: "./voiceai-recordings"
    storage: local
    retention: 24h
    max_duration: 1h
  transcribe:
    enabled: true
    endpoint: "http://127.0.0.1:9101/transcribe"
    timeout: 60s
    language: en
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
| `recording.enabled` | `false` | hot | Record the caller side of each bridged call as 16-bit mono 8 kHz WAV. |
| `recording.dir` | `./voiceai-recordings` | hot | Local recording and staging directory. |
| `recording.storage` | `local` | hot | `local` keeps WAVs; `s3` uploads to `storage.s3` and removes the local copy. |
| `recording.retention` | `24h` | hot | Expired local recordings are pruned when a new one starts, 1m–168h. |
| `recording.max_duration` | `1h` | hot | Recording duration cap, 1m–6h. |
| `transcribe.enabled` | `false` | hot | Post each completed recording to the ASR endpoint. Requires `recording.enabled`. |
| `transcribe.endpoint` | empty | hot | Absolute `http` or `https` URL receiving the WAV body. |
| `transcribe.headers` | empty | hot | Extra request headers. Newlines are rejected. |
| `transcribe.timeout` | `60s` | hot | ASR request timeout, 1s–5m. |
| `transcribe.language` | empty | hot | Optional language tag stored on written segments. |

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
- **Backend → LiveForge (text)**: `{"type":"clear"}` discards queued playback audio for barge-in; `{"type":"dtmf","digit":"5","duration_ms":160}` sends an in-dialog SIP INFO DTMF relay; `{"type":"transfer","target":"sip:1002@example.com"}` asks the SIP peer to transfer the call; `{"type":"stop"}` ends the bridge for this call.
- **LiveForge → backend (text)**: `{"type":"dtmf","digit":"5","duration_ms":160}` forwards a DTMF digit received in an in-dialog SIP INFO; with `vad.enabled`, `{"type":"speech_start","barge_in":true}` and `{"type":"speech_end"}` report speech edges.

When the bridge ends (call hangup or `stop`), LiveForge sends `{"type":"stop"}` and closes with a normal status. A transient disconnect closes the socket without `stop` so the backend can resume.

## Call codecs

The backend always exchanges PCM16 little-endian, 8 kHz, mono audio. The bridge converts the call's negotiated codec to and from that stream:

| Call codec | Build | Decode | Encode |
| --- | --- | --- | --- |
| PCMU / PCMA (G.711) | any | pure Go, 8 kHz | pure Go, 8 kHz |
| G.722 | `-tags audiocodec` (CGO + FFmpeg) | FFmpeg, resampled 16 kHz → 8 kHz | resampled 8 kHz → 16 kHz, 20 ms packets (160 bytes) |
| Opus | `-tags audiocodec` (CGO + FFmpeg) | FFmpeg, resampled 48 kHz → 8 kHz | resampled 8 kHz → 48 kHz, mono, 20 ms packets |

The `start` message reports the call codec in `codec`; `sample_rate`, `channels`, and `format` always describe the PCM the backend exchanges. Portable builds reject G.722 and Opus calls with an `unsupported call codec ... needs the audiocodec build tag` status error while still publishing the call audio into the stream.

Outbound interactive calls offer the codecs configured in `sip.gateway.codecs` in Opus, G.722, PCMA, PCMU order. Portable builds offer G.711 only, regardless of configuration. Inbound calls use the normal gateway codec negotiation, so a G.722 or Opus call reaches the bridge only when that codec is configured and the build can transcode it.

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

## Transfer

Backend text `{"type":"transfer","target":"sip:1002@example.com"}` sends an in-dialog SIP `REFER` with `Refer-To: <sip:1002@example.com>` to the call's remote party. The peer (usually a PBX) performs the transfer; LiveForge keeps bridging until the dialog ends. The target uses the same rules as outbound dialing: a bare user resolves against `sip.domain`, and only plain ASCII `sip:` URIs are accepted.

## Recording and transcription

With `recording.enabled`, each bridged call records the remote party's audio (the stream that feeds the backend) as 16-bit mono 8 kHz WAV. Backend playback is not mixed in: the recording is the caller side, which is what ASR needs. Writes stop at `max_duration`; local files older than `retention` are pruned when a new recording starts. With `recording.storage: s3`, the completed file is uploaded as `voiceai/<name>.wav` under `storage.s3.prefix` and the local copy is removed.

With `transcribe.enabled`, the completed WAV is posted to `transcribe.endpoint` with `Content-Type: audio/wav` and any configured headers. The response is bounded to 1 MiB and must be JSON:

```json
{"segments":[{"start_ms":0,"end_ms":1200,"text":"hello","speaker":"caller","confidence":0.9}]}
```

A single `{"text":"..."}` response is also accepted and becomes one segment covering the recording. Segments are written into the `transcript` module under the call's stream key with source `voiceai`, stable IDs (`call-<call_id>-<n>`), so a retried upload replaces rather than duplicates them. Reading them uses the normal transcript API or the `liveforge_get_transcript` MCP tool. The transcript module must be enabled; otherwise transcription fails and is counted in `transcribe_failures`.

## Behavior

- An inbound bridge is started from the stream's publish event and stops with the publish-stop event. A replacement publisher never inherits the old bridge.
- If the backend is unreachable or drops the socket, the bridge retries with 1s, 2s, 4s, … backoff capped by `reconnect_max_delay` while the call is up, resuming with `"resume": true`. While disconnected, call audio is dropped instead of queued, so the backend only receives live audio after resume.
- Gaps caused by ring-buffer overwrite are skipped; the call is not dropped.
- `reconnect: false` restores the old behavior: one connection per call, and the bridge ends on the first disconnect.

## Endpoint

`GET /api/v1/voiceai/status` requires `server:read` and uses `Cache-Control: no-store`. It reports `enabled`, a credential-redacted `endpoint`, `stream_pattern`, `outbound_enabled`, `outbound_stream_prefix`, `active_calls`, `frames_sent`, `bytes_sent`, `playback_frames`, `clears`, `reconnects`, `speech_starts`, `barge_ins`, `dtmf_received`, `dtmf_sent`, `transfers`, `recordings`, `recording_ms`, `transcriptions`, `transcribe_failures`, `archive_failures`, `dropped`, and a bounded `last_error`.

## Limits

- Portable builds bridge G.711 (PCMU, PCMA) only. G.722 and Opus need `-tags audiocodec` with CGO and FFmpeg; the call itself is still published, but the bridge ends with an `unsupported call codec` status error when the build cannot transcode it.
- The playback queue holds about two seconds; excess backend audio is dropped.
- Recording stores caller-side audio at 8 kHz mono after codec conversion; backend playback is not mixed in.
- Transcription needs the `transcript` module; without it, recordings are still written or archived.
- DTMF is SIP INFO only; RTP telephone-event (RFC 4733) packets are ignored.
- VAD and recording run on the converted 8 kHz PCM frame clock.

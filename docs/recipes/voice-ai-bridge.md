# Voice AI Bridge For SIP Calls

The optional `voiceai` module connects a SIP call to an external duplex voice backend over WebSocket. LiveForge decodes call audio to PCM16, streams it to the backend, and plays returned PCM back into the call. ASR, the LLM, and TTS never run in-process.

The bridge is disabled by default and requires `sip.enabled` and `sip.gateway.enabled`. It attaches to inbound calls that publish a supported audio codec (G.711 always; G.722 and Opus on `audiocodec` builds), and to outbound calls placed through `POST /api/v1/voiceai/calls` when `voiceai.outbound.enabled` is true.

The backend sees one of two wire protocols. The default `liveforge` protocol exchanges binary PCM16 at `sample_rate` (8, 16, or 24 kHz). The `twilio` protocol speaks Twilio Media Streams JSON events at the fixed 8 kHz μ-law rate so Pipecat and other Twilio serializer backends can connect without adapters.

## Configuration

```yaml
voiceai:
  enabled: true
  endpoint: "wss://voice.example.com/stream"
  protocol: liveforge
  sample_rate: 8000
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
    allowlist:
      - "sip:100*@example.com"
    rate_limit: 10
    rate_window: 1m
  transfer:
    allowlist:
      - "sip:100*@example.com"
    rate_limit: 5
    rate_window: 1m
  twilio:
    account_sid: "AC00000000000000000000000000000000"
    auth_token: "${TWILIO_AUTH_TOKEN}"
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
    duplex: false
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
| `protocol` | `liveforge` | hot | Backend wire protocol: `liveforge` (native binary PCM16) or `twilio` (Twilio Media Streams compatible JSON base64 μ-law). |
| `sample_rate` | `8000` | hot | PCM16 sample rate exchanged with the backend: 8000, 16000, or 24000 Hz. Call codecs are resampled to this rate. `twilio` requires 8000. |
| `stream_pattern` | `*` | hot | Glob matched against an inbound call's stream key. New calls use the current pattern. |
| `queue_size` | `32` | restart | Bounded queue of PCM chunks waiting for the backend. A full queue drops the newest chunk. |
| `max_message_bytes` | `65536` | hot | Maximum backend message size (320 bytes to 1 MiB). |
| `timeout` | `10s` | hot | Dial, read, and write timeout. |
| `reconnect` | `true` | hot | Re-establish the backend WebSocket while the call stays up. |
| `reconnect_max_delay` | `30s` | hot | Upper bound for reconnect backoff, 1s–10m. Initial retry is 1s. |
| `outbound.enabled` | `false` | hot | Allows `POST /api/v1/voiceai/calls`. |
| `outbound.stream_prefix` | `sip/voiceai` | hot | Prefix for stream keys generated when a dial request omits one. |
| `outbound.allowlist` | empty | hot | Case-insensitive glob patterns matched against dial targets; `*` allows all. Required when outbound calls are enabled; an empty list denies every target. |
| `outbound.rate_limit` | `0` | hot | Accepted dials per `outbound.rate_window`; zero disables the limit (0–10000). |
| `outbound.rate_window` | `1m` | hot | Rolling dial rate-limit window, 1s–24h. |
| `transfer.allowlist` | empty | hot | Case-insensitive glob patterns matched against backend REFER targets; an empty list denies every transfer. |
| `transfer.rate_limit` | `0` | hot | Accepted transfers per `transfer.rate_window`; zero disables the limit (0–10000). |
| `transfer.rate_window` | `1m` | hot | Rolling transfer rate-limit window, 1s–24h. |
| `twilio.account_sid` | empty | hot | Account SID reported in Twilio `start` events and accepted by the hang-up endpoint; a default placeholder is advertised when empty. |
| `twilio.auth_token` | empty | hot | Twilio auth token checked with HTTP Basic on the hang-up endpoint. The endpoint returns 404 unless `protocol: twilio` and this token are set. |
| `vad.enabled` | `false` | hot | Energy-based speech detection on call audio. |
| `vad.threshold_db` | `-35` | hot | Speech threshold in dBFS (−90 to 0). |
| `vad.min_speech_ms` | `200` | hot | Speech required before `speech_start`, 20–2000 ms. |
| `vad.hangover_ms` | `300` | hot | Silence required before `speech_end`, 0–5000 ms. |
| `vad.barge_in` | `true` | hot | Clear queued playback when the caller starts speaking. |
| `recording.enabled` | `false` | hot | Record each bridged call as 16-bit PCM WAV at `sample_rate`. |
| `recording.dir` | `./voiceai-recordings` | hot | Local recording and staging directory. |
| `recording.storage` | `local` | hot | `local` keeps WAVs; `s3` uploads to `storage.s3` and removes the local copy. |
| `recording.retention` | `24h` | hot | Expired local recordings are pruned when a new one starts, 1m–168h. |
| `recording.max_duration` | `1h` | hot | Recording duration cap, 1m–6h. |
| `recording.duplex` | `false` | hot | Write a stereo WAV with the caller in the left channel and backend playback in the right channel; `false` records mono caller audio. |
| `transcribe.enabled` | `false` | hot | Post each completed recording to the ASR endpoint. Requires `recording.enabled`. |
| `transcribe.endpoint` | empty | hot | Absolute `http` or `https` URL receiving the WAV body. |
| `transcribe.headers` | empty | hot | Extra request headers. Newlines are rejected. |
| `transcribe.timeout` | `60s` | hot | ASR request timeout, 1s–5m. |
| `transcribe.language` | empty | hot | Optional language tag stored on written segments. |

Per-call `headers` credentials should come from the environment; the status endpoint always redacts userinfo, query strings, and fragments.

## Protocol

The `liveforge` protocol is one WebSocket per call. All binary messages are raw PCM16 little-endian, mono, 20 ms chunks at `sample_rate` (320 bytes at 8 kHz, 640 bytes at 16 kHz, 960 bytes at 24 kHz).

The first message is JSON:

```json
{"type":"start","stream_key":"sip/1001","call_id":"6f1c...","direction":"inbound","codec":"G711U","sample_rate":16000,"channels":1,"format":"pcm_s16le"}
```

`call_id` is included when the call is known to the SIP gateway. After a reconnect the same `start` is sent with `"resume": true`; the backend should treat it as a continuation of the same call, not a new one.

After that:

- **LiveForge → backend**: binary PCM of the remote party's audio, as it is published into the call's stream.
- **Backend → LiveForge**: binary PCM to play to the remote party. LiveForge encodes it with the call's negotiated codec and sends one 20 ms RTP frame per tick from a bounded playback queue (about two seconds).
- **Backend → LiveForge (text)**: `{"type":"clear"}` discards queued playback audio for barge-in; `{"type":"dtmf","digit":"5","duration_ms":160}` sends an in-dialog SIP INFO DTMF relay; `{"type":"transfer","target":"sip:1002@example.com"}` asks the SIP peer to transfer the call; `{"type":"mark","name":"greeting"}` asks for a playback receipt; `{"type":"stop"}` ends the bridge for this call.
- **LiveForge → backend (text)**: `{"type":"mark","name":"greeting","played":true}` acknowledges a mark once the backend audio queued ahead of it has played out (or immediately when nothing is queued); `{"type":"dtmf","digit":"5","duration_ms":160}` forwards a DTMF digit received in an in-dialog SIP INFO; with `vad.enabled`, `{"type":"speech_start","barge_in":true}` and `{"type":"speech_end"}` report speech edges.

Mark receipts use a playback estimate: each accepted backend payload adds its duration to the queue, and the receipt is emitted when that audio would have played. A `clear` settles every pending mark immediately because the dropped audio can never reach the listener. At most 128 marks may be pending; the oldest is evicted when the limit is reached. Playback rejected by the gateway does not queue duration, so a following mark is acknowledged immediately.

When the bridge ends (call hangup or `stop`), LiveForge sends `{"type":"stop"}` and closes with a normal status. A transient disconnect closes the socket without `stop` so the backend can resume.

## Twilio Media Streams compatibility

With `protocol: twilio`, LiveForge connects to `endpoint` as the Twilio side of a Media Streams session, so a backend built on Pipecat's Twilio serializer (or any Twilio-compatible agent framework) can accept the call. The wire format is Twilio Media Streams JSON in text frames: 8 kHz μ-law mono carried as base64, 160-byte (20 ms) chunks. `sample_rate` must stay at 8000.

LiveForge sends:

- `{"event":"connected","protocol":"Call","version":"1.0.0"}` when the socket opens.
- `{"event":"start","sequenceNumber":"1","streamSid":"MZ...","start":{"streamSid":"MZ...","accountSid":"AC...","callSid":"...","tracks":["inbound"],"mediaFormat":{"encoding":"audio/x-mulaw","sampleRate":8000,"channels":1},"customParameters":{...}}}`. `callSid` is the SIP call ID when known (otherwise a stable `CA...` identifier) and `streamSid` is a stable `MZ...` identifier. `customParameters` carries `stream_key`, `call_id`, `direction`, and, when applicable, `resume: "true"` after a reconnect and `aigc_notice`.
- `{"event":"media","sequenceNumber":"2","streamSid":"MZ...","media":{"track":"inbound","chunk":"1","timestamp":"0","payload":"<base64 μ-law>"}}` for caller audio, in 20 ms chunks with a 20 ms `timestamp` step.
- `{"event":"dtmf","sequenceNumber":"...","streamSid":"MZ...","dtmf":{"track":"inbound_track","digit":"5"}}` for a digit received from the caller.
- `{"event":"mark","sequenceNumber":"...","streamSid":"MZ...","mark":{"name":"greeting"}}` as a playback receipt. Speech events and transfer requests have no Media Streams equivalent and are not sent.
- `{"event":"stop","sequenceNumber":"1","streamSid":"MZ...","stop":{"accountSid":"AC...","callSid":"..."}}` when the call ends.

LiveForge accepts:

- `{"event":"media","media":{"payload":"<base64 μ-law>"}}` — agent audio to play into the call; it is decoded, encoded into the call codec, and recorded in the right channel in duplex mode.
- `{"event":"mark","mark":{"name":"..."}}` — request a playback receipt; the receipt is sent as a Twilio `mark` event once queued audio has played.
- `{"event":"clear"}` — discard queued playback and settle pending marks.
- `{"event":"stop"}` — end the bridge for this call.

### Hang-up endpoint

Pipecat's Twilio serializer hangs up by calling `POST /2010-04-01/Accounts/{account_sid}/Calls/{call_sid}` with HTTP Basic credentials and form field `Status=completed` (or `canceled`; empty is also accepted) on its configured `base_url`. LiveForge serves that endpoint as a self-authenticated handler, so it does not require a liveforge bearer token or console session:

- The endpoint responds `404` (`code: 20404`) unless `voiceai.protocol: twilio` and `voiceai.twilio.auth_token` are set.
- Basic auth username must equal `account_sid` and the password must equal `voiceai.twilio.auth_token`; failures return `401` (`code: 20003`) with a `WWW-Authenticate: Basic` challenge. When `voiceai.twilio.account_sid` is configured, the path's account SID must match it.
- A matching bridge (by SIP call ID or the synthetic `CA...` call SID) is stopped, its SIP call is hung up, and the call's quota slot is released. Unknown call SIDs return `404` (`code: 20404`) so clients treat the call as already finished. Success returns `200` with `{"sid","account_sid","status":"completed","uri"}`.

## Call codecs

The backend exchanges PCM16 little-endian, mono audio at `voiceai.sample_rate`: 8 kHz by default and always with `twilio`; 16 or 24 kHz with the `liveforge` protocol for wideband backends. The bridge converts the call's negotiated codec to and from that stream, resampling with a pure-Go linear resampler:

| Call codec | Build | Decode | Encode |
| --- | --- | --- | --- |
| PCMU / PCMA (G.711) | any | pure Go, 8 kHz, resampled to `sample_rate` | resampled from `sample_rate` to 8 kHz, 20 ms payloads |
| G.722 | `-tags audiocodec` (CGO + FFmpeg) | FFmpeg, resampled 16 kHz → `sample_rate` | resampled `sample_rate` → 16 kHz, 20 ms packets (160 bytes) |
| Opus | `-tags audiocodec` (CGO + FFmpeg) | FFmpeg, resampled 48 kHz → `sample_rate` | resampled `sample_rate` → 48 kHz, mono, 20 ms packets |

The `start` message reports the call codec in `codec`; `sample_rate`, `channels`, and `format` always describe the PCM the backend exchanges. Portable builds reject G.722 and Opus calls with an `unsupported call codec ... needs the audiocodec build tag` status error while still publishing the call audio into the stream.

Outbound interactive calls offer the codecs configured in `sip.gateway.codecs` in Opus, G.722, PCMA, PCMU order. Portable builds offer G.711 only, regardless of configuration. Inbound calls use the normal gateway codec negotiation, so a G.722 or Opus call reaches the bridge only when that codec is configured and the build can transcode it.

## Outbound calls

```bash
curl -s -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"target":"sip:1002@example.com"}' \
  "http://127.0.0.1:8090/api/v1/voiceai/calls"
```

`POST /api/v1/voiceai/calls` (`voiceai:call`, audited) dials the target with a PCMA/PCMU offer, publishes the remote side into a fresh stream, and attaches the voice bridge with `direction: "outbound"`. Omit `stream_key` to generate one under `voiceai.outbound.stream_prefix`. The call must still be answered by the peer before the request returns; a rejected INVITE produces a `502`.

The target must match a pattern in `voiceai.outbound.allowlist` (case-insensitive globs; `*` allows every target, and an empty list denies everything). Accepted dials are bounded by `voiceai.outbound.rate_limit` per `voiceai.outbound.rate_window` using a sliding window. A target outside the allowlist returns `403` and increments `dial_rejects`; an exhausted rate limit or quota returns `429` and increments `dial_rate_limited`. The `liveforge_dial_voice_call` MCP tool applies the same checks and additionally requires `confirm: true`.

`GET /api/v1/voiceai/calls` (`server:read`) lists active bridges with `stream_key`, `call_id`, `direction`, `publisher_id`, `state` (`connected` or `reconnecting`), `started_at`, `reconnects`, and `frames_sent`.

`DELETE /api/v1/voiceai/calls/{call_id}` (`voiceai:call`, audited) stops the bridge and hangs up the SIP dialog. The SIP gateway's own `DELETE /api/v1/sipgateway/calls/{call_id}` remains available for calls that are not bridged.

## DTMF

Inbound DTMF is accepted from in-dialog SIP INFO with `application/dtmf-relay` bodies (`Signal=5`, optional `Duration`), or a bare `application/dtmf` body. Digits `0-9`, `*`, `#`, and `A-D` are forwarded to the backend and also emitted as the `on_dtmf` notify event (`call_id`, `digit`, `duration_ms`).

Outbound DTMF uses the backend `dtmf` control message; LiveForge sends a SIP INFO to the dialog's remote target with the call's negotiated dialog headers. Both directions use `SIP INFO`; RFC 4733 RTP telephone-events are not depacketized.

## Transfer

Backend text `{"type":"transfer","target":"sip:1002@example.com"}` sends an in-dialog SIP `REFER` with `Refer-To: <sip:1002@example.com>` to the call's remote party. The peer (usually a PBX) performs the transfer; LiveForge keeps bridging until the dialog ends. The target uses the same rules as outbound dialing: a bare user resolves against `sip.domain`, and only plain ASCII `sip:` URIs are accepted.

The target must match `voiceai.transfer.allowlist` (same glob rules as outbound; an empty list denies every transfer) and is bounded by `voiceai.transfer.rate_limit` per `voiceai.transfer.rate_window`. Rejected transfers increment `transfer_rejects` and do not contact the gateway; rate-limited ones increment `transfer_rate_limited`.

## Recording and transcription

With `recording.enabled`, each bridged call records 16-bit PCM WAV at `sample_rate`. By default the WAV is mono and holds the remote party's audio (the stream that feeds the backend): the caller side, which is what ASR needs. With `recording.duplex: true` the WAV is stereo with the caller in the left channel and backend playback (the agent) in the right channel, so both sides of the conversation are preserved. Writes stop at `max_duration`; local files older than `retention` are pruned when a new recording starts. With `recording.storage: s3`, the completed file is uploaded as `voiceai/<name>.wav` under `storage.s3.prefix` and the local copy is removed.

With `transcribe.enabled`, the completed WAV is posted to `transcribe.endpoint` with `Content-Type: audio/wav` and any configured headers. The response is bounded to 1 MiB and must be JSON:

```json
{"segments":[{"start_ms":0,"end_ms":1200,"text":"hello","speaker":"caller","confidence":0.9}]}
```

A single `{"text":"..."}` response is also accepted and becomes one segment covering the recording. Segments are written into the `transcript` module under the call's stream key with source `voiceai`, stable IDs (`call-<call_id>-<n>`), so a retried upload replaces rather than duplicates them. Reading them uses the normal transcript API or the `liveforge_get_transcript` MCP tool. The transcript module must be enabled; otherwise transcription fails and is counted in `transcribe_failures`. The response may also include an optional `gen_ai` object (`operation`, `provider`, `request_model`, `response_model`, `input_tokens`, `output_tokens`) that feeds the opt-in OTel GenAI histograms; it is ignored when malformed. See [ai-metrics.md](ai-metrics.md).

With `aigc_notice.enabled`, the notice text is added to the backend `start` message (`aigc_notice`, and `customParameters.aigc_notice` in Twilio mode). When `aigc_notice.audio` is set, that 16-bit mono PCM WAV (8, 16, or 24 kHz, up to 30 seconds) is resampled to the bridge rate and played to the caller before the backend is dialed.

## Behavior

- An inbound bridge is started from the stream's publish event and stops with the publish-stop event. A replacement publisher never inherits the old bridge.
- If the backend is unreachable or drops the socket, the bridge retries with 1s, 2s, 4s, … backoff capped by `reconnect_max_delay` while the call is up, resuming with `"resume": true` (native) or `customParameters.resume: "true"` (Twilio). While disconnected, call audio is dropped instead of queued, so the backend only receives live audio after resume.
- Gaps caused by ring-buffer overwrite are skipped; the call is not dropped.
- `reconnect: false` restores the old behavior: one connection per call, and the bridge ends on the first disconnect.

## Endpoint

`GET /api/v1/voiceai/status` requires `server:read` and uses `Cache-Control: no-store`. It reports `enabled`, a credential-redacted `endpoint`, `protocol`, `sample_rate`, `stream_pattern`, `outbound_enabled`, `outbound_stream_prefix`, `active_calls`, `frames_sent`, `bytes_sent`, `playback_frames`, `clears`, `reconnects`, `speech_starts`, `barge_ins`, `dtmf_received`, `dtmf_sent`, `transfers`, `transfer_rejects`, `transfer_rate_limited`, `dial_rejects`, `dial_rate_limited`, `marks`, `recordings`, `recording_ms`, `transcriptions`, `transcribe_failures`, `archive_failures`, `dropped`, `quota_rejects`, `consent_skips`, `aigc_notice_enabled`, `aigc_notices`, and a bounded `last_error`.

When the metrics module is enabled, latency histograms are also exported: `liveforge_voiceai_turn_seconds` (VAD `speech_end` to first agent audio queued), `liveforge_voiceai_bargein_seconds` (caller speech onset to playback cleared), and `liveforge_voiceai_asr_seconds{result}` (recording transcription round-trip). See [ai-metrics.md](ai-metrics.md) for buckets, labels, and acceptance queries.

## Limits

- Portable builds bridge G.711 (PCMU, PCMA) only. G.722 and Opus need `-tags audiocodec` with CGO and FFmpeg; the call itself is still published, but the bridge ends with an `unsupported call codec` status error when the build cannot transcode it.
- The playback queue holds about two seconds; excess backend audio is dropped.
- Recording stores audio at `sample_rate`; mono records the caller only, `duplex: true` records caller left and agent right.
- Transcription needs the `transcript` module; without it, recordings are still written or archived.
- DTMF is SIP INFO only; RTP telephone-event (RFC 4733) packets are ignored.
- VAD and recording run on the converted bridge-rate PCM frame clock.
- Twilio compatibility is limited to the Media Streams WebSocket protocol and the hang-up REST endpoint; Twilio account credentials are not needed to place or receive SIP calls.
- MCP tools `liveforge_dial_voice_call` and `liveforge_hangup_voice_call` require `confirm: true`; outbound dials and transfers are also subject to their allowlists and rate limits.

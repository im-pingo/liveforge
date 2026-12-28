# GB28181 Voice Broadcast And Upper-Platform Cascade

Two optional GB28181 features close the loop between AI events and field
devices:

- **Voice broadcast** plays text or audio through a camera or intercom
  speaker. Text goes through an external OpenAI-compatible text-to-speech
  endpoint; LiveForge never runs a speech model in-process. `alarm_enrich` can
  use it to speak an announcement for each enriched alarm.
- **Cascade** registers LiveForge as a lower-level platform on an upper
  GB28181 platform (issue #18). The upper platform sees LiveForge's registered
  channels in its catalog, can play them live, and can send PTZ commands that
  LiveForge forwards to the owning device.

Both features are disabled by default and need `gb28181.enabled`. All their
settings need a restart, except the alarm announcement text and cooldown.

## Voice broadcast

### Flow

1. `POST /api/v1/gb28181/channels/{channel_id}/broadcast` resolves the
   channel to its registered device.
2. Text is synthesized through `gb28181.voice_broadcast.tts_url`. Uploaded
   audio is decoded directly. Both are resampled to 8 kHz mono and cut to
   `max_audio_duration`.
3. LiveForge sends a MANSCDP `Broadcast` Notify (`SourceID` = `sip.server_id`,
   `TargetID` = the channel) and waits up to `invite_timeout` for the
   device's audio INVITE.
4. The INVITE is accepted only when its From user is the device or channel
   ID, or it comes from the device's registered IP. LiveForge answers with
   a `sendonly` G.711 offer, preferring `codec` (`pcma` or `pcmu`) when the
   device offers both.
5. The request returns `200` with `state: streaming` once the dialog is
   up. LiveForge then streams 20 ms RTP frames (160 bytes, PT 8 or 0) and
   sends BYE after the last frame. A device BYE stops playback early.

A new broadcast on the same channel replaces the old one: an active
broadcast is stopped, and a request still waiting for the device INVITE
gets `409`.

### Configuration

```yaml
gb28181:
  enabled: true
  voice_broadcast:
    enabled: true
    # OpenAI-compatible speech endpoint. Leave empty to allow only uploaded audio.
    tts_url: "http://127.0.0.1:8000/v1/audio/speech"
    # Inject the bearer token from the environment; never commit it.
    tts_token: "${LIVEFORGE_TTS_TOKEN}"
    tts_model: "tts-1"
    tts_voice: "alloy"
    tts_timeout: 15s
    invite_timeout: 10s
    max_text_length: 500
    max_audio_duration: 60s
    codec: pcma
```

| Field | Default | Meaning |
| --- | --- | --- |
| `enabled` | `false` | Turns on the broadcast endpoints and the INVITE handling. |
| `tts_url` | empty | Absolute `http`/`https` URL. Empty means text requests fail with `502`. |
| `tts_token` | empty | Sent as `Authorization: Bearer ...`. The config API redacts it. |
| `tts_model`, `tts_voice` | empty | Passed through to the TTS request. |
| `tts_timeout` | `15s` | Limit for one synthesis request, 1s–1m. |
| `invite_timeout` | `10s` | Wait for the device audio INVITE, 1s–1m. |
| `max_text_length` | `500` | Characters (runes) per text request, 1–2000. |
| `max_audio_duration` | `60s` | Longer audio is cut, 1s–5m. |
| `codec` | `pcma` | Preferred G.711 codec. |

The TTS request is `POST tts_url` with
`{"model", "input", "voice", "response_format": "wav"}`. The response must be
WAV (PCM16, mono or stereo, any sample rate) or raw PCM16 (`audio/l16`,
`audio/pcm`; add `;rate=N` when it is not 8000). Responses over 8 MiB are
rejected. MP3, Opus and other compressed formats are not decoded. Any server
that speaks this contract works, including a local Piper or Kokoro wrapper
or a hosted OpenAI-compatible endpoint.

### API

Speak text (`gb28181:control`):

```bash
curl -s -X POST \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"text":"Please leave the restricted area."}' \
  "http://127.0.0.1:8090/api/v1/gb28181/channels/34020000001320000001/broadcast"
```

```json
{
  "id": "4f1c...@10.0.0.9",
  "device_id": "34020000001110000001",
  "channel_id": "34020000001320000001",
  "text": "Please leave the restricted area.",
  "codec": "pcma",
  "audio_bytes": 14400,
  "duration_ms": 1800,
  "state": "streaming"
}
```

Play a prerecorded WAV file:

```bash
curl -s -X POST \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: audio/wav" \
  --data-binary @warning.wav \
  "http://127.0.0.1:8090/api/v1/gb28181/channels/34020000001320000001/broadcast"
```

Any other content type is read as raw audio: WAV (detected by its RIFF
header) or little-endian PCM16 (`audio/l16;rate=16000`, `audio/pcm`,
`application/octet-stream`). Uploads are limited to 16 MiB; JSON bodies to
64 KiB.

| Status | Meaning |
| --- | --- |
| `200` | The device accepted the audio dialog; playback continues in the background. |
| `400` | Missing or empty text and audio, text too long, or audio that cannot be decoded. |
| `404` | Unknown channel. |
| `409` | Stopped or replaced before the device answered. |
| `413` | Upload larger than 16 MiB. |
| `500` | The Broadcast Notify could not be sent, or no RTP port was free. |
| `502` | TTS failed, or the device offered no G.711 codec or no usable media address. |
| `503` | `voice_broadcast.enabled` is false. |
| `504` | No device INVITE within `invite_timeout`. |

Stop a pending or active broadcast with
`DELETE /api/v1/gb28181/channels/{channel_id}/broadcast` (`gb28181:control`,
`404` when nothing is running). List them with
`GET /api/v1/gb28181/broadcasts` (`gb28181:read`). The list shows `state`
(`inviting`, `streaming`, `completed`, `stopped`, `failed`), `frames_sent`,
`duration_ms`, and a bounded `last_error`.

### Device side

The device must support GB/T 28181 voice broadcast: it must answer a
Broadcast Notify with an audio INVITE. Many IPCs need a firmware switch for
"audio output" or "two-way audio" before they do this. The INVITE's media
port must accept UDP RTP from LiveForge's RTP port range. TCP media for
broadcast is not supported.

## Alarm announcements

`alarm_enrich.broadcast` speaks each enriched alarm on the same channel that
was snapshotted:

```yaml
alarm_enrich:
  enabled: true
  broadcast:
    enabled: true
    text: "Warning: alarm type {type} on camera {device_id}. You are being recorded."
    cooldown: 30s
```

Placeholders: `{alarm_id}`, `{device_id}`, `{priority}`, `{method}`, `{type}`,
`{alarm_time}`, `{stream_key}`. `cooldown` (0s–1h, default `30s`) limits
announcements per stream; `0` announces every alarm. Turning the
announcement on needs `gb28181.voice_broadcast.enabled` and a restart.
`text` and `cooldown` reload without a restart.

The announcement runs inside the enrichment job, after the snapshot and
clip, with its own `alarm_enrich.timeout` bound. It holds an enrichment
worker until the device accepts the audio dialog, so keep `workers` above 1
when alarms are frequent. The enriched event (`on_alarm_enriched`)
includes `broadcast` (the accepted result) or `broadcast_error`. A failed
announcement never blocks the event. `GET /api/v1/alarm-enrich/status` adds
`broadcast_enabled`, `broadcasts`, `broadcast_skipped` (cooldown, empty
rendered text, or no broadcast service), and `broadcast_failed`.

A typical AI shouting loop: an external vision backend raises a device alarm,
or a webhook consumer reacts to `on_analysis`. Alarm enrichment then
snapshots the camera and speaks the warning on its speaker, and the webhook
gets both the evidence and the result of the announcement.

## Upper-platform cascade

### What LiveForge does

- **Registration.** LiveForge sends REGISTER to `upper_sip_addr` as
  `local_sip_id` (default `sip.server_id`). It answers one MD5 digest
  challenge (`401 WWW-Authenticate` or `407 Proxy-Authenticate`, with or
  without `qop=auth`) using `password`. It refreshes at half the granted
  `Expires` and retries failures with backoff from 2 s up to 30 s. On
  shutdown it sends a best-effort `Expires: 0`.
- **Keepalive.** It sends a MANSCDP `Keepalive` MESSAGE every
  `keepalive_interval`. Three failures in a row mark the registration lost
  and trigger a new REGISTER.
- **Catalog and DeviceInfo.** It answers `Query` messages from the upper
  platform with `200` and then a `Response` MESSAGE. The Catalog lists every
  registered channel whose ID starts with `channel_prefix` (all channels when
  the prefix is empty).
- **PTZ.** It forwards `DeviceControl` commands for an advertised channel
  unchanged to the device that owns the channel.
- **Live play.** An INVITE from the upper platform for an advertised channel
  gets a `sendonly` `PS/90000` answer. Offered audio is answered with
  port 0. If the upper offer carries a GB28181 `y=` SSRC, LiveForge reuses
  it; otherwise it picks a live-range SSRC and puts it in its own `y=` line.
  The relay reuses the channel's published stream when one exists; otherwise
  it invites the downstream device. It waits up to 10 s for H.264 video, then
  sends PS over UDP RTP. G.711A audio passes through, other audio is
  converted to G.711A on `audiocodec` builds, and a video-only source relays
  as video-only PS. A source whose audio cannot become G.711A fails the
  relay.
- **Teardown.** A BYE from the upper platform stops the relay and releases a
  downstream dialog that the relay opened. When the downstream session ends
  first, LiveForge sends BYE to the upper platform.

Requests count as coming from the upper platform only when the From user is
`upper_sip_id` and, when `upper_sip_addr` is an IP literal, the packet comes
from that IP. A downstream device cannot pose as the upper platform by
forging From. With a DNS name in `upper_sip_addr`, only the SIP ID is
checked, so prefer an IP literal.

### Configuration

```yaml
sip:
  enabled: true
  listen: "0.0.0.0:5060"
  server_id: "34020000002000000001"
  domain: "3402000000"
gb28181:
  enabled: true
  cascade:
    enabled: true
    upper_sip_id: "44010000002000000001"
    upper_sip_domain: "4401000000"
    upper_sip_addr: "10.20.0.5:5060"
    # Inject the registration password from the environment.
    password: "${LIVEFORGE_GB_CASCADE_PASSWORD}"
    local_sip_id: "34020000002000000001"
    register_expires: 3600s
    keepalive_interval: 60s
    channel_prefix: ""
```

| Field | Default | Meaning |
| --- | --- | --- |
| `upper_sip_id` | required | SIP ID of the upper platform. |
| `upper_sip_domain` | `sip.domain` | Domain used in From/To. |
| `upper_sip_addr` | required | `host:port` of the upper platform. |
| `password` | empty | Digest password. The config API redacts it. |
| `local_sip_id` | `sip.server_id` | Device ID LiveForge registers with. |
| `register_expires` | `3600s` | Requested lifetime, 60s–24h. |
| `keepalive_interval` | `60s` | 5s–10m. |
| `channel_prefix` | empty | Advertise and allow control of matching channel IDs only. |

The REGISTER Contact uses the SIP listen address, or the detected local IP
when listening on `0.0.0.0`. The upper platform must be able to reach that
address on UDP. Relay RTP leaves from the GB28181 RTP port range.

### Status

```bash
curl -s -H "Authorization: Bearer $TOKEN" \
  "http://127.0.0.1:8090/api/v1/gb28181/cascade"
```

`GET /api/v1/gb28181/cascade` (`gb28181:read`) reports `registered`,
`expires_at`, `last_register_at`, `last_keepalive_at`, a bounded
`last_error`, and the counters `registrations`, `register_failures`,
`keepalives`, `keepalive_failures`, `invites`, and `relay_failures`. It also
lists active relay `sessions` (`upper_call_id`, `channel_id`, `device_id`,
`stream_key`, `state` = `connecting`/`relaying`/`stopped`/`failed`). When
cascade is disabled it returns `{"enabled": false, "sessions": []}`.

### Troubleshooting

| Symptom | Check |
| --- | --- |
| `register_failures` grows, `last_error` shows `REGISTER rejected: 403` | Wrong `local_sip_id`, `password`, or the upper platform has not added LiveForge as a lower platform. |
| `invalid digest challenge` | The upper platform requested an algorithm other than MD5. Only MD5 is supported. |
| Registered but the catalog is empty | No devices are registered with LiveForge, or `channel_prefix` filters them all out. |
| INVITE answered but no video upstream | `relay_failures` and `last_error`. `produced no video within 10s` means the downstream device never sent H.264 PS. H.265 sources cannot be relayed. |
| INVITE gets `488` | Playback or Download was requested (recordings are not proxied), or the offer has no usable video port. |
| Upper platform drops the RTP | Its firewall or NAT blocks the RTP port range, or it expects TCP media. Only UDP RTP is sent. |

## Limits

- Voice broadcast sends only G.711 over UDP. The device must answer the
  Broadcast Notify with an INVITE; the platform-initiated broadcast INVITE
  variant and TCP media are not implemented.
- Broadcast and cascade state is per process and in memory. With several
  nodes, call the node where the device is registered.
- Cascade supports one upper platform, live Play only (no Playback, Download,
  or recording queries), and forwards only `DeviceControl` commands. It does
  not forward the upper platform's own voice broadcast to devices.
- Relayed video is H.264 only, and relayed audio is G.711A.
- Tests use in-process fake SIP peers. Real IPC and upper-platform
  interoperability has not been verified for this release; check your
  device firmware before relying on it.

## Local development

`configs/liveforge.yaml` is a local-development sample: TLS and API auth are
off and the console uses `admin/admin`. Keep it on localhost. Before you
expose LiveForge to devices or an upper platform, enable `api.auth` and TLS,
and inject `tts_token` and `password` from the environment.

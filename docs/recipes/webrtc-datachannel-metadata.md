# WebRTC DataChannel Timed Metadata

The optional `webrtc.metadata_channel` feature lets a WHEP viewer receive timed
events over a DataChannel on the same PeerConnection. It is the lowest-latency
delivery path for AI overlays: an external backend posts an event to
`POST /api/v1/metadata/{stream_key}` and connected viewers receive it
immediately, without waiting for the next media segment.

LiveForge does not run a model. It validates, stores, and forwards events; the
client owns rendering and alignment against its media clock.

## Requirements

- `http_stream.metadata.enabled: true` — the ingest API and fMP4 delivery.
- `webrtc.metadata_channel.enabled: true` — DataChannel forwarding.
- WHEP playback. The DataChannel rides the existing WebRTC PeerConnection.

## Client setup

Create the channel **before** generating the offer. WHEP has no renegotiation
path, so a channel created after the answer never reaches the server.

```js
const pc = new RTCPeerConnection();
const dc = pc.createDataChannel("liveforge.metadata");
dc.onmessage = (event) => {
  const message = JSON.parse(event.data);
  if (message.type === "metadata") {
    applyOverlay(message.event);
  }
};
// Add recvonly transceivers, then create the offer and POST it to
// /webrtc/whep/{stream_key}.
```

Only channels labeled `liveforge.metadata` are accepted; other labels are
ignored. A WHEP answer cannot add a data-channel m-section that the offer does
not already contain.

## Message format

Each event is one JSON text message:

```json
{
  "type": "metadata",
  "stream_key": "live/camera1",
  "event": {
    "time_ms": 12000,
    "duration_ms": 500,
    "scheme_id_uri": "urn:liveforge:ai",
    "value": "detection",
    "id": 7,
    "data": {"label": "person", "score": 0.97, "box": [0.2, 0.3, 0.4, 0.5]}
  }
}
```

`time_ms` and `duration_ms` use the stream's media DTS domain, matching the
`analyze` `dts_ms` and subtitle cue domains. `data` is the JSON value posted to
the ingest API, byte-for-byte.

## Delivery semantics

- Fan-out is synchronous from the ingest request, so events in one request
  arrive in order. Concurrent requests are not ordered against each other.
- Each channel has a 64-message queue. A slow viewer drops its own queued
  events instead of blocking media or other viewers.
- Sends are skipped while the channel is not open or its buffered amount
  exceeds 256 KiB.
- Delivery is live-only. Events are not replayed to viewers that connect later;
  use the HLS WebVTT rendition or the retained `GET /api/v1/metadata/{stream_key}`
  view for post-hoc access.
- The feature flag is hot: it is checked when a channel is accepted and on
  every fan-out.

## Configuration

```yaml
webrtc:
  metadata_channel:
    enabled: true
```

The channel works alongside the fMP4 `emsg` delivery described in
[fMP4 timed metadata](timed-metadata.md); both consume the same posted events.

## Verification

```bash
CGO_ENABLED=0 go test ./module/webrtc -run 'TestWHEPMetadataDataChannel' -count=1
```

# Content Protection: DRM, Forensic Watermarking, Geo-Restriction, and SSAI

LiveForge does not encrypt outputs, issue DRM licenses, embed per-viewer
watermarks, ship a GeoIP database, or stitch ads. It is the live origin and
control plane: publish and subscribe authorization, viewer tokens, signed
replay links, AIGC labels, restream, and timed metadata. This recipe shows
where an external packager, license server, CDN, watermark service, or
ad-stitching service connects, and which LiveForge settings hold the origin
closed while it does.

Examples use the loopback management listener. The checked-in
`configs/liveforge.yaml` disables authentication and TLS and uses `admin/admin`;
never expose it publicly. Start from `liveforge init` (see
[cli-setup.md](cli-setup.md)).

## What LiveForge provides

| Capability | Where it applies |
| --- | --- |
| Publish authorization | `auth.publish.mode`: `token`, `callback`, or `token+callback` before a publisher is admitted |
| Subscribe authorization | `auth.subscribe.mode`: `token`, `callback`, or `token+callback` before any viewer is admitted |
| Viewer tokens | `POST /api/v1/watch/tokens` mints a short-lived HS256 `subscribe` JWT for one stream key; the official player appends `?token=` to WHEP, HLS playlist/segment/init, and FLV requests |
| Signed replay links | HMAC-SHA256 links with TTL, listed and revocable; see [replay-library.md](replay-library.md) |
| AIGC labels | In-band keyframe SEI, fMP4 `emsg`, HLS `EXT-X-DATERANGE`, and a burn-in cue; see [aigc-labeling.md](aigc-labeling.md) |
| Restream | `restream` forwards a publishing stream without transcoding to external RTMP, RTMPS, or SRT destinations; see [restream.md](restream.md) |
| Timed metadata | `POST /api/v1/metadata/{stream_key}` places fMP4 `emsg` events ahead of the matching segment; see [timed-metadata.md](timed-metadata.md) |

None of these is DRM. Viewer tokens and signed links gate URLs; they do not
encrypt media, and anyone who obtains a segment keeps it.

## DRM with an external packager and license server

LiveForge serves cleartext RTMP, RTSP, SRT, HTTP-FLV, WS-FLV, TS, fMP4, HLS,
LL-HLS, DASH, and WHEP/WebRTC outputs, and the official
`liveforge-player.js` has no EME/MediaKeys code. Encrypted playback therefore
runs through an external packager:

1. Keep the LiveForge origin on a private interface or network. Bind the HTTP
   and WebRTC listeners to loopback or a private address and reach them only
   through the packager or a firewall rule.
2. Push or pull the clear stream into the packager. Either configure a
   `restream` destination (`rtmp://`, `rtmps://`, or `srt://`) to the
   packager's ingest, or let the packager pull LL-HLS/FLV from the origin with
   a viewer token (`?token=`) when subscribe auth is in `token` or
   `token+callback` mode.
3. The packager produces CENC-encrypted CMAF for HLS (FairPlay or Widevine)
   and/or DASH (Widevine or PlayReady), rotates keys, and writes encrypted
   segments to a CDN or object store. A license server issues keys to players
   only after your own session check.
4. Serve the encrypted manifests and segments from the packager's output, not
   from LiveForge. Use a DRM-capable player (native platform players or
   hls.js/dash.js with EME) for those URLs; `/watch` and `/embed` play only
   cleartext streams.

If a cleartext output must stay reachable, protect it with subscribe auth:
`token` mode requires `?token=` on every playlist, segment, and init request,
and `POST /api/v1/watch/tokens` bounds TTLs to 30–86400 seconds. Use the
shortest TTL your session model allows; query strings appear in proxy logs,
browser history, and referrers.

## Forensic watermarking with an external service

LiveForge does not embed per-session or per-viewer watermarks. The AIGC burn-in
cue is a visible disclosure label, not a forensic mark. Two patterns work with
the existing modules:

- **Variant playlists (A/B watermarking)**: the external packager or CDN
  serves each session a different sequence of marked segments or playlists.
  The session identifier and the segment table stay in that service.
- **Per-session overlay**: an external service (or an external `ffmpeg`
  subprocess) reads the stream, overlays a session-specific text or image, and
  publishes or serves the marked output. The external-process pattern is the
  same one used by [multicamera-layout.md](multicamera-layout.md) and
  [vertical-reframing.md](vertical-reframing.md).

Viewer tokens are scoped to a stream key (`sub` is the stream key, `action` is
`subscribe`) and carry no viewer identity, so assign the session identifier in
your portal or watermark service and hand it to the packager or overlay
process yourself. LiveForge does not read or forward custom JWT claims.

## Geo-restriction

LiveForge has no built-in GeoIP lookup. Enforce regions at one of two points:

- **Subscribe auth callback**: set `auth.subscribe.mode: callback` (or
  `token+callback`) and point `auth.subscribe.callback.url` at your
  authorization service. LiveForge POSTs one JSON object per subscribe
  authorization:

  ```json
  {"stream_key":"live/demo","protocol":"http-flv","remote_addr":"203.0.113.10:51234","token":"","action":"subscribe"}
  ```

  The service answers HTTP `200` to admit and any other status to reject;
  `timeout` defaults to 3 seconds. `remote_addr` is the peer address LiveForge
  sees: behind a reverse proxy it is the proxy, so keep the media listener
  directly reachable or do the region check at the proxy instead.

  With `token+callback`, a valid token is admitted without calling the
  callback; the callback runs only when the token is missing or invalid. Use
  `callback` alone when every request must pass the region check, and validate
  the `token` field in your service when you also need tokens.

- **CDN or reverse proxy**: HTTP outputs authorize every playlist, segment, and
  init request, so a CDN or reverse proxy in front of the HTTP media listener
  can apply its region rules to each request without extra LiveForge
  configuration. Add only the proxy addresses to `limits.rate_limit.trusted_proxies`
  so rate limiting still sees the real client.

The HTTP authorize path runs on every playlist, segment, and init request in
`callback` mode. Cache GeoIP answers, keep the callback fast, and treat a
timeout as a rejection. GeoIP is an approximation; do not rely on it as the
only access control for paid or licensed content.

## Server-side ad insertion (SSAI)

LiveForge does not stitch advertisements into a stream. Two integration
points:

- **External ad stitcher**: forward the stream with a `restream` destination
  to the stitcher's RTMP, RTMPS, or SRT ingest (or let it pull LL-HLS/FLV with
  a viewer token), and serve the stitched output from that service. Restream
  destinations are configured under `restream.destinations`, require a restart
  to change, and are reported through `GET /api/v1/restream/status`.
- **Break signaling**: post ad-break events with
  `POST /api/v1/metadata/{stream_key}` using a distinct `scheme_id_uri` such as
  `urn:example:ad-break` and the event time in the stream's media DTS
  milliseconds. fMP4 players receive them as `emsg` boxes ahead of the
  covering segment, and an ad-aware player or client-side ad component can act
  on them. Events are retained in a bounded per-stream ring and expire five
  minutes after posting.

The official player plays the stream without ad insertion; client-side ad
components are not part of this repository.

## Minimal origin example

```yaml
auth:
  enabled: true
  publish:
    mode: token
    token: {secret: "${PUBLISH_JWT_SECRET}", algorithm: HS256}
  subscribe:
    mode: token
    token: {secret: "${SUBSCRIBE_JWT_SECRET}", algorithm: HS256}
  # Switch to `callback` with a url to add a region check to every request:
  # subscribe:
  #   mode: callback
  #   callback: {url: "https://auth.internal.example/authorize", timeout: 2s}
api:
  listen: "127.0.0.1:8090"
  tls: true
limits:
  rate_limit:
    trusted_proxies: []
```

Bind media listeners to private addresses as well, and mint a viewer token for
the packager or player:

```bash
curl -sS -X POST http://127.0.0.1:8090/api/v1/watch/tokens \
  -H 'Authorization: Bearer <operator-or-admin-token>' \
  -H 'Content-Type: application/json' \
  -d '{"stream_key":"live/demo","ttl_seconds":600}'
```

## Errors

- A rejected subscribe authorization returns `403` for HTTP outputs (playlists,
  segments, init, FLV/TS/fMP4, WS-FLV, manifests) and rejects WHEP, RTMP,
  RTSP, and SRT subscribers; the log line names the stream and the rejection
  reason.
- `POST /api/v1/watch/tokens` returns `409` unless `auth.enabled` is true with
  subscribe mode `token` or `token+callback` and a non-empty
  `auth.subscribe.token.secret`; `400` covers invalid stream keys and TTLs
  outside 30–86400 seconds.
- A callback that times out or is unreachable fails closed: the subscriber is
  rejected.

## Related

- [Authentication and TLS](auth-and-tls.md)
- [Watch, embed, player, and SDKs](watch-embed-player.md)
- [Replay library and share links](replay-library.md)
- [AIGC labeling](aigc-labeling.md)
- [Restream](restream.md)
- [fMP4 timed metadata](timed-metadata.md)
- [Multi-camera layout compositor](multicamera-layout.md)
- [Vertical reframing](vertical-reframing.md)

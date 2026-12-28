# WebRTC WHIP and WHEP Conformance

WHIP is published as RFC 9725; WHEP is still the IETF draft
`draft-ietf-wish-whep-05`. This recipe records how LiveForge implements the
HTTP resource semantics of both outside offer/answer negotiation itself:
discovery methods, options advertisement, entity-tags, trickle ICE PATCH,
session lifetime, and the deliberate gaps. Media negotiation, playback startup,
and diagnostics are covered by
[WHIP H.265 + Opus playback](whip-h265-opus-playback.md) and
[WHIP Simulcast](whip-simulcast.md).

The checked-in sample configuration is for local development only: it disables TLS and authentication and uses the console credentials `admin/admin`. Never expose it publicly unchanged.

## HTTP resources

| Method and path | Result |
| --- | --- |
| `POST /webrtc/whip/{stream_key}` | `201` with `Content-Type: application/sdp`, `Location: /webrtc/session/{resource}`, and a strong `ETag`; answer media sections are `recvonly` |
| `POST /webrtc/whep/{stream_key}` | `201` with the same headers; answer media sections are `sendonly` |
| `GET` or `HEAD /webrtc/whip/{stream_key}` | `204` without content (RFC 9725 §4.1) |
| `GET` or `HEAD /webrtc/whep/{stream_key}` | `200` without content, with `Content-Type: application/sdp` and `Link: <urn:ietf:params:whep>; rel="profile"`; `HEAD` returns the same status and headers as `GET` (draft-ietf-wish-whep-05 §4.1, §4.2) |
| `GET` or `HEAD /webrtc/session/{resource}` | `204` for a known session, `404` otherwise |
| `OPTIONS /webrtc/whip/{stream_key}`, `OPTIONS /webrtc/whep/{stream_key}` | `200` with `Accept-Post: application/sdp` (RFC 9725 §4.2; draft-ietf-wish-whep-05 §4.4) |
| `OPTIONS /webrtc/session/{resource}` | `200` with `Accept-Patch: application/trickle-ice-sdpfrag` (RFC 5789 §3.1); the `status` sub-resource does not advertise `Accept-Patch` |
| `PATCH /webrtc/session/{resource}` | trickle ICE candidate exchange; see [Trickle ICE PATCH](#trickle-ice-patch) |
| `DELETE /webrtc/session/{resource}` | closes the session and returns `200` |
| `GET /webrtc/session/{resource}/status` | WHEP feed diagnostics (`409` for a WHIP session) |

CORS allows `GET, HEAD, POST, PATCH, DELETE, OPTIONS`, permits the `If-Match`
request header, and exposes `Location, Link, ETag, Accept-Post, Accept-Patch,
Retry-After`. CORS headers are added outside the per-IP signaling rate limiter
(`limits.rate_limit`), so a browser can also read a `429` response.

Preflight responses carry `Access-Control-Max-Age: 7200`, so a browser reuses a
preflight result for up to two hours (Chromium caps the value at 7200 seconds)
instead of sending `OPTIONS` before every request. Requests with a conditional
header are the exception: the Fetch standard sets a request that carries
`If-Match`, `If-None-Match`, `If-Modified-Since`, `If-Unmodified-Since`, or
`If-Range` to cache mode `no-store`, so Chromium sends a fresh preflight before
every `PATCH` or `DELETE` that includes `If-Match`. `OPTIONS` stays inside the
rate limiter like every other signaling request. A rate-limited preflight
returns `429`, which a browser reports as a CORS failure because a preflight
needs a `2xx` status, so size `limits.rate_limit` for the request rate of
browser clients.

### Session URLs and entity-tags

`{resource}` is an unguessable token of 32 lowercase hex digits (16 random
bytes). It is deliberately distinct from the session ID that the management
API and lifecycle events expose as the publisher or subscriber ID. Knowing that
ID, for example from a stream's publisher listing, does not allow probing,
patching, deleting, or reading the status of the session: those requests
return `404`. The `session_id` field of the WHEP status response is that
subscriber ID, so it cannot be turned into a session URL either. Clients must
use the `Location` value as returned and must not build session URLs from IDs.

Each `201` entity-tag is a quoted, strong value derived from 16 random bytes and
is fixed for the lifetime of the ICE session, because sessions never restart
ICE. Two sessions never share a tag.

### Create responses

- WHIP answers every sending audio and video m-line as `recvonly` (RFC 9725
  §4.3.1). An offer with more than one sending video or audio m-line, or with
  no sending audio or video m-line, returns `422` (`unsupported number of media
  tracks`, RFC 9725 §4.4.2). Simulcast offers allow one sending video m-line
  and at most one shared audio m-line.
- A section is active when its port is non-zero or it carries
  `a=bundle-only` (RFC 8843 §6), so a bundle-only second video still counts as a
  second sending track. A section's direction is its first direction
  attribute, then the session-level direction, then `sendrecv`; this is the
  same reading pion applies during negotiation, so validation and the answer
  cannot disagree on offers with duplicate direction attributes.
- WHEP answers every audio and video section as `sendonly`
  (draft-ietf-wish-whep-05 §4.3.6). A `sendrecv` section in the client offer is
  rewritten to `recvonly` before negotiation so pion cannot upgrade the answer
  to `sendrecv`; the rewritten section keeps exactly one direction attribute.
  `sendonly`, `recvonly`, rejected (`port 0` without `a=bundle-only`), and
  data-channel sections are left untouched.
- WHEP returns `409` with `Retry-After: 2` (draft-ietf-wish-whep-05 §4.3.9)
  when the stream is missing or not publishing, when no startup is available,
  and when the publisher or simulcast generation ends while the session is
  being set up. This replaces the earlier `404` for a missing stream and the
  earlier `503` for those generation races; `503` remains for capacity and
  draining.
- `Content-Type` is parsed as a media type: `application/sdp` matches
  case-insensitively and parameters are ignored, while values such as
  `text/plain; x=application/sdp` or `application/sdp-extra` return `415`. An
  offer above the 1 MiB limit returns `413`. Requested WHEP codecs that cannot
  negotiate still return `415`; this is an intentional API-compatibility choice
  kept from earlier releases and pinned by the Console contract tests.
- The answer waits for ICE gathering completion for at most 500 ms. Host and
  server-reflexive candidates gathered in that window are included in the
  answer; the server does not trickle candidates after the answer, so clients
  must configure STUN/TURN latencies they can tolerate in that window.

## Trickle ICE PATCH

`PATCH /webrtc/session/{resource}` accepts `application/trickle-ice-sdpfrag`
(RFC 8840) with `Content-Type` media-type parameters ignored. Responses:

| Condition | Status |
| --- | --- |
| Unknown session | `404` |
| `application/sdp` body (no server counter-offer is pending, WHEP §4.5.1) | `422` |
| Missing or other media type | `415` |
| `If-Match` lists neither `*` nor a tag that strongly matches the session entity-tag | `412` |
| Body larger than 64 KiB | `413` |
| Malformed fragment: not SDP `<type>=<value>` lines, empty body, empty or conflicting `ice-ufrag`/`ice-pwd`, more than 256 candidates, or a `candidate` line without the RFC 8839 §5.1 mandatory fields | `400` |
| Fragment carries new ICE credentials (ICE restart) | `422`; the existing session stays up (RFC 9725 §4.3.3) |
| Valid trickle candidates | `204` with no body and no `ETag` |

`If-Match` is evaluated with strong comparison against the session's quoted
entity-tag. Every `If-Match` field line and every comma-separated entry is
considered, so a tag list or repeated header lines work; weak `W/` tags never
match. An absent `If-Match` is accepted. This deliberately deviates from RFC
9725 §4.3.1, which answers a missing tag with `428`: each LiveForge session has
exactly one ICE session, so accepting untagged trickle requests cannot apply a
candidate to the wrong ICE session, and it keeps clients that never send
`If-Match` working.

A `candidate` line must carry the RFC 8839 §5.1 mandatory fields: foundation,
component ID, transport, priority, connection address, port, `typ`, and
candidate type. Transport and type are validated only as tokens, so a
well-formed candidate with an unsupported transport or an unresolvable address
is discarded silently by the ICE agent (RFC 9725 §4.3.2) instead of failing the
request.

Each session applies at most 256 remote candidates over all of its PATCH
requests. Candidates beyond that budget are discarded silently and the request
still returns `204`, so a client cannot grow server-side ICE state without
bound.

## Conformance matrix

| Requirement | Status | Evidence |
| --- | --- | --- |
| GET and HEAD on WHIP and WHEP endpoints and on session URLs succeed without content; unknown sessions return `404` (RFC 9725 §4.1; WHEP §4.1) | Supported | `TestWHIPAndWHEPResourcesAnswerGETWithoutContent` |
| WHEP GET and HEAD return `200` with `application/sdp` and the profile `Link`, HEAD with the same status and headers as GET; WHIP does not advertise the WHEP profile (WHEP §4.1, §4.2) | Supported | `TestWHEPHeadAdvertisesDiscoveryProfile`, `TestWHIPAndWHEPResourcesAnswerGETWithoutContent` |
| OPTIONS returns `200` with `Accept-Post` for endpoints and `Accept-Patch` for session URLs only, CORS allows and exposes the validators, and preflights carry `Access-Control-Max-Age` (RFC 9725 §4.2; WHEP §4.4; RFC 5789 §3.1) | Supported | `TestOptionsAdvertisesAcceptedMediaTypes` |
| Rate-limited `429` responses carry CORS headers | Supported | `TestOnReloadReplacesSignalingRateLimiter` |
| WHIP and WHEP `201` responses carry `Content-Type: application/sdp`, `Location`, and a unique strong `ETag` | Supported | `TestWHIPCreatedResponseCarriesStrongETagAndRecvonlyAnswer`, `TestWHEPAnswerIsSendonlyForSendrecvOffer` |
| Session URLs are unguessable and are not the publisher or subscriber ID | Supported | `TestSessionURLIsNotThePublisherOrSubscriberID` |
| `Content-Type: application/sdp` is matched as a media type | Supported | `TestSDPContentTypeIsMatchedAsAMediaType` |
| WHIP answers are `recvonly`; unsupported sending track counts return `422` (RFC 9725 §4.4.2) | Supported | `TestWHIPCreatedResponseCarriesStrongETagAndRecvonlyAnswer`, `TestWHIPRejectsUnsupportedTrackCountsWith422` |
| Bundle-only sections count as active media, and the first direction attribute decides a section's direction | Supported | `TestBundleOnlySectionsCountAsActiveMedia`, `TestReceiveOnlyWHEPOfferRewritesOnlySendrecvMedia` |
| WHEP answers are `sendonly`, including for a `sendrecv` offer (WHEP §4.3.6) | Supported | `TestWHEPAnswerIsSendonlyForSendrecvOffer`, `TestReceiveOnlyWHEPOfferRewritesOnlySendrecvMedia` |
| WHEP for a stream without a live publisher, including generation races during setup, returns `409` with `Retry-After` (WHEP §4.3.9) | Supported | `TestWHEPNotLiveReturnsConflictWithRetryAfter`, `TestWHEPGenerationRacesAreAnsweredAsNotLive`, `TestWHEPStreamNotFound` |
| Trickle PATCH enforces media type, fragment validity, size and candidate bounds, `If-Match` (`*`, lists, repeated lines, weak tags), and returns `204` without body or `ETag` (RFC 9725 §4.3.1, §4.3.2) | Supported | `TestSessionPatchFollowsTrickleICESemantics`, `TestTrickleFragmentParserBoundsInput`, `TestCandidateSyntaxFollowsRFC8839` |
| Unsupported or unusable candidates are discarded silently (RFC 9725 §4.3.2), and each session applies at most 256 remote candidates | Supported | `TestSessionPatchFollowsTrickleICESemantics`, `TestTrickleBudgetStopsApplyingCandidates`, `TestTrickleCandidateBudgetIsPerSession` |
| A missing `If-Match` returns `428` (RFC 9725 §4.3.1) | Deviation: accepted, see [Trickle ICE PATCH](#trickle-ice-patch) | `TestSessionPatchFollowsTrickleICESemantics` |
| ICE restart is rejected with `422` and does not tear down the session (RFC 9725 §4.3.1, §4.3.3) | Not supported, deliberate | `TestSessionPatchFollowsTrickleICESemantics` |
| `a=rtcp-mux-only` in each bundled answer section (RFC 9725 §4.4.1) | Deviation: answers negotiate `a=rtcp-mux` and never include `a=rtcp-mux-only`, because RFC 8858 §3 and §4.3 forbid the attribute in an answer | `TestAnswersAdvertiseRTCPMuxWithoutRTCPMuxOnly` |
| A clean client close (DTLS `close_notify`) releases WHIP and WHEP sessions promptly | Supported; pion closes the peer connection on `close_notify` because LiveForge does not set `DisableCloseByDTLS` | `TestCleanClientCloseReleasesSessions` |
| Peer connections that reach `failed` or `closed`, including after a DTLS handshake failure, release WHIP and WHEP sessions | Supported | `TestDTLSFailureReleasesWHIPSession`, `TestPeerConnectionTerminalStatesCloseSessions` |
| OpenAPI documents the exact status set for each WHIP/WHEP and session method, including HEAD and DELETE | Supported | `TestOpenAPIIncludesMiddlewareResponseStatuses` (`module/api`) |
| ICE servers via `Link` `rel="ice-server"` response headers (RFC 9725 §4.6) | Not implemented; configure `webrtc.ice_servers` instead | Configuration reference in [docs/config/config.schema.json](../config/config.schema.json) |
| Server-side trickle of candidates discovered after the `201` answer | Not implemented; gathering is capped at 500 ms | [Create responses](#create-responses) |

## Session lifetime

A WHIP or WHEP session closes on `DELETE /webrtc/session/{resource}`, when its
peer connection reaches `failed` or `closed`, or when ICE reaches `failed` or
`closed`. How quickly that happens depends on how the client leaves:

- **Clean close.** A client that closes its peer connection sends a DTLS
  `close_notify` alert. pion closes the server peer connection when it receives
  that alert (LiveForge does not set pion's `DisableCloseByDTLS`), so the
  session is released within milliseconds on a local network. The release tests
  require it within 3 seconds.
- **DTLS failure.** A failed DTLS handshake, for example a certificate that
  does not match the offered fingerprint, also closes the peer connection and
  releases the session.
- **Abrupt loss.** A client that disappears without `close_notify` (crash,
  network loss) is released when ICE stops receiving traffic from it. With
  pion's default timeouts ICE reports `disconnected` after about 5 seconds and
  `failed` about 25 seconds later, about 30 seconds in total.

Both WHIP and WHEP also close the session themselves when the peer connection
reaches `failed` or `closed`, so release does not depend on pion closing the
connection on DTLS close. Clients that know they are leaving should still call
`DELETE`: it releases the session at once, independent of the transport.

## Watch list

These related standards are tracked but intentionally not implemented. Each
entry gives the state as of 2026-12-25 and the trigger to re-evaluate.

### Media over QUIC (MoQ)

- MoQ Transport is `draft-ietf-moq-transport-23` (2026-11-02), not an RFC. The
  working group targeted an IESG submission by 2026-12-31, and no submission
  had been requested as of 2026-12-21. Companion drafts (MSF, LOC, CMSF, and
  others) are still moving, and drafts 14, 16, 17, and 23 do not interoperate.
- Production signals: Meta Instagram Live uses MoQ ingest on iOS and Android
  (2026-10-12); MediaMTX added native MoQ (2026-08-05); Cloudflare offers a MoQ
  relay API beta (2026-07-31); Pipecat has MOQTransport support.
- Re-evaluate when MoQ Transport is published as an RFC (or a frozen draft with
  at least two interoperable implementations you must talk to), when a target
  CDN or player exposes a MoQ relay you need, or when a deployment needs the
  Meta Instagram Live or Cloudflare relay path.

### C2PA live video

- C2PA 2.3 (2025-12) added Chapter 19 Live Video (per-segment Manifest Box plus
  Verifiable Segment Info); C2PA 2.5 (2026-10) added §16 Live Media.
- The toolchain is still pre-release: c2pa-rs keeps live video behind the
  `unstable_live_video` feature flag (PR #2631), c2patool exposes
  `live-video-sign`, and the dash.js live integration is an open PR (#5102).
- LiveForge labels AI-generated streams with in-band SEI, fMP4 `emsg`, HLS
  `EXT-X-DATERANGE`, and optional burn-in; see
  [AIGC labeling](aigc-labeling.md). Re-evaluate C2PA when c2pa-rs removes the
  `unstable_live_video` gate and a stable signing and validation path exists for
  live HLS/DASH segments.

### WHEP draft

- WHEP is `draft-ietf-wish-whep-05`: the document is dated 2026-10-11 and was
  posted to the IETF datatracker on 2026-10-12. Its IESG state on 2026-12-25 is
  `AD Evaluation::Revised I-D Needed`, so a revised draft is expected before
  publication. WHIP is RFC 9725 (2025-03).
- Re-evaluate whenever a new WHEP draft or the RFC is published: diff the HTTP
  resource semantics against [HTTP resources](#http-resources),
  [Trickle ICE PATCH](#trickle-ice-patch), and the
  [conformance matrix](#conformance-matrix), and rerun the verification below.
  Pay particular attention to ICE-restart requirements, entity-tag rules, and
  discovery headers.

## Verification

Focused unit tests for the HTTP semantics and the pinned status sets:

```bash
CGO_ENABLED=0 go test ./module/webrtc -run 'TestWHIPAndWHEPResourcesAnswerGETWithoutContent|TestWHEPHeadAdvertisesDiscoveryProfile|TestOptionsAdvertisesAcceptedMediaTypes|TestOnReloadReplacesSignalingRateLimiter|TestWHIPCreatedResponseCarriesStrongETagAndRecvonlyAnswer|TestSessionURLIsNotThePublisherOrSubscriberID|TestSDPContentTypeIsMatchedAsAMediaType|TestWHEPAnswerIsSendonlyForSendrecvOffer|TestBundleOnlySectionsCountAsActiveMedia|TestWHEPNotLiveReturnsConflictWithRetryAfter|TestWHEPGenerationRacesAreAnsweredAsNotLive|TestWHIPRejectsUnsupportedTrackCountsWith422|TestSessionPatchFollowsTrickleICESemantics|TestTrickleBudgetStopsApplyingCandidates|TestTrickleCandidateBudgetIsPerSession|TestTrickleFragmentParserBoundsInput|TestCandidateSyntaxFollowsRFC8839|TestReceiveOnlyWHEPOfferRewritesOnlySendrecvMedia|TestPeerConnectionTerminalStatesCloseSessions|TestCleanClientCloseReleasesSessions|TestDTLSFailureReleasesWHIPSession|TestAnswersAdvertiseRTCPMuxWithoutRTCPMuxOnly' -count=1
CGO_ENABLED=0 go test ./core -run 'TestAddSubscriberForGenerationReportsInactiveGeneration|TestSimulcast' -count=1
CGO_ENABLED=0 go test ./module/api -run 'TestOpenAPIIncludesMiddlewareResponseStatuses' -count=1
```

Loopback discovery checks (replace the listener with your bound WebRTC address):

```bash
curl -i -X OPTIONS http://127.0.0.1:8443/webrtc/whip/live/demo
curl -i -X OPTIONS http://127.0.0.1:8443/webrtc/session/demo
curl -i http://127.0.0.1:8443/webrtc/whep/live/demo
curl -i -I http://127.0.0.1:8443/webrtc/whep/live/demo
```

Expected: `200` with `Accept-Post` or `Accept-Patch` and
`Access-Control-Max-Age: 7200` for the OPTIONS calls, and `200` without content,
with `Content-Type: application/sdp` plus
`Link: <urn:ietf:params:whep>; rel="profile"`, for both WHEP calls.

## Rollback and recovery

These behaviors are compiled into the `webrtc` module and have no feature flag.
Rolling back means redeploying the previous binary. Session state is in memory,
so a restart releases every session and clients reconnect. Client-visible
changes to plan for:

- Session URLs are opaque tokens taken from `Location`; clients that built
  `/webrtc/session/{id}` from a publisher or subscriber ID now get `404`.
- OPTIONS returns `200` instead of `204`.
- WHEP for a stream without a live publisher returns `409` with `Retry-After`
  instead of `404`, and generation races during setup return `409` instead of
  `503`; treat `409` as retryable.
- Trickle fragments must be `application/trickle-ice-sdpfrag` bodies of valid
  SDP lines whose `candidate` lines carry the RFC 8839 mandatory fields;
  malformed candidates now return `400`.

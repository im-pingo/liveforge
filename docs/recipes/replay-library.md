# Replay Library And Share Links

Completed recordings can be browsed as a replay library and shared through
signed, time-limited public links. Recording and DVR files can also be written
to an S3-compatible bucket through the shared `storage.s3` backend.

The checked-in sample configuration is for local development only: it disables TLS and authentication and uses the console credentials `admin/admin`. Never expose it publicly unchanged.

## S3 Recording And DVR Storage

`record.storage` and `dvr.storage` accept `local` (default) or `s3`. Selecting
`s3` requires `storage.s3.bucket` and the credentials named by the
`storage.s3.*_env` variables. `record.path` and `dvr.path` remain the local
working root: in-flight files and segments are staged there (recording staging
uses the hidden `.spool` directory) and uploaded on completion or segment
rotation. Listing, playback, download, and deletion resolve objects through the
configured bucket and prefix.

```yaml
storage:
  s3:
    endpoint: "minio.internal:9000"
    region: "us-east-1"
    bucket: "liveforge-recordings"
    prefix: "liveforge"
    path_style: true
record:
  enabled: true
  storage: s3
  path: "/var/lib/liveforge/record/{date}/{stream_key}_{time}.{ext}"
dvr:
  enabled: true
  storage: s3
  path: "/var/lib/liveforge/dvr/{stream_key}"
```

`record.storage` and `dvr.storage` are restart settings. `/api/v1/recordings/status`
and `/api/v1/dvr/status` report the active backend and storage health; the S3
health probe writes and removes a small `.liveforge-health` object. When the
backend is unavailable the status state degrades to `degraded` or `unavailable`
with a `reason`. See `docs/recipes/artifact-storage.md` for endpoint
compatibility and credential rules shared with capture.

## Share Link Configuration

```yaml
record:
  share:
    enabled: true
    secret: "${RECORD_SHARE_SECRET}"
    default_ttl: 24h
    max_ttl: 168h
```

`record.share.enabled` requires a non-empty `record.share.secret`; the secret is
marked as a sensitive configuration value and is redacted from API responses.
`default_ttl` applies when a request omits `ttl_seconds` (default `24h`), and
`max_ttl` bounds every request (default `168h`). Both must be between `30s` and
`8760h`, and `default_ttl` cannot exceed `max_ttl`. Share settings hot-reload;
rotating the secret invalidates every existing link because each token carries
an HMAC-SHA256 signature over the link ID, recording ID, and expiry.

Links are stored in `.liveforge-shares.json` under the resolved recording root.
The registry is internal bookkeeping: it is never listed as a recording and
cannot be opened or deleted through recording routes. Expired and revoked
entries are retained for 30 days and then pruned. Deleting a recording removes
its share links.

## Management API

Permissions are `recordings:read` for listing and `recordings:share` for
creating and revoking links. The operator and admin roles can share; the viewer
role cannot. Share creation and revocation are audited.

```bash
curl -fsS -H "Authorization: Bearer $OPERATOR_TOKEN" \
  "$LIVEFORGE_API/api/v1/replays?limit=20&offset=0"
curl -fsS -X POST -H "Authorization: Bearer $OPERATOR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"recording_id":"live/camera.mp4","ttl_seconds":3600}' \
  "$LIVEFORGE_API/api/v1/replays/shares"
curl -fsS -H "Authorization: Bearer $OPERATOR_TOKEN" \
  "$LIVEFORGE_API/api/v1/replays/shares?recording_id=live/camera.mp4"
curl -fsS -X DELETE -H "Authorization: Bearer $OPERATOR_TOKEN" \
  "$LIVEFORGE_API/api/v1/replays/shares/<share-id>"
```

- `GET /api/v1/replays` returns completed recordings with `active_shares`
  counts and the effective share policy (`enabled`, `default_ttl_seconds`,
  `max_ttl_seconds`). `q` filters by recording ID or stream key.
- `POST /api/v1/replays/shares` accepts `recording_id` and optional
  `ttl_seconds` (0 or omitted uses `default_ttl`). Only completed recordings can
  be shared. Missing or disabled sharing returns 409, unknown recordings 404,
  and bodies over 4 KiB return 413. The response includes the signed `token`,
  relative `page_url` (`/replay/<token>`), and `media_url`.
- `GET /api/v1/replays/shares` lists links newest first, optionally filtered by
  `recording_id`.
- `DELETE /api/v1/replays/shares/{id}` revokes a link idempotently.

The Console Storage view adds a Share action for completed recordings. The
dialog lists existing links, lets an operator pick a lifetime within the
server policy, copies the absolute replay URL, and revokes active links.

## Public Replay Routes

The public routes require no management credential and are not covered by the
management API authorization middleware:

- `GET /replay/{token}` serves a dark HTML player page for the recording.
- `GET /replay/{token}/media` streams the recording with a media MIME type and
  HTTP Range support; add `download=1` for an attachment disposition.

Both routes set `Cache-Control: private, no-store`, `X-Content-Type-Options:
nosniff`, and `X-Robots-Tag: noindex, nofollow`. Unknown or tampered tokens
return 404, expired or revoked links return 410, links to recordings that are
not completed return 409, and connection-budget exhaustion returns 503. The
media route consumes the global connection budget and applies the same
10-second write deadline as authenticated recording playback.

## Verification

1. Publish a stream with recording enabled and stop it so the recording
   completes.
2. Create a share link and open the returned `page_url` in a browser; the
   player loads the recording and seeking works through range requests.
3. Revoke the link and reload the page; the page and media route return 410.
4. Rotate `record.share.secret` and confirm earlier links return 410.
5. With `record.storage: s3`, confirm the completed object appears under the
   configured bucket and prefix and that listing, playback, download, and
   deletion still work.

# Artifact Storage: Local And S3

Modules that produce persistent artifacts can write them to the local
filesystem or to an S3-compatible bucket. Capture, recording, and DVR use the
shared `storage.s3` block: artifacts are staged locally, uploaded on completion
(or segment rotation), and served from the selected backend.

## Configuration

```yaml
storage:
  s3:
    endpoint: "minio.internal:9000"   # empty targets AWS S3 in the region
    region: "us-east-1"
    bucket: "liveforge-artifacts"
    prefix: "liveforge"
    access_key_env: "AWS_ACCESS_KEY_ID"
    secret_key_env: "AWS_SECRET_ACCESS_KEY"
    session_token_env: "AWS_SESSION_TOKEN"
    path_style: true
    insecure: false

capture:
  enabled: true
  storage: s3
  output_dir: ./captures
```

`capture.storage` accepts `local` (default) or `s3`. Selecting `s3` requires a
bucket; `capture.output_dir` remains the local staging directory for in-flight
files.

## Credentials

Secrets never live in the configuration file. The S3 client reads the access
key, secret key, and optional session token from the environment variables
named by `access_key_env`, `secret_key_env`, and `session_token_env`. The
defaults are the standard AWS names, so instance roles exported through the
environment work without changes.

The module fails to start when `capture.storage` is `s3` and the bucket or
credentials are missing.

## Behavior

- Capture workers write each artifact to a temporary file under
  `capture.output_dir`, rename it, upload it to `<prefix>/<artifact key>`, and
  remove the local copy. A failed upload marks the artifact failed and removes
  the staged file.
- Serving uses `GET /api/v1/captures/{capture_id}/content` unchanged. With the
  S3 backend the handler issues ranged GET requests (`bytes=<offset>-`) and
  feeds `http.ServeContent` through a seekable reader, so HTTP range playback
  works without downloading the whole object.
- Eviction at `max_artifacts`, explicit deletes, and retention cleanup remove
  both the metadata record and the S3 object. Delete failures are logged and
  do not fail the request.
- At startup the module lists the configured prefix and deletes objects older
  than `capture.retention`. This covers artifacts left by a previous process,
  because artifact metadata is in memory only.
- Object keys use the generated `cap_` ID plus the artifact extension
  (`.jpg` or `.mp4`), so stream keys never become path elements.

## Endpoint compatibility

`endpoint` accepts `host[:port]` or a full URL. Without a scheme the client
uses `https`, or `http` when `insecure: true`. `path_style: true` (the default)
targets MinIO, Ceph RGW, and other S3-compatible stores; AWS S3 also accepts
path-style requests. Set `path_style: false` for virtual-hosted-style buckets.
An empty endpoint targets AWS S3 in `region`.

## Verification

Publish a stream, capture a snapshot with the S3 backend enabled, and check the
object is present:

```bash
curl -sS -X POST \
  -H "Authorization: Bearer $LIVEFORGE_TOKEN" \
  "http://127.0.0.1:8090/api/v1/captures/snapshot/live/camera1"

curl -sS -H "Authorization: Bearer $LIVEFORGE_TOKEN" \
  "http://127.0.0.1:8090/api/v1/captures/cap_xxxxxxxxxxxxxxxx/content" -o snapshot.jpg
```

The playback request streams the object from S3; a missing object returns
`404` on the content endpoint.

## Limitations

- Recording and DVR files can also use this backend through `record.storage`
  and `dvr.storage`; see `docs/recipes/replay-library.md` for staging, listing,
  playback, and deletion behavior.
- Artifact metadata is in memory. After a restart the management list is
  empty, and remote objects are reaped by age at startup rather than listed as
  recordings.
- `capture.storage`, the bucket, and credentials are read at startup; changing
  them requires a restart. Other capture fields remain hot.

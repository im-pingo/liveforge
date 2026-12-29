# Production Docker Compose profile

`docker-compose.yaml` runs a hardened single-node LiveForge with the published
image (`ghcr.io/im-pingo/liveforge:v0.1.0` by default; set `LIVEFORGE_VERSION`
in `.env` to another versioned release tag).

Compared with the root `docker-compose.yaml` development stack, this profile:

- loads `liveforge.yaml` with token auth for publish/subscribe, console login
  and API bearer token from environment variables, and Prometheus metrics;
- runs as the unprivileged UID 10001 with a read-only root filesystem, dropped
  capabilities, `no-new-privileges`, and only `/tmp` and the `/data` volume
  writable;
- checks the configuration every 30 seconds with
  `liveforge doctor --skip-ports` as its Docker healthcheck;
- keeps configuration read-only so credentials stay in `.env`.

## Start

```sh
cd deploy/compose
cp .env.example .env
chmod 600 .env
# Replace every REPLACE_WITH_* value in .env (for example with openssl rand -hex 24).
docker compose pull
docker compose up -d
docker compose ps
curl http://127.0.0.1:8090/api/v1/server/health
```

Open `http://127.0.0.1:8090/console`, sign in as `admin` with the
`LIVEFORGE_CONSOLE_PASSWORD` from `.env`, and use `LIVEFORGE_API_TOKEN` as the
bearer token for API calls. The image tag must exist in the registry; prefer a
versioned release over `latest`.

## Configuration

- `liveforge.yaml` is mounted read-only at `/etc/liveforge/liveforge.yaml`, so
  Console Apply returns 409 for it. Edit the file and run
  `docker compose restart liveforge` (or `docker kill -s HUP liveforge` to
  trigger a configuration refresh without restarting).
- Recordings, captures, DVR, and the audit log use paths under `/data`, which
  is the named volume `liveforge-data`. Enable modules such as `record.enabled`
  in `liveforge.yaml` as needed.
- TLS is off in the example configuration; terminate TLS at a reverse proxy in
  front of port 8090, or set `tls.cert_file`/`tls.key_file` and mount the
  certificates into the container.
- WebRTC media uses UDP 20000-30000 outside the default port list. Uncomment the
  range in `docker-compose.yaml` for host-published WebRTC, or set
  `webrtc.candidates` for your network.
- Prometheus metrics listen on `:9090` inside the container; scrape them on the
  Compose network or publish the port to a trusted network only.

## Stop and remove

```sh
docker compose down
docker volume rm liveforge_liveforge-data   # only after backing up anything you need
```

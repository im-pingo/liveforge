# systemd unit

Files:

| File | Install to | Mode |
| --- | --- | --- |
| `liveforge.service` | `/etc/systemd/system/liveforge.service` | `0644` |
| `liveforge.env.example` | `/etc/liveforge/liveforge.env` | `0600` (root:root) |
| `liveforge.yaml.example` | `/etc/liveforge/liveforge.yaml` | `0640` (root:liveforge) |

## Install

1. Build or download the `linux` binary for your architecture and install it:

   ```sh
   sudo install -m 0755 liveforge /usr/local/bin/liveforge
   liveforge version
   ```

   Release binaries are attached to GitHub releases; pick a versioned release
   tag such as `v0.1.0` rather than `latest`. The `audiocodec` build tag is
   required for audio transcoding and is enabled in the release binaries; the
   binary also calls `ffmpeg` from `PATH` for snapshots and burned subtitles.

2. Create the service user and directories:

   ```sh
   sudo useradd --system --home /var/lib/liveforge --shell /usr/sbin/nologin liveforge
   sudo install -d -o root -g liveforge -m 0750 /etc/liveforge
   sudo install -d -o liveforge -g liveforge -m 0750 /var/lib/liveforge
   ```

3. Install and edit the configuration and environment files. Replace every
   `REPLACE_WITH_*` value with a random secret (for example `openssl rand -hex 24`)
   and keep `/etc/liveforge/liveforge.env` readable only by root:

   ```sh
   sudo install -o root -g root -m 0600 deploy/systemd/liveforge.env.example /etc/liveforge/liveforge.env
   sudo install -o root -g liveforge -m 0640 deploy/systemd/liveforge.yaml.example /etc/liveforge/liveforge.yaml
   sudo editor /etc/liveforge/liveforge.env /etc/liveforge/liveforge.yaml
   ```

   The configuration references the environment variables as `${VAR}`
   placeholders; the config loader expands them at startup and on reload.
   Run `sudo -u liveforge env $(sudo cat /etc/liveforge/liveforge.env | xargs) liveforge doctor -c /etc/liveforge/liveforge.yaml --skip-ports`
   to check the configuration before starting.

4. Install and start the unit:

   ```sh
   sudo install -m 0644 deploy/systemd/liveforge.service /etc/systemd/system/liveforge.service
   sudo systemctl daemon-reload
   sudo systemctl enable --now liveforge
   systemctl status liveforge
   journalctl -u liveforge -f
   ```

5. Open `http://<host>:8090/console`, sign in as `admin` with the password
   from `/etc/liveforge/liveforge.env`. `systemctl reload liveforge` sends
   SIGHUP to trigger a configuration refresh; the API and Console can also
   apply configuration changes through `POST /api/v1/server/config/apply`.

## Hardening notes

- The unit runs as the unprivileged `liveforge` user with an empty capability
  set; all listeners use ports at or above 1935, so `CAP_NET_BIND_SERVICE` is
  not needed.
- `StateDirectory=liveforge` creates `/var/lib/liveforge` (owned by the service
  user) for recordings, captures, DVR, and the audit log; `ProtectSystem=strict`
  leaves only `/var/lib/liveforge` and `/var/log/liveforge` writable.
- The example configuration leaves TLS off so the unit works behind a reverse
  proxy. To serve TLS directly, set `tls.cert_file` and `tls.key_file` (readable
  by the `liveforge` group) or `tls.auto: true` for a self-signed certificate.
- WebRTC media uses UDP 20000-30000; open it in the host firewall if viewers
  connect directly to WebRTC.
- The configuration file is owned by root and only readable by the service, so
  Console Apply cannot write it (returns 409). Edit `/etc/liveforge/liveforge.yaml`
  and run `systemctl reload liveforge`, or point `runtime.file.path` at a file
  the service can write.

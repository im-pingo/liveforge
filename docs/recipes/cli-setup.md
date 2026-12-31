# CLI Setup: init, doctor, and token

The `liveforge` binary ships three operator subcommands that produce a safe starter configuration, check a deployment before starting, and mint auth tokens for token-mode rules. The server's classic flags (`liveforge -c <config>`, `liveforge -v`) are unchanged; when the first argument is not one of `init`, `doctor`, `token`, `version`, or `help`, the server starts as before.

The checked-in `configs/liveforge.yaml` remains a local-development sample: it disables authentication and TLS and uses `admin/admin`. Do not expose it publicly. `liveforge init` generates a different posture: authentication is enabled in token mode, the console and API have random credentials, and only the modules a profile needs are enabled.

## `liveforge init`

```bash
liveforge init --profile minimal -o liveforge.yaml
```

| Flag | Default | Meaning |
| --- | --- | --- |
| `--profile` | `minimal` | `minimal`, `ai`, `live-commerce`, or `surveillance` |
| `-o` | `liveforge.yaml` | Output path; missing parent directories are created |
| `--force` | `false` | Overwrite an existing file |
| `--admin-user` | `admin` | Console administrator username |

Every profile enables RTMP (`:1935`), HTTP streaming with LL-HLS (`:8080`), WebSocket streaming, the management API and console (`:8090`), and metrics (`:9090`), and enables `auth` in token mode for both publish and subscribe. Each run generates fresh secrets:

- a 24-character console password (`api.console.password`)
- an API bearer token (`api.auth.bearer_token`, generated as `lf_` plus 48 hex characters)
- independent HS256 secrets for `auth.publish.token.secret` and `auth.subscribe.token.secret`
- for the `surveillance` profile, a SIP auth password (`sip.auth.password`)

The file is written with mode `0600`. Before installation the rendered YAML is loaded and validated with the same `config.Load` path the server uses; a rendered file that fails validation is never installed and an existing config is never clobbered. `init` refuses to overwrite an existing path unless `--force` is passed. The console URL, username, generated password, and API token are printed once; store them securely.

Profile additions on top of the minimal modules:

| Profile | Adds |
| --- | --- |
| `minimal` | RTMP, HTTP streaming (LL-HLS), WebSocket, API/console, metrics, token auth |
| `ai` | WebRTC, subtitle and timed-metadata bridges, analyze (`http://127.0.0.1:9000/analyze`), moderation (`moderation`/`nsfw` rule, action `event`), transcript, capture (`./captures`), AIGC labeling |
| `live-commerce` | `ai` modules plus SRT, HLS dubs, recording (`./record/...`), DVR (`:8070`) |
| `surveillance` | SIP (`:5060` with auth) + GB28181, capture, alarm enrichment, analyze, moderation, recording, AIGC labeling |

The `ai`, `live-commerce`, and `surveillance` profiles configure `analyze.endpoint` with `http://127.0.0.1:9000/analyze`; point it at a running analysis backend (the `examples/ai-backends` Compose stack ships a mock backend with that contract) or the analysis jobs fail at delivery time.

```bash
liveforge init --profile ai -o liveforge.yaml
liveforge doctor -c liveforge.yaml
liveforge -c liveforge.yaml
```

## `liveforge doctor`

```bash
liveforge doctor -c liveforge.yaml [--skip-ports] [--json]
```

`doctor` loads the config with `config.Load` and runs ordered checks, printing one line per check with status `ok`, `warn`, `fail`, or `skip`. Warnings do not change the exit code; any `fail` exits `1`. `--json` prints `{"ok": bool, "checks": [...], "summary": {...}}` instead of the table.

| Check | What it verifies |
| --- | --- |
| `config` | The file loads and passes `config.Validate`; a config failure stops further checks |
| `security.auth` | `auth.enabled` is true and both publish and subscribe rules use token/callback modes with non-empty token secrets |
| `security.console` | Console login is configured and the password is not `admin`, the username, or shorter than 12 characters (skipped when the API module is disabled) |
| `security.api` | The management API has an `api.auth.bearer_token` or named `api.auth.tokens`; without one, unauthenticated callers receive administrator access |
| `security.tls` | `tls.cert_file` + `tls.key_file` or `tls.auto` is configured; plaintext is reported as a warning |
| `port.<module>` | Each enabled TCP/UDP listener address can be bound right now (`--skip-ports` skips these checks) |
| `tools.<binary>` | Binaries needed by enabled features resolve through `PATH`: capture snapshots, analyze JPEG frames, and subtitle burn-in require `ffmpeg` (or the configured `ffmpeg_path`) |
| `storage.s3.*` | Bucket and credential environment variables when capture, voice AI recording, or persistence use the `s3` backend |
| `dirs.*` | Local output directories (capture, record, DVR, voice AI recordings, audit, file persistence) are writable; a missing directory passes when its nearest existing ancestor is writable |

Port checks fail when a server is already listening on an enabled port, so `doctor` is a preflight tool. Pass `--skip-ports` when inspecting a running deployment.

## `liveforge token`

```bash
liveforge token -c liveforge.yaml --action publish --stream live/demo --ttl 1h
```

The command reads the config, requires `auth.enabled: true`, requires `auth.<action>.mode` to be `token` or `token+callback`, and signs an HS256 JWT with `auth.<action>.token.secret`:

- header: `{"alg":"HS256","typ":"JWT"}`
- claims: `sub` (the stream key), `action` (`publish` or `subscribe`), `exp` (now + `--ttl`, default `1h`), `iat`

The token is printed to stdout. The server's token verification checks the signature, `exp`, and `action`, and requires `sub` to equal the requested stream key when present, so the command always binds `sub` to `--stream`.

```bash
TOKEN=$(liveforge token -c liveforge.yaml --action publish --stream live/demo)
ffmpeg -re -i input.mp4 -c copy -f flv "rtmp://localhost:1935/live/demo?token=$TOKEN"
```

RTMP reads query parameters from the stream name, so the stream key stays `live/demo` and `token` is passed to the auth hook. With a token-mode subscribe rule, plain HTTP playback requests (`/{app}/{key}.m3u8`, segments, `.flv`, `.ts`, `.mp4`) must also carry `?token=...` on every request. Mint browser viewer tokens with `--action subscribe`; the same stream key is bound as `sub`.

## Related

- [Authentication and TLS](auth-and-tls.md)
- [RBAC and audit](rbac-audit.md)
- [Docker local Compose](docker-local.md)
- [Source build](source-build.md)

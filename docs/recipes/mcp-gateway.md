# MCP Gateway, Hosting, and Multi-Agent Collaboration

LiveForge does not run a hosted MCP gateway, a cloud service, or a SaaS
endpoint. `POST /mcp` is a stateless MCP endpoint on the management listener
(see [MCP control plane](mcp-control-plane.md)). To let remote agents reach it,
put the endpoint behind a TLS-terminating reverse proxy, optionally point
`api.oauth` at an external OAuth 2.1 authorization server, and give each agent
its own bearer token. This recipe covers that topology, the headers and stream
behavior the proxy must preserve, the token and role design, and the
standard-library multi-agent template in `examples/mcp/`.

Examples use the loopback management listener. The checked-in
`configs/liveforge.yaml` disables authentication and TLS and uses `admin/admin`;
never expose it publicly. Start from `liveforge init` (see
[cli-setup.md](cli-setup.md)).

## Topology

| Hop | Role |
| --- | --- |
| Agent (MCP client) | Sends JSON-RPC over stateless Streamable HTTP with `Authorization: Bearer <token>` |
| HTTPS gateway | Terminates TLS, forwards `POST /mcp` to the `api.listen` listener, and either passes the agent token through or validates an authorization-server token and maps it onto a configured `api.auth.tokens` entry |
| Authorization server (external, optional) | Issues tokens; named in `api.oauth.authorization_servers`. LiveForge never talks to it |
| LiveForge | Validates the bearer token against `api.auth.tokens`, resolves the principal and role, and builds the MCP tool set per request |

The gateway is a reverse proxy, not a tool router. LiveForge still decides what
each token can see and do: the advertised tools, resources, prompts, and the
RBAC check on every call depend on the authenticated principal and the modules
loaded at that moment. A gateway that forwards every agent with one shared
upstream token collapses all agents into one audit principal and one role.

## Configuration

```yaml
api:
  enabled: true
  listen: "127.0.0.1:8090"        # reachable only from the gateway
  auth:
    tokens:
      - name: agent-watch
        token: "<random viewer token>"
        role: viewer
        resources: ["https://mcp.example.com/mcp"]
      - name: agent-ops
        token: "<random operator token>"
        role: operator
        resources: ["https://mcp.example.com/mcp"]
  oauth:
    enabled: true
    resource: "https://mcp.example.com/mcp"
    authorization_servers: ["https://auth.example.com"]
    scopes_supported: ["mcp:read", "mcp:write"]
limits:
  rate_limit:
    enabled: true
    rate: 20
    burst: 40
    trusted_proxies: ["127.0.0.1/32"]   # the gateway's address
```

- `api.oauth.resource` is the public MCP URL. It is the resource identifier used
  for `/mcp` requests in RFC 9728 metadata, in `WWW-Authenticate`
  `resource_metadata` URLs, and in the RFC 8707 audience check of
  `api.auth.tokens[].resources`. Without it, LiveForge derives
  `scheme://host/mcp` from the connection, and behind a TLS-terminating proxy the
  connection is plain HTTP, so the derived value is `http://<host>/mcp`. Set
  `api.oauth.resource` to the public HTTPS URL even when `api.oauth.enabled` is
  false and you only want audience-bound tokens.
- `api.oauth.resource` must be an absolute `http` or `https` URL without query,
  fragment, or user info. The metadata URL and the `WWW-Authenticate`
  `resource_metadata` URL are derived from it: `https://mcp.example.com/mcp`
  yields `https://mcp.example.com/.well-known/oauth-protected-resource/mcp`.
- `api.oauth.authorization_servers` must be absolute issuer URLs; `https` is
  required except for loopback development hosts.
- `api.oauth.*` and `api.auth.*` (except `api.auth.state_path`) are hot
  reloadable, so tokens and metadata can be rotated without a restart.
- Keep `api.listen` on loopback or a private network. Either terminate TLS at
  the gateway, or enable TLS on the API listener and let the gateway pass
  through; see [Authentication and TLS](auth-and-tls.md).

## Reverse Proxy Requirements

| Requirement | Why |
| --- | --- |
| Forward `Authorization` unchanged | It carries the agent's identity. If the gateway validates authorization-server tokens itself, strip the inbound `Authorization` and set the mapped `api.auth.tokens` value; never add an upstream token while leaving the client's header in place |
| Forward `Mcp-Protocol-Version`, `Mcp-Method`, and `Mcp-Name` unchanged | On protocol `2026-07-28` the SDK compares these headers with the JSON body. `Mcp-Name` is required for `tools/call` (tool name), `resources/read` (URI), and `prompts/get` (prompt name). Values that are not header-safe travel Base64-wrapped as `=?base64?...?=`; do not decode, re-encode, or drop them. A mismatch returns HTTP `400` with JSON-RPC error code `-32020` |
| Forward `Accept: application/json, text/event-stream` | Clients must accept both. Do not force one media type |
| Do not buffer or rewrite the response body | POST responses to `/mcp` are `text/event-stream` SSE by default; the SDK streams each result as an SSE event. `subscriptions/listen` is a long-lived POST stream that ends when the client disconnects |
| Disable response buffering and compression for `/mcp` | Buffering delays SSE events and keeps `subscriptions/listen` silent. With nginx set `proxy_buffering off;` and a long `proxy_read_timeout` for the `/mcp` location; with Envoy or HAProxy disable response buffering and raise the stream idle timeout |
| Keep `POST` only | `GET` and `DELETE /mcp` return `405`. No session affinity is needed because the endpoint is stateless, but a `subscriptions/listen` stream must stay on one connection to one LiveForge process |
| Preserve the public `Host` header | The fallback resource identifier and the origin metadata document use `r.Host`. Forward the public hostname, not the upstream address |
| Forward `X-Forwarded-For` (or `X-Real-IP`) and list the gateway in `limits.rate_limit.trusted_proxies` | The API rate limiter keys on the TCP peer unless the peer is a trusted proxy; then it reads the rightmost untrusted `X-Forwarded-For` hop or `X-Real-IP`. Without this every agent shares the gateway's bucket. Entries are IP addresses or CIDR networks |
| Do not cache `/mcp` responses | Tool and resource results depend on the caller's role, the loaded modules, and live stream state. `POST` is not cached by default; also do not cache the `401` challenge |
| Keep the body limit small | JSON-RPC requests are small; `liveforge_snapshot` is the only tool that returns media, and it is bounded to one JPEG of at most 2 MiB |

Example nginx location:

```nginx
location = /mcp {
    proxy_pass http://127.0.0.1:8090;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_buffering off;
    proxy_read_timeout 1h;
    client_max_body_size 1m;
}
```

The `401` challenge and the `/.well-known/oauth-protected-resource` routes also
need to reach LiveForge; proxy them alongside `/mcp`. `api.oauth.resource` is
configured with the public URL, so the metadata document and the challenge do
not depend on the `Host` header once it is set.

## OAuth 2.1 Deployment

LiveForge is the OAuth resource server only. It does not issue tokens, run
authorization flows, fetch Client ID Metadata Documents, or validate the
authorization-server issuer. Two deployment shapes work:

| Shape | How tokens reach LiveForge | Trade-offs |
| --- | --- | --- |
| Pre-registered static token | The authorization server (or an identity provider that hands out a pre-registered static credential) issues a token equal to one `api.auth.tokens[].token` entry | Simplest. LiveForge validates the token and enforces the role. Rotation is a hot reload of `api.auth.tokens` |
| Gateway token exchange | The gateway validates the authorization-server JWT (signature, issuer, audience, expiry) and maps it onto a configured `api.auth.tokens` token by role and tenant, replacing `Authorization` | Per-user identity stays at the gateway; LiveForge sees the mapped token's `name` as the audit principal. The gateway must strip the inbound header and must not map untrusted claims to `admin` |

Notes:

- `api.oauth.scopes_supported` is advertised in the RFC 9728 metadata and echoed
  as `scope="..."` on `403` `insufficient_scope` challenges. LiveForge does not
  enforce OAuth scopes: authorization is the role and permissions of the
  `api.auth.tokens` entry the bearer token resolves to.
- Audience binding (RFC 8707): a token whose `resources` list is non-empty is
  accepted only when the request's resource identifier matches. For `/mcp` the
  identifier is `api.oauth.resource` (or `scheme://host/mcp` when unset). For
  the rest of the management API the identifier is the connection origin
  `scheme://host`, which behind a TLS-terminating proxy is `http://<host>`.
  Give agent tokens `resources: ["https://mcp.example.com/mcp"]` so they are
  usable on `/mcp` and rejected on `/api/v1/*`. Leave `resources` empty only for
  tokens that should also call the REST API.
- The metadata document is `GET /.well-known/oauth-protected-resource/mcp` for
  the MCP endpoint and `GET /.well-known/oauth-protected-resource` for the
  origin. Both are unauthenticated, send CORS headers, and return `404` while
  `api.oauth.enabled` is false. `OPTIONS` returns `204`.
- LiveForge does not host an authorization server. Use an external OAuth 2.1
  provider and keep its client registration and consent screens there.

## Tokens and Roles for Agents

Use one token per agent or purpose, named so the audit trail identifies it.
`api.auth.tokens[].name` is the principal recorded in audit entries.

| Role | What the agent can call | Use for |
| --- | --- | --- |
| `viewer` | Read tools (`liveforge_list_streams`, `liveforge_get_stream`, `liveforge_server_info`), module read tools, resources, prompts, and `liveforge_snapshot` when capture is enabled | Monitoring, diagnosis, summarization, and triage agents that must not act |
| `operator` | Viewer tools plus the module actions advertised to operators: `liveforge_kick_publisher`, `liveforge_start_analysis_session`, `liveforge_stop_analysis_session`, `liveforge_review_moderation_hit`, `liveforge_dial_voice_call`, `liveforge_hangup_voice_call` | Agents allowed to act, and only with an interactive confirmation path |
| `admin` | Everything the operator can call | Human-operated console and break-glass automation; avoid for autonomous agents |

- Optional `tenant` restricts the token to one quota tenant's streams; see
  [Tenant quotas](tenant-quotas.md).
- Mutating tools are advertised only to permitted roles, and destructive ones
  (`liveforge_kick_publisher`, `liveforge_dial_voice_call`,
  `liveforge_hangup_voice_call`) require the multi-round-trip input-required
  confirmation before they execute. A client that answers confirmations
  automatically is the agent's decision, not LiveForge's; keep it out of
  unattended workers.
- Every mutating call is audited with the principal, role, resource, result,
  and remote address. Behind a proxy the remote address is the proxy's TCP
  peer; keep gateway access logs if you need the client IP. See
  [RBAC and audit](rbac-audit.md).

## Multi-Agent Collaboration Template

`examples/mcp/` contains two standard-library modules that show how a
coordinator and workers share the control plane without sharing a token:

| File | Purpose |
| --- | --- |
| `examples/mcp/mcp_client.py` | Minimal MCP client for protocol `2026-07-28`: builds `_meta` and the `Mcp-Protocol-Version`/`Mcp-Method`/`Mcp-Name` headers (including Base64-wrapped names), reads JSON or SSE responses, follows `tools/list` pagination, and returns a `ToolResult` with `structured`, `text`, `is_error`, `needs_confirmation`, `input_requests`, and `request_state` |
| `examples/mcp/multi_agent.py` | Coordinator/worker template built on `mcp_client.py`. The coordinator uses a read-only token to list tools and streams and emit a JSON plan; workers use their own tokens to execute the tasks their token advertises |

Commands:

| Command | What it does |
| --- | --- |
| `python3 examples/mcp/multi_agent.py plan` | With the coordinator token, lists tools, reads streams (`liveforge_list_streams` when advertised, otherwise the `liveforge://streams` resource), and prints `{"tasks": [...], "tools": [...]}`. Tasks are `diagnose:<stream_key>` for every publishing stream, `moderation:<stream_key>` when `liveforge_list_moderation_reviews` is advertised, and `quota` when `liveforge_quota_status` is advertised |
| `python3 examples/mcp/multi_agent.py work --plan PLAN [--worker NAME]` | With a worker token, lists the tools that token advertises and executes each task whose `required_tools` are all advertised. Prints `{"worker": ..., "findings": [...]}`. Tasks the token cannot perform are reported as `skipped` with the missing tool names; MRTR confirmation requests are reported as `needs_confirmation` and are never confirmed or retried |
| `python3 examples/mcp/multi_agent.py demo` | Runs the whole loop in one process: the coordinator token builds the plan, then each token in `LIVEFORGE_WORKER_TOKENS` is a worker, tasks are dispatched to the first worker that advertises the required tools, and the report adds `workers`, `coordinator_tools`, and `unassigned` |

Environment variables:

| Variable | Used by | Meaning |
| --- | --- | --- |
| `LIVEFORGE_MCP_URL` | all commands | MCP endpoint; default `http://127.0.0.1:8090/mcp`. `--url` overrides it |
| `LIVEFORGE_API_TOKEN` | `plan`, `work` | Bearer token for the single client the command uses. `demo` falls back to it for the coordinator when `LIVEFORGE_COORDINATOR_TOKEN` is unset |
| `LIVEFORGE_COORDINATOR_TOKEN` | `demo` | Read-only token that builds the plan |
| `LIVEFORGE_WORKER_TOKENS` | `demo` | Comma-separated `NAME=TOKEN` pairs, for example `viewer=$VIEWER_TOKEN,operator=$OPERATOR_TOKEN`. Names must be unique; empty entries are rejected |
| `LIVEFORGE_WORKER_NAME` | `work` | Label recorded in the output when `--worker` is omitted; default `worker` |

Exit codes: `0` when every finding is `ok` or `skipped` and no task is
unassigned; `1` when any finding is `error` or `needs_confirmation`, a task is
unassigned, or an MCP/HTTP call fails; `2` for usage errors and unreadable or
invalid plans; `130` when interrupted.

Example two-process run through a gateway:

```bash
export LIVEFORGE_MCP_URL='https://mcp.example.com/mcp'

# Coordinator: read-only token plans the work.
LIVEFORGE_API_TOKEN="$COORDINATOR_TOKEN" \
  python3 examples/mcp/multi_agent.py plan > /tmp/liveforge-plan.json

# Worker: its own token executes only what that token can do.
LIVEFORGE_API_TOKEN="$OPERATOR_TOKEN" \
  python3 examples/mcp/multi_agent.py work --plan /tmp/liveforge-plan.json --worker ops-1
```

The plan is data, not authorization. A worker still calls LiveForge with its
own token, and LiveForge decides what that token can see and do. A worker whose
token is `viewer` skips moderation triage when the moderation tools are not
advertised to viewers, and a worker without `streams:kick` never sees
`liveforge_kick_publisher`. The template never calls a mutating tool; extend it
only with an explicit confirmation step for the MRTR tools.

Run the tests:

```bash
python3 -m unittest discover -s examples/mcp/tests -v
```

## Verification

```bash
python3 -m unittest discover -s examples/mcp/tests -v
CGO_ENABLED=0 go test ./module/api -run 'TestMCP' -count=1
```

## Limitations

- No hosted gateway, cloud, or SaaS offering. LiveForge is self-hosted; the
  gateway, TLS certificates, and authorization server are yours to run.
- LiveForge is an OAuth resource server, not an authorization server: no token
  issuance, CIMD client registration, or issuer validation.
- The gateway must pass the MCP headers and SSE stream through unchanged.
  Proxies that parse and re-serialize JSON-RPC bodies, decode `=?base64?...?=`
  header values, or buffer responses break protocol `2026-07-28` validation or
  delay events.
- `api.oauth.resource` only sets the resource identifier for `/mcp`. Other
  management endpoints derive `scheme://host` from the connection, so
  audience-bound tokens for the REST API behind a TLS-terminating proxy must
  list the identifier LiveForge sees, or leave `resources` empty.
- Rate limiting is per API listener process and per resolved client IP; set
  `limits.rate_limit.trusted_proxies` so the limiter sees the agent's address
  rather than the gateway's.
- The multi-agent template is a reference pattern, not a workflow engine: it
  has no retries, no queue, and no scheduler, and it only plans read-only tasks.

## Related

- [MCP control plane](mcp-control-plane.md)
- [Authentication and TLS](auth-and-tls.md)
- [RBAC and audit](rbac-audit.md)
- [Tenant quotas](tenant-quotas.md)
- [Observability](observability.md)
- [Kubernetes operator](kubernetes-operator.md)

# MCP Control Plane

LiveForge serves the Model Context Protocol (MCP) at `POST /mcp` on the management API listener. MCP-capable agents can inspect streams and, with an operator or admin credential, disconnect a publisher.

MCP is a management control plane, not a media transport. Tool calls return management metadata only; they never carry audio or video.

## Prerequisites

- `api.enabled: true` (the default).
- Management authentication configured with `api.auth.bearer_token` or `api.auth.tokens`.
- The sample `configs/liveforge.yaml` disables authentication and TLS. Do not expose it unchanged.

## Endpoint And Transport

| Property | Value |
| --- | --- |
| URL | `http://HOST:8090/mcp` on the `api.listen` listener |
| Transport | MCP Streamable HTTP, stateless |
| Requests | `POST` only; `GET` and `DELETE` return `405` |
| Authentication | `Authorization: Bearer <token>`, the same token or console session accepted by `/api/v1/*` |
| TLS | Follows the API listener TLS configuration |

The server does not issue or require `Mcp-Session-Id`. Each request is independent.

## Tools

| Tool | Required permission | Roles | Behavior |
| --- | --- | --- | --- |
| `liveforge_list_streams` | `streams:read` | viewer, operator, admin | List active streams with state, codecs, subscribers, GOP summary, and live bitrate/FPS. Optional `query` substring and `limit` (default 50, maximum 200). |
| `liveforge_get_stream` | `streams:read` | viewer, operator, admin | Return one stream's detailed state. A missing key is a tool error. |
| `liveforge_server_info` | `server:read` | viewer, operator, admin | Return version, uptime, modules, endpoints, and capability flags. |
| `liveforge_kick_publisher` | `streams:kick` | operator, admin | Disconnect the current publisher. The stream key remains available for a replacement. Writes an audit entry with action `streams:kick`. |

The tool list is built from the authenticated principal. A viewer never sees `liveforge_kick_publisher`.

## Raw HTTP Example

MCP responses may use `application/json` or `text/event-stream`; send both in `Accept`. The sequence below is stateless: no session ID is needed.

```bash
export LIVEFORGE_API_TOKEN='viewer-or-operator-token'

curl -sS http://127.0.0.1:8090/mcp \
  -H "Authorization: Bearer $LIVEFORGE_API_TOKEN" \
  -H "Content-Type: application/json" \
  -H "Accept: application/json, text/event-stream" \
  -d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"curl","version":"1"}}}'

curl -sS http://127.0.0.1:8090/mcp \
  -H "Authorization: Bearer $LIVEFORGE_API_TOKEN" \
  -H "Content-Type: application/json" \
  -H "Accept: application/json, text/event-stream" \
  -d '{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}'

curl -sS http://127.0.0.1:8090/mcp \
  -H "Authorization: Bearer $LIVEFORGE_API_TOKEN" \
  -H "Content-Type: application/json" \
  -H "Accept: application/json, text/event-stream" \
  -d '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"liveforge_list_streams","arguments":{}}}'
```

## Agent Client Configuration

Point the client at `http://HOST:8090/mcp` with an `Authorization: Bearer <token>` header. Client configuration syntax differs; use the client's remote HTTP MCP server settings and keep the token in an environment variable rather than in the repository.

## Authorization And Audit

- `/mcp` uses the same authentication as `/api/v1/*`. Unauthenticated requests return `401` and are audited.
- Tool authorization uses the existing viewer/operator/admin roles and permissions.
- `liveforge_kick_publisher` records `streams:kick` in the bounded audit store with the principal, role, resource, and result.
- The endpoint obeys the API listener's rate limiting and TLS settings.

## Verification

```bash
CGO_ENABLED=0 go test ./module/api -run 'TestMCP' -count=1
```

## Limitations

- Stateless Streamable HTTP only. Server-initiated notifications and GET streams are not used.
- Tools return management metadata. There is no frame, snapshot, recording, or media-analysis tool yet.
- MCP tool calls do not replace the REST API, Console, or OpenAPI contract.

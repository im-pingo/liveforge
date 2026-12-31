# 配置指南

LiveForge 使用一份 YAML 启动配置（bootstrap），并可选地从一个运行时配置源（文件、HTTP/HTTPS、Consul、Redis）持续刷新。完整字段参考见 [`configs/liveforge.yaml`](../../configs/liveforge.yaml)，类型化 Schema 见 [`docs/config/config.schema.json`](../config/config.schema.json)。

> `configs/liveforge.yaml` 是本地开发示例：关闭鉴权和 TLS，控制台账号密码为 `admin/admin`。生产环境用 `liveforge init --profile <预设> -o liveforge.yaml` 生成安全起步配置，再用 `liveforge doctor -c liveforge.yaml` 预检。

## 起步配置与预设

```bash
liveforge init --profile minimal -o liveforge.yaml   # minimal | ai | live-commerce | surveillance
liveforge doctor -c liveforge.yaml
liveforge -c liveforge.yaml
```

每个预设都启用 RTMP、HTTP 流（LL-HLS）、WebSocket、管理 API/控制台、指标和 token 模式的推流/播放鉴权，并生成随机的控制台密码、API Bearer Token 和独立的 HS256 密钥。各预设额外启用的模块见[命令行工具](../recipes/cli-setup.md)。

## 配置加载与热更新

- 启动时读取 `-c` 指定的 YAML；之后后台管理器按 `runtime.source` 轮询并在校验通过后原子发布新快照。请求处理只读内存快照，不阻塞在文件或网络 I/O 上。
- 配置中的 `${VAR}` 占位符会在启动和刷新时用进程环境变量展开；把密钥放在环境变量、Secret 或 `.env` 中，不要写进版本库。
- 修改后能热更新的字段会立即生效；监听地址/端口、模块启停、TLS、`api.listen`、`auth.enabled`、审计容量等会标记为“需要重启”，不会部分应用。
- `SIGHUP` 或 `POST /api/v1/server/config/refresh` 会触发异步刷新；`systemctl reload liveforge` 与 `docker kill -s HUP liveforge` 都是这个路径。

## 运行时配置源

| 源 | 说明 |
| --- | --- |
| `file` | 读写本地 YAML；写入时使用私有权限 `0600` 并保留原文件权限位 |
| `http` / `https` | 轮询远端文档，禁用重定向，支持 ETag/Last-Modified 校验器 |
| `consul` | KV 读取/写入；拒绝重定向，不转发 `X-Consul-Token` |
| `redis` | Hash 读取/写入；写入与版本号递增在同一 `MULTI/EXEC` 事务中 |

每个源默认限制完整文档 4 MiB（`runtime.<source>.max_bytes`）。源加载、控制台 Apply 写入和关闭是串行化的；Apply 在源写入成功后才返回 `202 written_and_refresh_scheduled`，解析/应用/发布异步进行。源失败时保留上一个有效快照。

## 控制台 Config 页面

- 显示完整的脱敏生效配置和期望配置文档，以及版本化 JSON Schema 和 YAML 编辑器（保留注释与未映射字段）。
- **校验**：只读校验，不展开服务端环境变量，把 `${VAR}` 当作字面量，只接受单个 YAML/JSON 文档，拒绝未知字段。
- **应用并刷新**：源可写时写入并触发刷新；使用 `If-Match` 检测并发修改，冲突返回 409；只读源返回 409。
- **历史与回滚**：当前进程内最多 32 份文档/16 MiB，重启后清空。
- 审计日志支持过滤和 NDJSON 导出；可选 `api.audit.path` 在 Linux/macOS 上做有界的私有磁盘持久化。

详见[运行时配置源](../recipes/runtime-config-sources.md)。

## 常用配置段

| 配置段 | 作用 |
| --- | --- |
| `server` | 服务名、日志级别与格式（`server.log_level`、`server.log_format`: `text`/`json`，均可热更新；`server.name` 只读） |
| `rtmp` | RTMP 推流/播放（默认 `:1935`） |
| `rtsp` | RTSP 推流/播放，支持 TCP + UDP（默认 `:8554`） |
| `http_stream` | HLS、LL-HLS、DASH、HTTP-FLV、HTTP-TS、FMP4、WebSocket（默认 `:8080`）；`llhls.segment_duration` 控制完整 LL-HLS 分片时长；`subtitles`、`dubs`、`metadata` 为可选观众侧功能 |
| `webrtc` | WHIP/WHEP、ICE 服务器、UDP 端口范围（默认 `:8443`，媒体 UDP `20000-30000`） |
| `srt` | SRT 推流/播放与 AES 加密（默认 `:6000`） |
| `sip` | SIP 信令与本地 SIP 网关测试台（默认 `:5060`） |
| `gb28181` | GB28181 设备管理、RTP 端口范围、保活、自动点播、语音广播、级联 |
| `audio_codec` | 按需音频转码开关（需要 `audiocodec` 构建） |
| `api` | REST API 与控制台（默认 `:8090`）、管理 Token、控制台账号、审计、OAuth 元数据；`api.auth.state_path` 持久化自助 API 密钥与 TOTP MFA，`api.auth.api_keys`、`api.auth.mfa`、`api.auth.oidc` 控制企业登录（热更新） |
| `auth` | 推流/播放鉴权：`none`、`token`、`callback`、`token+callback` |
| `record` | FLV/FMP4/MP4/TS/HLS 录像、分段、完成回调 |
| `dvr` | 时移分片、保留窗口、存储与会话状态 |
| `notify` | HTTP Webhook 与 WebSocket 通知；`notify.http.endpoints[].format` 可选 `json`、`slack`、`feishu`、`dingtalk`、`wecom` |
| `cluster` | 多协议转发与回源拉流、调度器、节点间交换 |
| `metrics` | Prometheus 指标端点（默认 `:9090`），含租户标签的 QoE 系列与可选的按流 QoE 系列 |
| `tracing` | 可选的 OTLP/HTTP JSON 链路追踪（管理 API、事件总线、AI 会话），默认关闭，修改需重启 |
| `limits` | 全局连接、流、订阅上限与按 IP 限流 |
| `tls` | HTTPS/安全协议的证书与私钥，或 `tls.auto` 自签证书 |
| `stream` | GOP 缓存、环形缓冲、空闲超时、慢消费者、观众延迟 `delay_ms`、Simulcast |
| `runtime` | 后台配置刷新源：`file`、`http`/`https`、`consul`、`redis` |
| `analyze` / `capture` / `moderation` / `transcript` / `voiceai` / `chat` / `quota` / `privacy` / `aigc` / `alarm_enrich` | 外置 AI 模块，默认全部关闭；`quota.persist` 可把租户计数器与滚动窗口保存到 `0600` JSON 状态文件并在重启后恢复 |

QoE、Prometheus、Grafana 面板与告警规则、OTel 追踪和结构化日志详见[可观测性](../recipes/observability.md)。

## 安全起步片段

```yaml
tls:
  cert_file: "/etc/liveforge/tls/fullchain.pem"
  key_file: "/etc/liveforge/tls/privkey.pem"
api:
  listen: ":8090"
  tls: true
  auth:
    tokens:
      - {name: monitoring, token: "${VIEWER_TOKEN}", role: viewer}
      - {name: operations, token: "${OPERATOR_TOKEN}", role: operator}
      - {name: administration, token: "${ADMIN_TOKEN}", role: admin}
  console:
    username: "${CONSOLE_USERNAME}"
    password: "${CONSOLE_PASSWORD}"
    role: admin
auth:
  enabled: true
  publish:
    mode: token
    token: {secret: "${PUBLISH_JWT_SECRET}", algorithm: HS256}
  subscribe:
    mode: token
    token: {secret: "${SUBSCRIBE_JWT_SECRET}", algorithm: HS256}
```

- 管理鉴权接受 `Authorization: Bearer <token>` 或控制台登录签发的 `lf_session` Cookie。没有配置任何管理 Token 时会以兼容模式授予匿名管理员访问，只应出现在隔离的开发监听器上。
- 企业登录：`api.auth.state_path`（需重启，`0600` JSON，原子写入）保存自助 API 密钥（仅存 SHA-256 哈希与显示前缀，可限定角色、权限范围、租户和有效期）与 TOTP MFA 注册；`api.auth.api_keys`（`enabled`、`max_keys`）、`api.auth.mfa`（`enabled`、`issuer`、`recovery_codes`）、`api.auth.oidc`（`enabled`、`issuer`、`client_id`、`client_secret`、`redirect_url`、`scopes`、`username_claim`、`role_claim`、`role_mapping`、`default_role`、`session_ttl`）可热更新。OIDC 控制台单点登录使用授权码 + PKCE、state/nonce 与 JWKS 校验的 ID Token，并按声明映射角色（最高等级的角色生效）；密码登录保留为应急入口。Token 或 API 密钥可用 `tenant` 绑定租户，租户主体只能访问本租户的流、`GET /api/v1/tenants`、本租户的 QoE 汇总与 API 密钥。详见[鉴权与 TLS](../recipes/auth-and-tls.md) 与 [RBAC 与审计](../recipes/rbac-audit.md)。
- `auth.publish.mode: callback` 会向 `callback.url` POST JSON（`stream_key`、`protocol`、`remote_addr`、`token`、`action`），仅 HTTP 200 允许。
- 推流/播放 Token 用 `liveforge token -c liveforge.yaml --action publish --stream live/demo` 签发，或由自己的 JWT 签发方用同一 HS256 密钥签发。
- 回调、限流、信任代理等更多说明见[鉴权与 TLS](../recipes/auth-and-tls.md)。

## AI 模块起步片段

```yaml
analyze:
  enabled: true
  endpoint: http://127.0.0.1:9000/analyze
  stream_pattern: "live/*"
capture:
  enabled: true
moderation:
  enabled: true
transcript:
  enabled: true
privacy:
  enabled: true
  redaction:
    patterns: [email, credit_card, phone]
aigc:
  enabled: true
  implicit_sei: true
  format: liveforge
```

所有 AI 模块默认关闭、有界、可外部管理；详见 [AI 运维指南](ai-operations.md) 和 [README 的 AI 架构与能力](../../README.zh-CN.md#ai-架构与能力)。

## 配置变更流程

1. 在控制台 Config 编辑，或直接修改配置文件/配置源。
2. 先点“校验”，再点“应用并刷新”（或修改文件后 `SIGHUP`/`systemctl reload`）。
3. 查看刷新状态（`GET /api/v1/server/config`）：已接受、被拒绝、应用失败、待重启等信息都会显示；需要重启的变更在 `pending_restart` 中保留。
4. 若使用只读挂载（Helm ConfigMap、Kubernetes ConfigMap、systemd `/etc/liveforge/liveforge.yaml`、生产 Compose），控制台 Apply 会返回 409，请改文件或 ConfigMap 后重启/滚动。

## 相关文档

- [运行时配置源](../recipes/runtime-config-sources.md)
- [鉴权与 TLS](../recipes/auth-and-tls.md)
- [部署指南](deployment.md)
- [常见问题与故障排查](faq.md)
